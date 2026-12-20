package sources

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Shared keep-alive HTTP transport + short-TTL MCP session cache across NewMCPClient calls
// so Dida365 / Yunxiao writebacks & closes reuse TLS connections and MCP sessions instead of
// paying fresh DNS + TLS + initialize handshakes on every single click.
var (
	sharedMCPTransport = func() *http.Transport {
		if base, ok := http.DefaultTransport.(*http.Transport); ok {
			t := base.Clone()
			t.MaxIdleConns = 64
			t.MaxIdleConnsPerHost = 16
			// Cloud gateways (e.g. Alibaba Cloud SLB / openapi-rdc.aliyuncs.com) frequently close idle
			// keep-alive sockets after ~30-60s; keeping IdleConnTimeout at 25s avoids POSTing onto dead sockets.
			t.IdleConnTimeout = 25 * time.Second
			return t
		}
		return &http.Transport{MaxIdleConns: 64, MaxIdleConnsPerHost: 16, IdleConnTimeout: 25 * time.Second}
	}()
	mcpSessionCacheMu     sync.Mutex
	mcpSessionCache       = map[string]cachedMCPSession{}
	mcpSessionInitStripes [32]sync.Mutex
)

// CloseIdleMCPConnections flushes pooled keep-alive MCP sockets (e.g. after OS sleep/hibernate wake).
func CloseIdleMCPConnections() {
	sharedMCPTransport.CloseIdleConnections()
}

type cachedMCPSession struct {
	id        string
	stateless bool
	updatedAt time.Time
}

const (
	mcpSessionCacheTTL        = 12 * time.Minute
	mcpSessionCacheMaxEntries = 64
)

func mcpSessionInitStripe(endpoint string) *sync.Mutex {
	norm := strings.ToLower(strings.TrimRight(strings.TrimSpace(endpoint), "/"))
	h := fnv.New32a()
	_, _ = h.Write([]byte(norm))
	return &mcpSessionInitStripes[h.Sum32()%uint32(len(mcpSessionInitStripes))]
}

func mcpSessionCacheKey(endpoint, bearer string, headers map[string]string) string {
	if len(headers) == 0 {
		return endpoint + "\x00" + bearer
	}
	keys := make([]string, 0, len(headers))
	for k := range headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(endpoint)
	b.WriteByte(0)
	b.WriteString(bearer)
	for _, k := range keys {
		b.WriteByte(0)
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(headers[k])
	}
	return b.String()
}

func loadCachedMCPSession(endpoint, bearer string, headers map[string]string) (sid string, stateless bool, ok bool) {
	key := mcpSessionCacheKey(endpoint, bearer, headers)
	mcpSessionCacheMu.Lock()
	defer mcpSessionCacheMu.Unlock()
	ent, found := mcpSessionCache[key]
	if !found || (ent.id == "" && !ent.stateless) || time.Since(ent.updatedAt) > mcpSessionCacheTTL {
		if found {
			delete(mcpSessionCache, key)
		}
		return "", false, false
	}
	return ent.id, ent.stateless, true
}

func saveCachedMCPSession(endpoint, bearer string, headers map[string]string, sid string, stateless bool) {
	if endpoint == "" || (sid == "" && !stateless) {
		return
	}
	key := mcpSessionCacheKey(endpoint, bearer, headers)
	now := time.Now()
	mcpSessionCacheMu.Lock()
	mcpSessionCache[key] = cachedMCPSession{id: sid, stateless: stateless, updatedAt: now}
	if len(mcpSessionCache) > mcpSessionCacheMaxEntries {
		for k, ent := range mcpSessionCache {
			if now.Sub(ent.updatedAt) > mcpSessionCacheTTL {
				delete(mcpSessionCache, k)
			}
		}
		for len(mcpSessionCache) > mcpSessionCacheMaxEntries {
			var oldestKey string
			var oldestAt time.Time
			for k, ent := range mcpSessionCache {
				if oldestKey == "" || ent.updatedAt.Before(oldestAt) {
					oldestKey = k
					oldestAt = ent.updatedAt
				}
			}
			if oldestKey == "" {
				break
			}
			delete(mcpSessionCache, oldestKey)
		}
	}
	mcpSessionCacheMu.Unlock()
}

func clearCachedMCPSession(endpoint, bearer string, headers map[string]string, sid string) {
	key := mcpSessionCacheKey(endpoint, bearer, headers)
	mcpSessionCacheMu.Lock()
	if ent, ok := mcpSessionCache[key]; ok && (sid == "" || ent.id == sid || ent.stateless) {
		delete(mcpSessionCache, key)
	}
	mcpSessionCacheMu.Unlock()
}

