package agents

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sysutil"
)

// AgentToolDef describes a callable tool (built-in or mounted MCP tool) for CustomAgentRunner.
type AgentToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
	IsMCP       bool           `json:"-"`
	ReadOnly    bool           `json:"-"`
}

type mcpRPCFrame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  any             `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *acpRPCError    `json:"error,omitempty"`
}

type mcpClient interface {
	Initialize(ctx context.Context) error
	ListTools(ctx context.Context) ([]AgentToolDef, error)
	CallTool(ctx context.Context, name string, args map[string]any) (string, error)
	Close() error
}

// =========================================================================
// stdio MCP client
// =========================================================================

type stdioMCPClient struct {
	cfg     domain.MCPServerConfig
	ctx     context.Context
	cancel  context.CancelFunc
	proc    *sysutil.HiddenStreamProcess
	stdin   io.WriteCloser
	writeMu sync.Mutex
	nextID  atomic.Int64

	pendingMu       sync.Mutex
	pending         map[string]chan mcpRPCFrame
	closed          atomic.Bool
	procMu          sync.Mutex
	procWaitStarted bool
	procDone        bool
	closeOnce       sync.Once
}

func newStdioMCPClient(cfg domain.MCPServerConfig) (*stdioMCPClient, error) {
	if strings.TrimSpace(cfg.Command) == "" {
		return nil, errors.New("stdio MCP 缺少 command")
	}
	var env []string
	if len(cfg.Env) > 0 {
		env = os.Environ()
		for k, v := range cfg.Env {
			env = append(env, k+"="+v)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	proc, err := sysutil.StartHiddenProcess(ctx, cfg.Command, cfg.Args, "", env)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("启动 MCP(%s) 失败: %w", cfg.Name, err)
	}
	if proc.Stderr != nil {
		go func() {
			_, _ = io.Copy(io.Discard, proc.Stderr)
		}()
	}
	c := &stdioMCPClient{
		cfg:     cfg,
		ctx:     ctx,
		cancel:  cancel,
		proc:    proc,
		stdin:   proc.Stdin,
		pending: make(map[string]chan mcpRPCFrame),
	}
	go c.readLoop(proc.Stdout)
	return c, nil
}

func (c *stdioMCPClient) readLoop(r io.Reader) {
	defer func() {
		c.closed.Store(true)
		c.pendingMu.Lock()
		for k, ch := range c.pending {
			close(ch)
			delete(c.pending, k)
		}
		c.pendingMu.Unlock()
		c.procMu.Lock()
		c.procWaitStarted = true
		proc := c.proc
		c.procMu.Unlock()
		if proc != nil {
			_ = proc.Wait()
		}
		c.procMu.Lock()
		c.procDone = true
		c.procMu.Unlock()
	}()
	br := bufio.NewReaderSize(r, 64*1024)
	readLinesBounded(br, 2*1024*1024, func(line string) {
		line = strings.TrimSpace(line)
		if line == "" {
			return
		}
		var frame mcpRPCFrame
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			return
		}
		// Only route client-request responses (Method == "" && non-empty ID); reply -32601 asynchronously
		// so readLoop never blocks on c.stdin.Write (which can deadlock when pipe buffers fill).
		if frame.Method != "" {
			if len(frame.ID) > 0 {
				idCopy := append(json.RawMessage(nil), frame.ID...)
				go func(id json.RawMessage) {
					if c.closed.Load() {
						return
					}
					payload, err := json.Marshal(mcpRPCFrame{
						JSONRPC: "2.0",
						ID:      id,
						Error:   &acpRPCError{Code: -32601, Message: "method not supported by StarHelm MCP client"},
					})
					if err != nil {
						return
					}
					payload = append(payload, '\n')
					c.writeMu.Lock()
					if !c.closed.Load() && c.stdin != nil {
						_, _ = c.stdin.Write(payload)
					}
					c.writeMu.Unlock()
				}(idCopy)
			}
			return
		}
		if len(frame.ID) == 0 {
			return
		}
		idKey := normalizeJSONID(frame.ID)
		c.pendingMu.Lock()
		ch := c.pending[idKey]
		c.pendingMu.Unlock()
		if ch != nil {
			select {
			case ch <- frame:
			default:
			}
		}
	})
}

func (c *stdioMCPClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	idNum := c.nextID.Add(1)
	idKey := fmt.Sprintf("%d", idNum)
	ch := make(chan mcpRPCFrame, 1)

	c.pendingMu.Lock()
	if c.closed.Load() {
		c.pendingMu.Unlock()
		return nil, errors.New("MCP 连接已关闭")
	}
	c.pending[idKey] = ch
	c.pendingMu.Unlock()
	defer func() {
		c.pendingMu.Lock()
		delete(c.pending, idKey)
		c.pendingMu.Unlock()
	}()

	payload, err := json.Marshal(mcpRPCFrame{
		JSONRPC: "2.0",
		ID:      json.RawMessage(idKey),
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, err
	}
	payload = append(payload, '\n')
	c.writeMu.Lock()
	if c.stdin == nil {
		c.writeMu.Unlock()
		return nil, errors.New("MCP stdin 已关闭")
	}
	_, wErr := c.stdin.Write(payload)
	c.writeMu.Unlock()
	if wErr != nil {
		return nil, wErr
	}

	select {
	case resp, ok := <-ch:
		if !ok {
			return nil, errors.New("MCP 进程已退出")
		}
		if resp.Error != nil {
			return nil, fmt.Errorf("MCP error %d: %s", resp.Error.Code, resp.Error.Message)
		}
		return resp.Result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *stdioMCPClient) notify(method string, params any) {
	payload, err := json.Marshal(mcpRPCFrame{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return
	}
	payload = append(payload, '\n')
	c.writeMu.Lock()
	if c.stdin != nil {
		_, _ = c.stdin.Write(payload)
	}
	c.writeMu.Unlock()
}

func (c *stdioMCPClient) Initialize(ctx context.Context) error {
	_, err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "StarHelm", "version": "1.0.0"},
	})
	if err != nil {
		return err
	}
	c.notify("notifications/initialized", map[string]any{})
	return nil
}

func (c *stdioMCPClient) ListTools(ctx context.Context) ([]AgentToolDef, error) {
	raw, err := c.call(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	return parseMCPToolsList(raw)
}

func (c *stdioMCPClient) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	if args == nil {
		args = map[string]any{}
	}
	raw, err := c.call(ctx, "tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	})
	if err != nil {
		return "", err
	}
	return flattenMCPToolResult(raw), nil
}

func (c *stdioMCPClient) Close() error {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		if c.cancel != nil {
			c.cancel()
		}
		// Serialize proc.Kill() under c.procMu so Kill() never races with proc.Wait().
		c.procMu.Lock()
		if !c.procDone && !c.procWaitStarted && c.proc != nil {
			_ = c.proc.Kill()
		}
		c.procMu.Unlock()
		c.writeMu.Lock()
		if c.stdin != nil {
			_ = c.stdin.Close()
			c.stdin = nil
		}
		c.writeMu.Unlock()
	})
	return nil
}

// =========================================================================
// Streamable HTTP / SSE MCP client
// =========================================================================

type httpMCPClient struct {
	cfg       domain.MCPServerConfig
	cli       *http.Client
	nextID    atomic.Int64
	mu        sync.Mutex
	sessionID string
}

func newHTTPMCPClient(cfg domain.MCPServerConfig) (*httpMCPClient, error) {
	if strings.TrimSpace(cfg.URL) == "" {
		return nil, errors.New("HTTP MCP 缺少 URL")
	}
	return &httpMCPClient{
		cfg: cfg,
		cli: &http.Client{Timeout: 45 * time.Second},
	}, nil
}

func (c *httpMCPClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	idNum := c.nextID.Add(1)
	body, err := json.Marshal(mcpRPCFrame{
		JSONRPC: "2.0",
		ID:      json.RawMessage(fmt.Sprintf("%d", idNum)),
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSpace(c.cfg.URL), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range c.cfg.Headers {
		req.Header.Set(k, v)
	}
	c.mu.Lock()
	if c.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", c.sessionID)
	}
	c.mu.Unlock()

	resp, err := c.cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
		c.mu.Lock()
		c.sessionID = sid
		c.mu.Unlock()
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if readErr != nil {
		return nil, fmt.Errorf("读取 MCP 响应失败: %w", readErr)
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncateLine(string(raw), 200))
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	trimmedRaw := bytes.TrimSpace(raw)
	isSSE := strings.Contains(ct, "text/event-stream") ||
		(ct == "" && (bytes.HasPrefix(trimmedRaw, []byte("event:")) || bytes.HasPrefix(trimmedRaw, []byte("data:"))))
	var frame mcpRPCFrame
	if isSSE {
		// Extract the JSON-RPC response frame from SSE data lines
		foundFrame := false
		lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
		for _, ln := range lines {
			ln = strings.TrimSpace(ln)
			if !strings.HasPrefix(ln, "data:") {
				continue
			}
			data := strings.TrimSpace(strings.TrimPrefix(ln, "data:"))
			if data == "" || data == "[DONE]" {
				continue
			}
			var cand mcpRPCFrame
			if json.Unmarshal([]byte(data), &cand) == nil && (len(cand.Result) > 0 || cand.Error != nil) {
				frame = cand
				foundFrame = true
				break
			}
		}
		if !foundFrame {
			return nil, errors.New("解析 MCP SSE 响应失败：未包含有效 JSON-RPC 帧")
		}
	} else {
		if err := json.Unmarshal(raw, &frame); err != nil {
			return nil, fmt.Errorf("解析 MCP 响应失败: %w", err)
		}
	}
	if frame.Error != nil {
		return nil, fmt.Errorf("MCP error %d: %s", frame.Error.Code, frame.Error.Message)
	}
	return frame.Result, nil
}

func (c *httpMCPClient) Initialize(ctx context.Context) error {
	_, err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "StarHelm", "version": "1.0.0"},
	})
	if err != nil {
		return err
	}
	// Best-effort initialized notification
	nCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	body, _ := json.Marshal(mcpRPCFrame{JSONRPC: "2.0", Method: "notifications/initialized", Params: map[string]any{}})
	if req, err := http.NewRequestWithContext(nCtx, http.MethodPost, strings.TrimSpace(c.cfg.URL), bytes.NewReader(body)); err == nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		for k, v := range c.cfg.Headers {
			req.Header.Set(k, v)
		}
		c.mu.Lock()
		if c.sessionID != "" {
			req.Header.Set("Mcp-Session-Id", c.sessionID)
		}
		c.mu.Unlock()
		if r, e := c.cli.Do(req); e == nil && r != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 4096))
			_ = r.Body.Close()
		}
	}
	return nil
}

func (c *httpMCPClient) ListTools(ctx context.Context) ([]AgentToolDef, error) {
	raw, err := c.call(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	return parseMCPToolsList(raw)
}

func (c *httpMCPClient) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	if args == nil {
		args = map[string]any{}
	}
	raw, err := c.call(ctx, "tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	})
	if err != nil {
		return "", err
	}
	return flattenMCPToolResult(raw), nil
}

func (c *httpMCPClient) Close() error { return nil }

func parseMCPToolsList(raw json.RawMessage) ([]AgentToolDef, error) {
	var parsed struct {
		Tools []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	out := make([]AgentToolDef, 0, len(parsed.Tools))
	for _, t := range parsed.Tools {
		if strings.TrimSpace(t.Name) == "" {
			continue
		}
		schema := t.InputSchema
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		out = append(out, AgentToolDef{
			Name:        t.Name,
			Description: t.Description,
			Parameters:  schema,
			IsMCP:       true,
		})
	}
	return out, nil
}

func flattenMCPToolResult(raw json.RawMessage) string {
	var parsed struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return string(raw)
	}
	var parts []string
	for _, c := range parsed.Content {
		if strings.TrimSpace(c.Text) != "" {
			parts = append(parts, c.Text)
		}
	}
	res := strings.Join(parts, "\n")
	if res == "" {
		res = string(raw)
	}
	if parsed.IsError {
		return "[MCP ERROR] " + res
	}
	return res
}

// =========================================================================
// MCPManager — mounts multiple MCP servers into one Custom Agent session
// =========================================================================

type mcpToolRoute struct {
	serverName string
	origName   string
	client     mcpClient
}

type MCPManager struct {
	mu      sync.Mutex
	closed  bool
	clients []mcpClient
	tools   []AgentToolDef
	routes  map[string]mcpToolRoute
}

var safeToolIdentRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

func sanitizeToolIdent(s string) string {
	s = safeToolIdentRe.ReplaceAllString(strings.TrimSpace(s), "_")
	s = strings.Trim(s, "_")
	if s == "" {
		return "srv"
	}
	if len(s) > 24 {
		s = s[:24]
	}
	return s
}

func NewMCPManager() *MCPManager {
	return &MCPManager{routes: make(map[string]mcpToolRoute)}
}

func (m *MCPManager) ConnectAll(ctx context.Context, servers []domain.MCPServerConfig) []string {
	var warnings []string
	var warnMu sync.Mutex
	var wg sync.WaitGroup

	for _, srv := range servers {
		if !srv.Enabled {
			continue
		}
		sc := srv
		wg.Add(1)
		go func() {
			defer wg.Done()
			cCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			var cli mcpClient
			var err error
			if strings.EqualFold(strings.TrimSpace(sc.Transport), "http") || (strings.TrimSpace(sc.URL) != "" && strings.TrimSpace(sc.Command) == "") {
				cli, err = newHTTPMCPClient(sc)
			} else {
				cli, err = newStdioMCPClient(sc)
			}
			if err != nil {
				warnMu.Lock()
				warnings = append(warnings, fmt.Sprintf("MCP %s 启动失败：%v", sc.Name, err))
				warnMu.Unlock()
				return
			}
			if err := cli.Initialize(cCtx); err != nil {
				_ = cli.Close()
				warnMu.Lock()
				warnings = append(warnings, fmt.Sprintf("MCP %s 初始化失败：%v", sc.Name, err))
				warnMu.Unlock()
				return
			}
			tools, err := cli.ListTools(cCtx)
			if err != nil {
				_ = cli.Close()
				warnMu.Lock()
				warnings = append(warnings, fmt.Sprintf("MCP %s 获取工具列表失败：%v", sc.Name, err))
				warnMu.Unlock()
				return
			}
			srvSlug := sanitizeToolIdent(sc.Name)
			m.mu.Lock()
			if m.closed {
				m.mu.Unlock()
				_ = cli.Close()
				return
			}
			m.clients = append(m.clients, cli)
			for _, t := range tools {
				fullName := "mcp__" + srvSlug + "__" + sanitizeToolIdent(t.Name)
				if len(fullName) > 64 {
					fullName = fullName[:64]
				}
				// Ensure unique tool name
				baseName := fullName
				for idx := 2; ; idx++ {
					if _, exists := m.routes[fullName]; !exists {
						break
					}
					fullName = fmt.Sprintf("%s_%d", baseName, idx)
				}
				td := t
				td.Name = fullName
				if td.Description != "" {
					td.Description = fmt.Sprintf("[MCP:%s] %s", sc.Name, td.Description)
				} else {
					td.Description = fmt.Sprintf("[MCP:%s] %s", sc.Name, t.Name)
				}
				m.tools = append(m.tools, td)
				m.routes[fullName] = mcpToolRoute{
					serverName: sc.Name,
					origName:   t.Name,
					client:     cli,
				}
			}
			m.mu.Unlock()
		}()
	}
	wg.Wait()
	return warnings
}

func (m *MCPManager) ToolDefs() []AgentToolDef {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]AgentToolDef(nil), m.tools...)
}

func (m *MCPManager) HasTool(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.routes[name]
	return ok
}

func (m *MCPManager) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	m.mu.Lock()
	route, ok := m.routes[name]
	m.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("未找到 MCP 工具：%s", name)
	}
	return route.client.CallTool(ctx, route.origName, args)
}

func (m *MCPManager) Close() {
	m.mu.Lock()
	m.closed = true
	clients := append([]mcpClient(nil), m.clients...)
	m.clients = nil
	m.tools = nil
	m.routes = make(map[string]mcpToolRoute)
	m.mu.Unlock()
	for _, c := range clients {
		_ = c.Close()
	}
}
