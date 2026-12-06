package sources

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// MCPClient is a minimal, thread-safe Streamable HTTP MCP JSON-RPC 2.0 client.
type MCPClient struct {
	endpoint   string
	bearer     string
	headers    map[string]string
	httpClient *http.Client

	mu        sync.Mutex
	initMu    sync.Mutex
	sessionID string
	nextID    atomic.Int64
}

func NewMCPClient(endpoint, bearer string, timeout time.Duration) *MCPClient {
	if timeout <= 0 {
		timeout = 18 * time.Second
	}
	return &MCPClient{
		endpoint:   strings.TrimSpace(endpoint),
		bearer:     strings.TrimSpace(bearer),
		httpClient: &http.Client{Timeout: timeout},
	}
}

func (c *MCPClient) WithHeaders(hdrs map[string]string) *MCPClient {
	if len(hdrs) > 0 {
		c.headers = hdrs
	}
	return c
}

// Ping verifies MCP initialize handshake succeeds against the configured endpoint.
func (c *MCPClient) Ping(ctx context.Context) error {
	return c.ensureSession(ctx)
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int64           `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func isMutatingMCPTool(toolName string) bool {
	name := strings.ToLower(strings.TrimSpace(toolName))
	if idx := strings.LastIndex(name, "__"); idx >= 0 {
		name = name[idx+2:]
	}
	for _, p := range []string{
		"create_", "add_", "update_", "delete_", "remove_", "complete_",
		"close_", "send_", "post_", "batch_add_", "batch_update_", "move_",
		"rename_", "assign_", "unassign_",
	} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// CallTool initializes an MCP session if needed and invokes tools/call, returning the concatenated text content.
func (c *MCPClient) CallTool(ctx context.Context, toolName string, arguments map[string]any) (string, error) {
	if c.endpoint == "" {
		return "", errors.New("mcp: endpoint is empty")
	}
	if err := c.ensureSession(ctx); err != nil {
		return "", err
	}
	c.mu.Lock()
	usedSID := c.sessionID
	c.mu.Unlock()
	if arguments == nil {
		arguments = map[string]any{}
	}
	raw, err := c.doRPC(ctx, "tools/call", map[string]any{
		"name":      toolName,
		"arguments": arguments,
	})
	if err != nil {
		// Only retry once on session/auth error for idempotent/read tools when context is still live
		errLow := strings.ToLower(err.Error())
		looksSessionErr := strings.Contains(errLow, "session") || strings.Contains(errLow, "401") || strings.Contains(errLow, "404") || strings.Contains(errLow, "not initialized")
		if ctx.Err() != nil || isMutatingMCPTool(toolName) || !looksSessionErr {
			return "", err
		}
		c.initMu.Lock()
		c.mu.Lock()
		if c.sessionID == usedSID {
			c.sessionID = ""
		}
		c.mu.Unlock()
		initErr := c.ensureSessionLocked(ctx)
		c.initMu.Unlock()
		if initErr != nil {
			return "", err
		}
		raw, err = c.doRPC(ctx, "tools/call", map[string]any{
			"name":      toolName,
			"arguments": arguments,
		})
		if err != nil {
			return "", err
		}
	}
	var res struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return string(raw), nil
	}
	var sb strings.Builder
	for _, item := range res.Content {
		if item.Text != "" {
			if sb.Len() > 0 {
				sb.WriteByte('\n')
			}
			sb.WriteString(item.Text)
		}
	}
	if res.IsError {
		return sb.String(), fmt.Errorf("mcp tool %s error: %s", toolName, truncate(sb.String(), 240))
	}
	return sb.String(), nil
}

func (c *MCPClient) ensureSession(ctx context.Context) error {
	c.mu.Lock()
	sid := c.sessionID
	c.mu.Unlock()
	if sid != "" {
		return nil
	}
	c.initMu.Lock()
	defer c.initMu.Unlock()
	return c.ensureSessionLocked(ctx)
}

func (c *MCPClient) ensureSessionLocked(ctx context.Context) error {
	c.mu.Lock()
	sid := c.sessionID
	c.mu.Unlock()
	if sid != "" {
		return nil
	}
	_, err := c.doRPC(ctx, "initialize", map[string]any{
		"protocolVersion": "2025-03-26",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]string{"name": "starhelm", "version": "1.0.0"},
	})
	return err
}

func (c *MCPClient) doRPC(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	payload, err := json.Marshal(rpcRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	c.mu.Lock()
	if c.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", c.sessionID)
	}
	c.mu.Unlock()

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("mcp HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		c.mu.Lock()
		c.sessionID = sid
		c.mu.Unlock()
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	var bodyBytes []byte
	if strings.Contains(ct, "text/event-stream") {
		bodyBytes, err = readSSEData(resp.Body)
	} else {
		bodyBytes, err = io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	}
	if err != nil {
		return nil, err
	}
	var rpcResp rpcResponse
	if err := json.Unmarshal(bodyBytes, &rpcResp); err != nil {
		return nil, fmt.Errorf("mcp decode response: %w", err)
	}
	if rpcResp.Error != nil {
		return nil, fmt.Errorf("mcp rpc error %d: %s", rpcResp.Error.Code, rpcResp.Error.Message)
	}
	return rpcResp.Result, nil
}

func readSSEData(r io.Reader) ([]byte, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var lastData []byte
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "data:") {
			d := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if d != "" && strings.HasPrefix(d, "{") {
				lastData = []byte(d)
			}
		}
	}
	if len(lastData) == 0 {
		return nil, errors.New("mcp sse stream contained no json payload")
	}
	return lastData, scanner.Err()
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}