var mcpToolPrefixPref sync.Map // endpoint -> bool (true = keep prefix, false = strip prefix)

// MCPClient is a minimal, thread-safe Streamable HTTP MCP JSON-RPC 2.0 client.
type MCPClient struct {
	endpoint        string
	bearer          string
	headers         map[string]string
	stripToolPrefix string
	httpClient      *http.Client

	mu          sync.Mutex
	initMu      sync.Mutex
	initialized bool
	sessionID   string
	seededSID   string
	nextID      atomic.Int64
}

func NewMCPClient(endpoint, bearer string, timeout time.Duration) *MCPClient {
	if timeout <= 0 {
		timeout = 18 * time.Second
	}
	ep := strings.TrimSpace(endpoint)
	tok := strings.TrimSpace(bearer)
	return &MCPClient{
		endpoint:   ep,
		bearer:     tok,
		httpClient: &http.Client{Timeout: timeout, Transport: sharedMCPTransport},
	}
}

func (c *MCPClient) WithHeaders(hdrs map[string]string) *MCPClient {
	if len(hdrs) > 0 {
		c.headers = hdrs
	}
	return c
}

// WithStripToolPrefix instructs CallTool to prefer unprefixed tool names (e.g. "search_workitems" instead of
// "yunxiao__search_workitems") for direct/standalone MCP servers, with automatic fallback to the prefixed name.
func (c *MCPClient) WithStripToolPrefix(prefix string) *MCPClient {
	c.stripToolPrefix = strings.TrimSpace(prefix)
	return c
}

func isMCPToolNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "tool not found") ||
		strings.Contains(low, "unknown tool") ||
		(strings.Contains(low, "not found") && strings.Contains(low, "tool")) ||
		strings.Contains(low, "does not exist") ||
		strings.Contains(low, "-32601") ||
		strings.Contains(low, "method not found")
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

func isTransientMCPTransportErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	low := strings.ToLower(err.Error())
	for _, needle := range []string{
		"eof",
		"connection reset",
		"forcibly closed",
		"broken pipe",
		"client connection lost",
		"use of closed network connection",
		"tls handshake timeout",
		"timeout awaiting response headers",
		"i/o timeout",
		"client.timeout exceeded",
		"mcp http 502",
		"mcp http 503",
		"mcp http 504",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

func isMCPConnectionDropErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "eof") ||
		strings.Contains(low, "connection reset") ||
		strings.Contains(low, "forcibly closed") ||
		strings.Contains(low, "broken pipe") ||
		strings.Contains(low, "client connection lost") ||
		strings.Contains(low, "closed network connection")
}

