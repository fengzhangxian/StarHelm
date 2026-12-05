package mcpserver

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
	"path/filepath"
	"strings"
	"time"

	"starhelm/internal/buildinfo"
	"starhelm/internal/domain"
	"starhelm/internal/store"

	"github.com/google/uuid"
)

// ClientConfigBundle holds ready-to-copy MCP client configurations for StarHelm.
type ClientConfigBundle struct {
	ExePath      string   `json:"exePath"`
	DataDir      string   `json:"dataDir"`
	ToolCount    int      `json:"toolCount"`
	ToolNames    []string `json:"toolNames"`
	JSONConfig   string   `json:"jsonConfig"`
	TOMLConfig   string   `json:"tomlConfig"`
	CLICommand   string   `json:"cliCommand"`
}

// BuildClientConfigs builds copy-pasteable MCP Server snippets for Claude/Cursor/Antigravity/Codex/Magpie.
func BuildClientConfigs(exePath, dataDir string, customDataDir bool) ClientConfigBundle {
	cleanExe := filepath.Clean(strings.TrimSpace(exePath))
	args := []string{"--mcp"}
	if customDataDir && strings.TrimSpace(dataDir) != "" {
		args = append(args, "--data-dir", filepath.Clean(dataDir))
	}
	mcpObj := map[string]any{
		"mcpServers": map[string]any{
			"starhelm": map[string]any{
				"command": cleanExe,
				"args":    args,
			},
		},
	}
	jb, _ := json.MarshalIndent(mcpObj, "", "  ")

	escapedExe := strings.ReplaceAll(cleanExe, `\`, `\\`)
	tomlArgs := `["--mcp"]`
	cliArgs := `--mcp`
	if customDataDir && strings.TrimSpace(dataDir) != "" {
		escDir := strings.ReplaceAll(filepath.Clean(dataDir), `\`, `\\`)
		tomlArgs = fmt.Sprintf(`["--mcp", "--data-dir", "%s"]`, escDir)
		cliArgs = fmt.Sprintf(`--mcp --data-dir "%s"`, filepath.Clean(dataDir))
	}
	tomlCfg := fmt.Sprintf("[mcp_servers.starhelm]\ncommand = \"%s\"\nargs = %s\n", escapedExe, tomlArgs)
	cliCmd := fmt.Sprintf(`claude mcp add starhelm -- "%s" %s`, cleanExe, cliArgs)

	defs := ToolDefinitions()
	names := make([]string, 0, len(defs))
	for _, d := range defs {
		names = append(names, d.Name)
	}
	return ClientConfigBundle{
		ExePath:    cleanExe,
		DataDir:    filepath.Clean(dataDir),
		ToolCount:  len(defs),
		ToolNames:  names,
		JSONConfig: string(jb),
		TOMLConfig: tomlCfg,
		CLICommand: cliCmd,
	}
}

// ToolDefinition describes one MCP tool exposed by StarHelm.
type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// ToolDefinitions returns all MCP tools exposed by StarHelm.
func ToolDefinitions() []ToolDefinition {
	return []ToolDefinition{
		{
			Name:        "get_snapshot_summary",
			Description: "获取星舵当前全景状态：任务数量统计、待确认检查点、工位在线状态、同步源状态与自动化摘要。",
			InputSchema: objSchema(nil, nil),
		},
		{
			Name:        "list_tasks",
			Description: "列出星舵管理的任务清单，支持按状态（inbox/queued/running/needs_me/paused/review/done/failed/cancelled/archived）、来源（yunxiao/dida365/dingtalk_dida/local）和关键词过滤。",
			InputSchema: objSchema(map[string]any{
				"status": map[string]any{"type": "string", "description": "可选任务状态过滤，留空返回全部未归档任务"},
				"source": map[string]any{"type": "string", "description": "可选来源过滤：yunxiao | dida365 | dingtalk_dida | local"},
				"search": map[string]any{"type": "string", "description": "可选关键词过滤（匹配标题/描述/提出人/标签）"},
				"limit":  map[string]any{"type": "integer", "description": "返回最大条数，默认 50，最大 200"},
			}, nil),
		},
		{
			Name:        "get_task",
			Description: "读取单条任务的完整详情，包括需求描述、字段、评论、检查点、最近执行步骤、附件与子任务列表。",
			InputSchema: objSchema(map[string]any{
				"taskId": map[string]any{"type": "string", "description": "任务 ID"},
			}, []string{"taskId"}),
		},
		{
			Name:        "get_task_screen",
			Description: "读取任务的实时终端画面内容（适用于 Orca / TUI / PTY 智能体会话）。",
			InputSchema: objSchema(map[string]any{
				"taskId":   map[string]any{"type": "string", "description": "任务 ID"},
				"maxChars": map[string]any{"type": "integer", "description": "最大返回字符数（取尾部最新内容），默认 12000"},
			}, []string{"taskId"}),
		},
		{
			Name:        "create_task",
			Description: "在星舵收件箱中创建一条新的本地待办任务。",
			InputSchema: objSchema(map[string]any{
				"title":       map[string]any{"type": "string", "description": "任务标题"},
				"description": map[string]any{"type": "string", "description": "任务详细描述"},
				"priority":    map[string]any{"type": "integer", "description": "优先级 0-5"},
				"due":         map[string]any{"type": "string", "description": "截止时间，如 2026-12-05 或 今日 18:00"},
				"tags":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"repoPath":    map[string]any{"type": "string", "description": "关联工作区/仓库路径"},
			}, []string{"title"}),
		},
		{
			Name:        "update_task",
			Description: "更新任务的标题、描述、补充说明、优先级、截止时间、标签或状态（可同步至云效/滴答）。",
			InputSchema: objSchema(map[string]any{
				"taskId":      map[string]any{"type": "string"},
				"title":       map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
				"extraNotes":  map[string]any{"type": "string"},
				"due":         map[string]any{"type": "string"},
				"priority":    map[string]any{"type": "integer"},
				"tags":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"statusId":    map[string]any{"type": "string"},
				"statusName":  map[string]any{"type": "string"},
			}, []string{"taskId"}),
		},
		{
			Name:        "add_comment",
			Description: "给指定任务追加一条评论（若绑定了云效/滴答清单且启用了双向同步，会自动同步回写远端）。",
			InputSchema: objSchema(map[string]any{
				"taskId":  map[string]any{"type": "string"},
				"content": map[string]any{"type": "string"},
			}, []string{"taskId", "content"}),
		},
		{
			Name:        "pin_task",
			Description: "置顶或取消置顶任务。",
			InputSchema: objSchema(map[string]any{
				"taskId": map[string]any{"type": "string"},
				"pinned": map[string]any{"type": "boolean"},
			}, []string{"taskId", "pinned"}),
		},
		{
			Name:        "archive_task",
			Description: "归档指定任务。",
			InputSchema: objSchema(map[string]any{
				"taskId": map[string]any{"type": "string"},
			}, []string{"taskId"}),
		},
		{
			Name:        "restore_task",
			Description: "恢复已归档或已取消的任务回到收件箱。",
			InputSchema: objSchema(map[string]any{
				"taskId": map[string]any{"type": "string"},
			}, []string{"taskId"}),
		},
		{
			Name:        "close_task",
			Description: "完成或流转任务状态（支持单个任务和批处理子项逐个指定目标状态，并同步回写云效/滴答）。",
			InputSchema: objSchema(map[string]any{
				"taskId":          map[string]any{"type": "string"},
				"note":            map[string]any{"type": "string", "description": "完结备注/评论"},
				"syncRemote":      map[string]any{"type": "boolean", "description": "是否同步远端平台"},
				"statusId":        map[string]any{"type": "string", "description": "目标状态 ID"},
				"statusName":      map[string]any{"type": "string", "description": "目标状态名称"},
				"subtaskIds":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"subtaskStatuses": map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
			}, []string{"taskId"}),
		},
		{
			Name:        "dispatch_tasks",
			Description: "将一条或多条待办任务派发到星舵智能体工位执行（需要星舵桌面端运行中）。",
			InputSchema: objSchema(map[string]any{
				"taskIds":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"stationId":  map[string]any{"type": "string", "description": "工位 ID：orca | claude | codex | agy | t3code | cursor | custom:<id>"},
				"strategy":   map[string]any{"type": "string", "description": "merge（合并为一个会话）| split（拆分独立会话）"},
				"repoPath":   map[string]any{"type": "string"},
				"isCodeTask": map[string]any{"type": "boolean"},
				"mode":       map[string]any{"type": "string", "description": "readonly | editable | autonomous_local"},
				"model":      map[string]any{"type": "string"},
				"effort":     map[string]any{"type": "string"},
				"subAgent":   map[string]any{"type": "string"},
				"extraNotes": map[string]any{"type": "string"},
			}, []string{"taskIds", "stationId"}),
		},
		{
			Name:        "send_steer",
			Description: "向运行中、暂停或待验收任务的智能体会话发送追问/纠偏指令。",
			InputSchema: objSchema(map[string]any{
				"taskId": map[string]any{"type": "string"},
				"text":   map[string]any{"type": "string"},
			}, []string{"taskId", "text"}),
		},
		{
			Name:        "send_terminal_input",
			Description: "向任务的实时终端发送输入文本或控制键（如回车、Esc、Ctrl+C）。",
			InputSchema: objSchema(map[string]any{
				"taskId":    map[string]any{"type": "string"},
				"text":      map[string]any{"type": "string"},
				"enter":     map[string]any{"type": "boolean"},
				"interrupt": map[string]any{"type": "boolean"},
				"raw":       map[string]any{"type": "boolean"},
			}, []string{"taskId"}),
		},
		{
			Name:        "reply_checkpoint",
			Description: "回复当前处于「待我处理」检查点的智能体提问或授权请求，自动恢复执行。",
			InputSchema: objSchema(map[string]any{
				"taskId":  map[string]any{"type": "string"},
				"options": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"answer":  map[string]any{"type": "string"},
			}, []string{"taskId"}),
		},
		{
			Name:        "reset_task_to_inbox",
			Description: "将已暂停、失败、取消或待验收的任务退回「待派发」收件箱。",
			InputSchema: objSchema(map[string]any{"taskId": map[string]any{"type": "string"}}, []string{"taskId"}),
		},
		{
			Name:        "sync_desktop_session",
			Description: "立即向 Orca / T3 Code 桌面端同步指定任务的最新状态与终端画面。",
			InputSchema: objSchema(map[string]any{"taskId": map[string]any{"type": "string"}}, []string{"taskId"}),
		},
		{
			Name:        "append_subtasks",
			Description: "向正在执行或排队中的任务动态追加更多待办子项。",
			InputSchema: objSchema(map[string]any{
				"taskId":     map[string]any{"type": "string"},
				"addTaskIds": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"note":       map[string]any{"type": "string"},
			}, []string{"taskId", "addTaskIds"}),
		},
		{
			Name:        "abort_task",
			Description: "中止正在运行的任务。",
			InputSchema: objSchema(map[string]any{"taskId": map[string]any{"type": "string"}}, []string{"taskId"}),
		},
		{
			Name:        "review_accept",
			Description: "验收通过待验收任务并可选回写云效/滴答状态与备注。",
			InputSchema: objSchema(map[string]any{
				"taskId":          map[string]any{"type": "string"},
				"writeback":       map[string]any{"type": "boolean"},
				"note":            map[string]any{"type": "string"},
				"statusId":        map[string]any{"type": "string"},
				"statusName":      map[string]any{"type": "string"},
				"subtaskIds":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"subtaskStatuses": map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
			}, []string{"taskId"}),
		},
		{
			Name:        "review_rework",
			Description: "打回待验收任务要求智能体按反馈返工修改。",
			InputSchema: objSchema(map[string]any{
				"taskId":   map[string]any{"type": "string"},
				"feedback": map[string]any{"type": "string"},
			}, []string{"taskId", "feedback"}),
		},
		{
			Name:        "sync_sources",
			Description: "立即触发云效、滴答清单与钉钉来源同步。",
			InputSchema: objSchema(nil, nil),
		},
		{
			Name:        "recommend_task_batches",
			Description: "利用 AI 分析当前全部待派发任务，推荐合理的合并打包分组方案与单独处理项。",
			InputSchema: objSchema(map[string]any{
				"refresh": map[string]any{"type": "boolean", "description": "是否强制重新分析"},
			}, nil),
		},
		{
			Name:        "generate_close_comment",
			Description: "利用 AI 根据任务上下文与执行结果生成完结/流转评论。",
			InputSchema: objSchema(map[string]any{
				"taskId":       map[string]any{"type": "string"},
				"draft":        map[string]any{"type": "string"},
				"style":        map[string]any{"type": "string", "description": "concise | bugfix | qa_handoff | detailed | custom"},
				"customPrompt": map[string]any{"type": "string"},
			}, []string{"taskId"}),
		},
		{
			Name:        "list_automations",
			Description: "列出星舵所有自动化规则及其调度状态与最近执行记录摘要。",
			InputSchema: objSchema(nil, nil),
		},
		{
			Name:        "save_automation",
			Description: "新增或更新一条星舵自动化规则（支持 cron/interval/daily/weekly/manual/event 触发器、智能体/模型/提示词与回调配置）。",
			InputSchema: objSchema(map[string]any{
				"rule": map[string]any{"type": "object", "description": "AutomationRule JSON 对象"},
			}, []string{"rule"}),
		},
		{
			Name:        "run_automation",
			Description: "立即手动触发执行一条自动化规则。",
			InputSchema: objSchema(map[string]any{
				"id": map[string]any{"type": "string", "description": "自动化规则 ID"},
			}, []string{"id"}),
		},
		{
			Name:        "list_automation_runs",
			Description: "查看自动化规则的执行历史记录、任务关联与回调送达状态。",
			InputSchema: objSchema(map[string]any{
				"automationId": map[string]any{"type": "string", "description": "可选规则 ID，留空返回全部最近记录"},
				"limit":        map[string]any{"type": "integer"},
			}, nil),
		},
		{
			Name:        "call_action",
			Description: "高级通用入口：按动作名与 JSON 参数直接调用星舵底层任意 RPC 操作（支持全部操作）。",
			InputSchema: objSchema(map[string]any{
				"action":  map[string]any{"type": "string", "description": "星舵 RPC 动作名，如 snapshot、appendSubtasks、syncDesktopSession 等"},
				"payload": map[string]any{"type": "object", "description": "传递给该动作的 JSON 参数对象"},
			}, []string{"action"}),
		},
	}
}

func objSchema(props map[string]any, required []string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	s := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

// Server serves JSON-RPC 2.0 MCP requests over stdio, proxying live actions to the running StarHelm GUI
// via authenticated loopback HTTP and falling back gracefully to WAL SQLite for offline CRUD/reads.
type Server struct {
	dataRoot string
	store    *store.Store
	rpcCall  func(ctx context.Context, action string, raw json.RawMessage) (any, bool, error)
}

// NewServer constructs an MCP server bound to dataRoot (optionally with an injected store or live RPC handler for tests).
func NewServer(dataRoot string, st *store.Store, liveRPC func(ctx context.Context, action string, raw json.RawMessage) (any, error)) *Server {
	s := &Server{
		dataRoot: dataRoot,
		store:    st,
	}
	if liveRPC != nil {
		s.rpcCall = func(ctx context.Context, action string, raw json.RawMessage) (any, bool, error) {
			res, err := liveRPC(ctx, action, raw)
			return res, true, err
		}
	} else {
		s.rpcCall = s.callRunningGUI
	}
	return s
}

// RunStdio runs the StarHelm MCP server reading newline-delimited JSON-RPC 2.0 messages from in and writing responses to out.
func RunStdio(ctx context.Context, dataRoot string, in io.Reader, out io.Writer) error {
	st, err := store.Open(dataRoot)
	if err != nil {
		return fmt.Errorf("open starhelm store: %w", err)
	}
	defer st.Close()

	srv := NewServer(dataRoot, st, nil)
	return srv.ServeStream(ctx, in, out)
}

func (s *Server) ServeStream(ctx context.Context, in io.Reader, out io.Writer) error {
	br := bufio.NewReaderSize(in, 256*1024)
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)

	for {
		if ctx.Err() != nil {
			return nil
		}
		line, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			resp := s.HandleMessage(ctx, bytes.TrimSpace(line))
			if resp != nil {
				if wErr := enc.Encode(resp); wErr != nil {
					return wErr
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// HandleMessage processes a single JSON-RPC 2.0 message and returns nil for notifications.
func (s *Server) HandleMessage(ctx context.Context, raw []byte) any {
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return &rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
		}
	}
	isNotification := len(bytes.TrimSpace(req.ID)) == 0 || bytes.Equal(bytes.TrimSpace(req.ID), []byte("null"))

	switch req.Method {
	case "initialize":
		proto := "2024-11-05"
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if json.Unmarshal(req.Params, &p) == nil && strings.TrimSpace(p.ProtocolVersion) != "" {
			proto = strings.TrimSpace(p.ProtocolVersion)
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": proto,
				"capabilities": map[string]any{
					"tools":     map[string]any{},
					"resources": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "starhelm",
					"version": buildinfo.Version,
				},
			},
		}

	case "notifications/initialized", "notifications/cancelled":
		return nil

	case "ping":
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}

	case "tools/list":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": ToolDefinitions()},
		}

	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid params"}}
		}
		result, err := s.callTool(ctx, strings.TrimSpace(p.Name), p.Arguments)
		if err != nil {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": "Error: " + err.Error()}},
				},
			}
		}
		text := formatJSONText(result)
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": text}},
			},
		}

	case "resources/list":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"resources": []map[string]any{
					{"uri": "starhelm://tasks", "name": "StarHelm All Active Tasks", "mimeType": "application/json"},
					{"uri": "starhelm://inbox", "name": "StarHelm Pending Inbox Tasks", "mimeType": "application/json"},
					{"uri": "starhelm://checkpoints", "name": "StarHelm Active Checkpoints", "mimeType": "application/json"},
					{"uri": "starhelm://automations", "name": "StarHelm Automation Rules", "mimeType": "application/json"},
				},
			},
		}

	case "resources/read":
		var p struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid params"}}
		}
		data, err := s.readResource(ctx, strings.TrimSpace(p.URI))
		if err != nil {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32000, Message: err.Error()}}
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"contents": []map[string]any{{"uri": p.URI, "mimeType": "application/json", "text": formatJSONText(data)}},
			},
		}

	default:
		if isNotification {
			return nil
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}

func (s *Server) callRunningGUI(ctx context.Context, action string, raw json.RawMessage) (any, bool, error) {
	if s.dataRoot == "" {
		return nil, false, nil
	}
	addrBytes, err := os.ReadFile(filepath.Join(s.dataRoot, "wake.addr"))
	if err != nil {
		return nil, false, nil
	}
	tokBytes, err := os.ReadFile(filepath.Join(s.dataRoot, "wake.token"))
	if err != nil {
		return nil, false, nil
	}
	addr := strings.TrimSpace(string(addrBytes))
	token := strings.TrimSpace(string(tokBytes))
	if !strings.HasPrefix(addr, "127.0.0.1:") || token == "" {
		return nil, false, nil
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage(`{}`)
	}
	bodyBytes, _ := json.Marshal(map[string]any{
		"action":  action,
		"payload": raw,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/rpc", bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	tr := &http.Transport{Proxy: nil}
	defer tr.CloseIdleConnections()
	client := &http.Client{Timeout: 90 * time.Second, Transport: tr}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusServiceUnavailable {
		return nil, false, nil
	}
	var rpcResp struct {
		OK     bool   `json:"ok"`
		Result any    `json:"result"`
		Error  string `json:"error"`
	}
	if decErr := json.NewDecoder(resp.Body).Decode(&rpcResp); decErr != nil {
		return nil, true, decErr
	}
	if !rpcResp.OK {
		return nil, true, errors.New(rpcResp.Error)
	}
	return rpcResp.Result, true, nil
}

func (s *Server) proxyAction(ctx context.Context, action string, raw json.RawMessage) (any, error) {
	if s.rpcCall != nil {
		res, connected, err := s.rpcCall(ctx, action, raw)
		if connected {
			return res, err
		}
	}
	return nil, fmt.Errorf("此操作（%s）需要星舵桌面端（StarHelm.exe）处于运行状态", action)
}

func (s *Server) readResource(ctx context.Context, uri string) (any, error) {
	switch uri {
	case "starhelm://tasks":
		return s.callTool(ctx, "list_tasks", json.RawMessage(`{"limit":100}`))
	case "starhelm://inbox":
		return s.callTool(ctx, "list_tasks", json.RawMessage(`{"status":"inbox","limit":100}`))
	case "starhelm://checkpoints":
		tasks, err := s.listTasksFallback(ctx, "", "", "", 200)
		if err != nil {
			return nil, err
		}
		var out []map[string]any
		for _, t := range tasks {
			if t.ActiveCheckpoint != nil {
				out = append(out, map[string]any{
					"taskId":     t.ID,
					"taskTitle":  t.Title,
					"status":     t.Status,
					"checkpoint": t.ActiveCheckpoint,
				})
			}
		}
		return out, nil
	case "starhelm://automations":
		return s.callTool(ctx, "list_automations", json.RawMessage(`{}`))
	default:
		return nil, fmt.Errorf("unknown resource URI: %s", uri)
	}
}

func (s *Server) callTool(ctx context.Context, name string, args json.RawMessage) (any, error) {
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage(`{}`)
	}
	switch name {
	case "get_snapshot_summary":
		if res, ok, err := s.rpcCall(ctx, "snapshot", json.RawMessage(`{}`)); ok && err == nil {
			if m, okMap := res.(map[string]any); okMap {
				tasksRaw, _ := m["tasks"].([]any)
				counts := map[string]int{}
				var cps []map[string]any
				for _, item := range tasksRaw {
					tm, _ := item.(map[string]any)
					st, _ := tm["st"].(string)
					counts[st]++
					if tm["activeCheckpoint"] != nil {
						cps = append(cps, map[string]any{
							"taskId":     tm["id"],
							"title":      tm["title"],
							"checkpoint": tm["activeCheckpoint"],
						})
					}
				}
				return map[string]any{
					"guiConnected":      true,
					"countsByStatus":    counts,
					"totalTasks":        len(tasksRaw),
					"activeCheckpoints": cps,
					"stations":          m["stations"],
					"sources":           m["sources"],
				}, nil
			}
		}
		if s.store == nil {
			return nil, errors.New("store unavailable")
		}
		allTasks, err := s.store.ListTasks(ctx)
		if err != nil {
			return nil, err
		}
		counts := map[string]int{}
		totalActive := 0
		for _, t := range allTasks {
			if t.Status == domain.StatusArchived {
				continue
			}
			totalActive++
			counts[string(t.Status)]++
		}
		return map[string]any{
			"guiConnected":   false,
			"countsByStatus": counts,
			"totalTasks":     totalActive,
		}, nil

	case "list_tasks":
		var p struct {
			Status string `json:"status"`
			Source string `json:"source"`
			Search string `json:"search"`
			Limit  int    `json:"limit"`
		}
		_ = json.Unmarshal(args, &p)
		tasks, err := s.listTasksFallback(ctx, p.Status, p.Source, p.Search, p.Limit)
		if err != nil {
			return nil, err
		}
		out := make([]map[string]any, 0, len(tasks))
		for _, t := range tasks {
			item := map[string]any{
				"id":           t.ID,
				"title":        t.Title,
				"status":       t.Status,
				"phase":        t.Phase,
				"source":       t.Source,
				"sourceLabel":  t.SourceLabel,
				"sourceStatus": t.SourceStatus,
				"priority":     t.Priority,
				"due":          t.DueAt,
				"stationId":    t.StationID,
				"repoPath":     t.RepoPath,
				"pinned":       t.Pinned,
				"tags":         t.Tags,
				"subtaskCount": len(t.Subtasks),
			}
			if t.ActiveCheckpoint != nil {
				item["hasActiveCheckpoint"] = true
				item["checkpointPrompt"] = t.ActiveCheckpoint.Prompt
			}
			out = append(out, item)
		}
		return map[string]any{"count": len(out), "tasks": out}, nil

	case "get_task":
		var p struct {
			TaskID string `json:"taskId"`
		}
		if err := json.Unmarshal(args, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
			return nil, errors.New("taskId 不能为空")
		}
		if s.store == nil {
			return s.proxyAction(ctx, "snapshot", json.RawMessage(`{}`))
		}
		t, err := s.store.GetTask(ctx, strings.TrimSpace(p.TaskID))
		if err != nil || t == nil {
			return nil, errors.New("任务不存在")
		}
		// Keep response lean by omitting huge liveScreen (use get_task_screen for that)
		tCopy := *t
		tCopy.LiveScreen = ""
		return tCopy, nil

	case "get_task_screen":
		var p struct {
			TaskID   string `json:"taskId"`
			MaxChars int    `json:"maxChars"`
		}
		if err := json.Unmarshal(args, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
			return nil, errors.New("taskId 不能为空")
		}
		if p.MaxChars <= 0 {
			p.MaxChars = 12000
		}
		tid := strings.TrimSpace(p.TaskID)
		var scr string
		if res, ok, err := s.rpcCall(ctx, "getTaskScreen", json.RawMessage(fmt.Sprintf(`{"taskId":%q}`, tid))); ok && err == nil {
			if m, okM := res.(map[string]any); okM {
				scr, _ = m["screen"].(string)
			}
		}
		if scr == "" && s.store != nil {
			scr, _ = s.store.GetTaskScreen(ctx, tid)
		}
		if r := []rune(scr); len(r) > p.MaxChars {
			scr = "…\n" + string(r[len(r)-p.MaxChars:])
		}
		return map[string]any{"taskId": tid, "screen": scr, "length": len([]rune(scr))}, nil

	case "create_task":
		var p struct {
			Title        string   `json:"title"`
			Description  string   `json:"description"`
			Priority     int      `json:"priority"`
			Due          string   `json:"due"`
			Tags         []string `json:"tags"`
			RepoPath     string   `json:"repoPath"`
			TargetSource string   `json:"targetSource"`
			ProjectID    string   `json:"projectId"`
			IsCodeTask   bool     `json:"isCodeTask"`
		}
		if err := json.Unmarshal(args, &p); err != nil || strings.TrimSpace(p.Title) == "" {
			return nil, errors.New("title 不能为空")
		}
		if res, ok, err := s.rpcCall(ctx, "createLocalTask", args); ok {
			if err != nil {
				return nil, err
			}
			// Extract the newly created task so MCP callers get a compact payload instead of the whole snapshot
			if m, okM := res.(map[string]any); okM {
				if tasksRaw, okT := m["tasks"].([]any); okT {
					wantTitle := strings.TrimSpace(p.Title)
					for _, item := range tasksRaw {
						if tm, okItem := item.(map[string]any); okItem && strings.TrimSpace(fmt.Sprint(tm["title"])) == wantTitle {
							return map[string]any{"ok": true, "task": tm}, nil
						}
					}
				}
			}
			return map[string]any{"ok": true, "title": strings.TrimSpace(p.Title)}, nil
		}
		if s.store == nil {
			return nil, errors.New("store unavailable")
		}
		now := time.Now().UTC()
		t := domain.Task{
			ID:          "loc_" + uuid.NewString()[:8],
			Source:      domain.SourceLocal,
			SourceLabel: "本地任务",
			Title:       strings.TrimSpace(p.Title),
			Description: strings.TrimSpace(p.Description),
			Priority:    p.Priority,
			DueAt:       strings.TrimSpace(p.Due),
			Tags:        p.Tags,
			RepoPath:    strings.TrimSpace(p.RepoPath),
			IsCodeTask:  p.IsCodeTask,
			Status:      domain.StatusInbox,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if err := s.store.SaveTask(ctx, t); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "task": t}, nil

	case "update_task":
		var patch struct {
			TaskID      string    `json:"taskId"`
			Title       *string   `json:"title"`
			Description *string   `json:"description"`
			ExtraNotes  *string   `json:"extraNotes"`
			StartAt     *string   `json:"startAt"`
			Due         *string   `json:"due"`
			Priority    *int      `json:"priority"`
			Tags        *[]string `json:"tags"`
			StatusID    *string   `json:"statusId"`
			StatusName  *string   `json:"statusName"`
		}
		if err := json.Unmarshal(args, &patch); err != nil || strings.TrimSpace(patch.TaskID) == "" {
			return nil, errors.New("taskId 不能为空")
		}
		mergedReq := domain.TaskEditRequest{TaskID: strings.TrimSpace(patch.TaskID)}
		if s.store != nil {
			if cur, gErr := s.store.GetTask(ctx, mergedReq.TaskID); gErr == nil && cur != nil {
				mergedReq.Title = cur.Title
				mergedReq.Description = cur.Description
				mergedReq.ExtraNotes = cur.ExtraNotes
				mergedReq.StartAt = cur.StartAt
				mergedReq.Due = cur.DueAt
				mergedReq.Priority = cur.Priority
				mergedReq.Tags = cur.Tags
				mergedReq.StatusID = cur.SourceStatusID
				mergedReq.StatusName = cur.SourceStatus
			}
		}
		if patch.Title != nil {
			mergedReq.Title = strings.TrimSpace(*patch.Title)
		}
		if patch.Description != nil {
			mergedReq.Description = *patch.Description
		}
		if patch.ExtraNotes != nil {
			mergedReq.ExtraNotes = *patch.ExtraNotes
		}
		if patch.StartAt != nil {
			mergedReq.StartAt = *patch.StartAt
		}
		if patch.Due != nil {
			mergedReq.Due = *patch.Due
		}
		if patch.Priority != nil {
			mergedReq.Priority = *patch.Priority
		}
		if patch.Tags != nil {
			mergedReq.Tags = *patch.Tags
		}
		if patch.StatusID != nil {
			mergedReq.StatusID = strings.TrimSpace(*patch.StatusID)
			if patch.StatusName == nil {
				mergedReq.StatusName = ""
			}
		}
		if patch.StatusName != nil {
			mergedReq.StatusName = strings.TrimSpace(*patch.StatusName)
			if patch.StatusID == nil {
				mergedReq.StatusID = ""
			}
		}
		mergedBytes, err := json.Marshal(mergedReq)
		if err != nil {
			return nil, err
		}
		return s.proxyAction(ctx, "editTask", mergedBytes)
	case "add_comment":
		return s.proxyAction(ctx, "addTaskComment", args)
	case "pin_task":
		return s.proxyAction(ctx, "togglePinTask", args)
	case "archive_task":
		return s.proxyAction(ctx, "archiveTask", args)
	case "restore_task":
		return s.proxyAction(ctx, "unarchiveTask", args)
	case "close_task":
		return s.proxyAction(ctx, "closeTask", args)
	case "dispatch_tasks":
		return s.proxyAction(ctx, "dispatch", args)
	case "send_steer":
		return s.proxyAction(ctx, "sendSteer", args)
	case "send_terminal_input":
		return s.proxyAction(ctx, "sendTerminalInput", args)
	case "reply_checkpoint":
		return s.proxyAction(ctx, "replyCheckpoint", args)
	case "reset_task_to_inbox":
		return s.proxyAction(ctx, "resetTaskToInbox", args)
	case "sync_desktop_session":
		return s.proxyAction(ctx, "syncDesktopSession", args)
	case "append_subtasks":
		return s.proxyAction(ctx, "appendSubtasks", args)
	case "abort_task":
		return s.proxyAction(ctx, "abortTask", args)
	case "review_accept":
		return s.proxyAction(ctx, "reviewAccept", args)
	case "review_rework":
		return s.proxyAction(ctx, "reviewRework", args)
	case "sync_sources":
		return s.proxyAction(ctx, "syncSources", json.RawMessage(`{}`))
	case "recommend_task_batches":
		return s.proxyAction(ctx, "recommendTaskBatches", args)
	case "generate_close_comment":
		return s.proxyAction(ctx, "generateCloseComment", args)
	case "list_automations":
		if res, ok, err := s.rpcCall(ctx, "listAutomations", json.RawMessage(`{}`)); ok {
			return res, err
		}
		if s.store != nil {
			return s.store.ListAutomations(ctx)
		}
		return nil, errors.New("store unavailable")
	case "save_automation":
		var p struct {
			Rule json.RawMessage `json:"rule"`
		}
		if err := json.Unmarshal(args, &p); err != nil || len(bytes.TrimSpace(p.Rule)) == 0 {
			return nil, errors.New("rule 不能为空")
		}
		return s.proxyAction(ctx, "saveAutomation", p.Rule)
	case "run_automation":
		return s.proxyAction(ctx, "runAutomationNow", args)
	case "list_automation_runs":
		if res, ok, err := s.rpcCall(ctx, "listAutomationRuns", args); ok {
			return res, err
		}
		if s.store != nil {
			var p struct {
				AutomationID string `json:"automationId"`
				Limit        int    `json:"limit"`
			}
			_ = json.Unmarshal(args, &p)
			return s.store.ListAutomationRuns(ctx, p.AutomationID, p.Limit)
		}
		return nil, errors.New("store unavailable")
	case "call_action":
		var p struct {
			Action  string          `json:"action"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(args, &p); err != nil || strings.TrimSpace(p.Action) == "" {
			return nil, errors.New("action 不能为空")
		}
		return s.proxyAction(ctx, strings.TrimSpace(p.Action), p.Payload)
	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}

func (s *Server) listTasksFallback(ctx context.Context, status, source, search string, limit int) ([]domain.Task, error) {
	if s.store == nil {
		return nil, errors.New("store unavailable")
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	all, err := s.store.ListTasks(ctx)
	if err != nil {
		return nil, err
	}
	stFilter := strings.ToLower(strings.TrimSpace(status))
	srcFilter := strings.ToLower(strings.TrimSpace(source))
	q := strings.ToLower(strings.TrimSpace(search))
	out := make([]domain.Task, 0, min(len(all), limit))
	for _, t := range all {
		if stFilter == "" {
			if t.Status == domain.StatusArchived {
				continue
			}
		} else if strings.ToLower(string(t.Status)) != stFilter {
			continue
		}
		if srcFilter != "" && strings.ToLower(string(t.Source)) != srcFilter {
			continue
		}
		if q != "" {
			hay := strings.ToLower(t.Title + " " + t.Description + " " + t.SourceRequester + " " + strings.Join(t.Tags, " "))
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, t)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func formatJSONText(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}