func sleepMCPBackoff(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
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
// When WithStripToolPrefix is configured (for non-Magpie / direct official MCP endpoints), it automatically adapts
// between unprefixed tool names ("search_workitems") and prefixed names ("yunxiao__search_workitems").
func (c *MCPClient) CallTool(ctx context.Context, toolName string, arguments map[string]any) (string, error) {
	if c.stripToolPrefix == "" || !strings.HasPrefix(toolName, c.stripToolPrefix) {
		return c.callToolDirect(ctx, toolName, arguments)
	}
	stripped := strings.TrimPrefix(toolName, c.stripToolPrefix)
	keepPrefix := false
	if v, ok := mcpToolPrefixPref.Load(c.endpoint); ok {
		if b, okB := v.(bool); okB {
			keepPrefix = b
		}
	}
	primary, secondary := stripped, toolName
	if keepPrefix {
		primary, secondary = toolName, stripped
	}
	out, err := c.callToolDirect(ctx, primary, arguments)
	if err == nil {
		return out, nil
	}
	if !isMCPToolNotFoundErr(err) || ctx.Err() != nil {
		return out, err
	}
	out2, err2 := c.callToolDirect(ctx, secondary, arguments)
	if err2 == nil {
		mcpToolPrefixPref.Store(c.endpoint, !keepPrefix)
		return out2, nil
	}
	return out, err
}

func (c *MCPClient) callToolDirect(ctx context.Context, toolName string, arguments map[string]any) (string, error) {
	if c.endpoint == "" {
		return "", errors.New("mcp: endpoint is empty")
	}
	if err := c.ensureSession(ctx); err != nil {
		return "", err
	}
	c.mu.Lock()
	usedSID := c.sessionID
	wasSeeded := usedSID != "" && usedSID == c.seededSID
	c.mu.Unlock()
	if arguments == nil {
		arguments = map[string]any{}
	}
	raw, err := c.doRPC(ctx, "tools/call", map[string]any{
		"name":      toolName,
		"arguments": arguments,
	})
	if err != nil {
		mutating := isMutatingMCPTool(toolName)
		// 1. Retry transient transport/gateway errors (dead keep-alive EOF, TCP reset, 502/503/504, timeout)
		//    for read-only tools ONLY so mutating tools never double-execute.
		if !mutating && ctx.Err() == nil && isTransientMCPTransportErr(err) {
			for _, backoff := range []time.Duration{250 * time.Millisecond, 600 * time.Millisecond} {
				if isMCPConnectionDropErr(err) {
					sharedMCPTransport.CloseIdleConnections()
				}
				if !sleepMCPBackoff(ctx, backoff) {
					break
				}
				raw, err = c.doRPC(ctx, "tools/call", map[string]any{
					"name":      toolName,
					"arguments": arguments,
				})
				if err == nil || !isTransientMCPTransportErr(err) || ctx.Err() != nil {
					break
				}
			}
		}
	}
	if err != nil {
		// 2. Retry once on transport-level session rejection:
		// - read-only tools: any session/401/404/not-initialized error
		// - mutating tools: ONLY if we sent a pre-cached session ID and server rejected the session before executing
		errLow := strings.ToLower(err.Error())
		looksSessionErr := strings.Contains(errLow, "session") || strings.Contains(errLow, "401") || strings.Contains(errLow, "404") || strings.Contains(errLow, "not initialized")
		preExecCachedReject := wasSeeded && (strings.Contains(errLow, "http 404") || strings.Contains(errLow, "session") || strings.Contains(errLow, "not initialized"))
		if ctx.Err() != nil || !looksSessionErr || (isMutatingMCPTool(toolName) && !preExecCachedReject) {
			return "", err
		}
		c.initMu.Lock()
		c.mu.Lock()
		if c.sessionID == usedSID {
			c.sessionID = ""
		}
		c.initialized = false
		c.seededSID = ""
		c.mu.Unlock()
		clearCachedMCPSession(c.endpoint, c.bearer, c.headers, usedSID)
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
	ready := c.initialized || c.sessionID != ""
	if !ready {
		if cached, stateless, ok := loadCachedMCPSession(c.endpoint, c.bearer, c.headers); ok {
			if cached != "" {
				c.sessionID = cached
				c.seededSID = cached
			}
			if cached != "" || stateless {
				c.initialized = true
				ready = true
			}
		}
	}
	c.mu.Unlock()
	if ready {
		return nil
	}
	// Serialize initialize handshakes per normalized endpoint stripe across ephemeral clients (eliminates thundering herd without leaking bearer keys).
	epMu := mcpSessionInitStripe(c.endpoint)
	epMu.Lock()
	defer epMu.Unlock()
	c.mu.Lock()
	if !c.initialized && c.sessionID == "" {
		if cached, stateless, ok := loadCachedMCPSession(c.endpoint, c.bearer, c.headers); ok {
			if cached != "" {
				c.sessionID = cached
				c.seededSID = cached
			}
			if cached != "" || stateless {
				c.initialized = true
				c.mu.Unlock()
				return nil
			}
		}
	} else {
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()
	c.initMu.Lock()
	defer c.initMu.Unlock()
	return c.ensureSessionLocked(ctx)
}

func (c *MCPClient) ensureSessionLocked(ctx context.Context) error {
	c.mu.Lock()
	ready := c.initialized || c.sessionID != ""
	c.mu.Unlock()
	if ready {
		return nil
	}
	initParams := map[string]any{
		"protocolVersion": "2025-03-26",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]string{"name": "starhelm", "version": "1.0.0"},
	}
	_, err := c.doRPC(ctx, "initialize", initParams)
	if err != nil && ctx.Err() == nil && isTransientMCPTransportErr(err) {
		if isMCPConnectionDropErr(err) {
			sharedMCPTransport.CloseIdleConnections()
		}
		if sleepMCPBackoff(ctx, 250*time.Millisecond) {
			_, err = c.doRPC(ctx, "initialize", initParams)
		}
	}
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
		// Drain remaining error body (up to 16KB) so HTTP/1.1 keep-alive connection stays reusable.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16384))
		if resp.StatusCode == 400 || resp.StatusCode == 401 || resp.StatusCode == 404 {
			c.mu.Lock()
			badSID := c.sessionID
			c.sessionID = ""
			c.initialized = false
			c.seededSID = ""
			c.mu.Unlock()
			clearCachedMCPSession(c.endpoint, c.bearer, c.headers, badSID)
		}
		if resp.StatusCode == 429 {
			if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
				return nil, fmt.Errorf("mcp HTTP 429 (Retry-After: %s): %s", ra, strings.TrimSpace(string(b)))
			}
		}
		return nil, fmt.Errorf("mcp HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		c.mu.Lock()
		c.sessionID = sid
		c.initialized = true
		c.mu.Unlock()
		saveCachedMCPSession(c.endpoint, c.bearer, c.headers, sid, false)
	} else {
		c.mu.Lock()
		curSID := c.sessionID
		if method == "initialize" {
			c.initialized = true
		}
		c.mu.Unlock()
		if curSID != "" {
			saveCachedMCPSession(c.endpoint, c.bearer, c.headers, curSID, false)
		} else if method == "initialize" {
			// Stateless Streamable HTTP MCP gateway (e.g. Alibaba Cloud Yunxiao official MCP):
			// cache initialized state so subsequent CallTool calls skip redundant serialized initialize handshakes.
			saveCachedMCPSession(c.endpoint, c.bearer, c.headers, "", true)
		}
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	var bodyBytes []byte
	if strings.Contains(ct, "text/event-stream") {
		bodyBytes, err = readSSEData(io.LimitReader(resp.Body, maxMCPSSEBytes+1), id)
	} else {
		bodyBytes, err = io.ReadAll(io.LimitReader(resp.Body, maxMCPSSEBytes))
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

const maxMCPSSEBytes = 8 * 1024 * 1024

var errMCPSSELimitExceeded = errors.New("mcp sse stream exceeded 8 MiB limit")

type sseLimitReader struct {
	r        io.Reader
	n        int64
	limit    int64
	exceeded bool
}

func (l *sseLimitReader) Read(p []byte) (int, error) {
	if l.exceeded {
		return 0, errMCPSSELimitExceeded
	}
	rem := l.limit - l.n + 1
	if int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := l.r.Read(p)
	l.n += int64(n)
	if l.n > l.limit {
		l.exceeded = true
		return 0, errMCPSSELimitExceeded
	}
	return n, err
}

type sseRPCEnvelope struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

func isJSONPresentNonNull(raw json.RawMessage) bool {
	b := bytes.TrimSpace(raw)
	return len(b) > 0 && !bytes.Equal(b, []byte("null"))
}

func readSSEData(r io.Reader, expectedID int64) ([]byte, error) {
	lr := &sseLimitReader{r: r, limit: maxMCPSSEBytes}
	scanner := bufio.NewScanner(lr)
	scanner.Buffer(make([]byte, 64*1024), maxMCPSSEBytes+1024)

	var (
		dataLines []string
		matched   []byte
		fallback  []byte
		firstLine = true
	)

	flushEvent := func() {
		if len(dataLines) == 0 {
			return
		}
		raw := strings.TrimSpace(strings.Join(dataLines, "\n"))
		dataLines = dataLines[:0]
		if raw == "" || !strings.HasPrefix(raw, "{") {
			return
		}
		var env sseRPCEnvelope
		if err := json.Unmarshal([]byte(raw), &env); err != nil {
			return
		}
		hasResult := len(bytes.TrimSpace(env.Result)) > 0
		hasNonNullResult := isJSONPresentNonNull(env.Result)
		hasError := isJSONPresentNonNull(env.Error)
		// Ignore pure JSON-RPC notifications / server-initiated requests so trailing
		// notifications/progress never clobber the actual RPC response.
		if strings.TrimSpace(env.Method) != "" && !hasNonNullResult && !hasError {
			return
		}
		payload := []byte(raw)
		if expectedID != 0 {
			var idVal int64
			if isJSONPresentNonNull(env.ID) && json.Unmarshal(env.ID, &idVal) == nil && idVal == expectedID {
				matched = payload
				return
			}
			if hasResult || hasError {
				fallback = payload
			}
			return
		}
		if hasResult || hasError {
			matched = payload
		} else if fallback == nil {
			fallback = payload
		}
	}

	for scanner.Scan() {
		line := scanner.Text()
		if firstLine {
			line = strings.TrimPrefix(line, "\uFEFF")
			firstLine = false
		}
		if line == "" {
			flushEvent()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "data:") {
			val := strings.TrimPrefix(line, "data:")
			if strings.HasPrefix(val, " ") {
				val = val[1:]
			}
			dataLines = append(dataLines, val)
		} else if line == "data" {
			dataLines = append(dataLines, "")
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	flushEvent()
	if len(matched) > 0 {
		return matched, nil
	}
	if len(fallback) > 0 {
		return fallback, nil
	}
	return nil, errors.New("mcp sse stream contained no json payload")
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}
