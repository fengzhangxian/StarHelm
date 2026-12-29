package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"starhelm/internal/buildinfo"
	"starhelm/internal/domain"
	"starhelm/internal/scheduler"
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
			Name:        "global_search",
			Description: "全局检索星舵内的任务、评论、自动化规则与质量经验。",
			InputSchema: objSchema(map[string]any{
				"query": map[string]any{"type": "string", "description": "搜索关键词"},
				"limit": map[string]any{"type": "integer", "description": "返回最大条数，默认 30"},
			}, []string{"query"}),
		},
		{
			Name:        "get_dashboard_stats",
			Description: "获取星舵效能看板统计：日吞吐曲线、来源分布、工位耗时与近期活跃/完成任务摘要。",
			InputSchema: objSchema(map[string]any{
				"days": map[string]any{"type": "integer", "description": "统计天数窗口，如 7 / 14 / 30，默认 14"},
			}, nil),
		},
		{
			Name:        "get_quality_radar",
			Description: "获取交付质量雷达指标：返工率、复审问题热点、高发仓库与改进趋势。",
			InputSchema: objSchema(map[string]any{
				"days": map[string]any{"type": "integer", "description": "统计天数窗口，默认 30"},
			}, nil),
		},
		{
			Name:        "list_tasks",
			Description: "列出星舵管理的任务清单，支持按状态（inbox/queued/running/needs_me/paused/review/shelved/done/failed/cancelled/archived）、来源（yunxiao/dida365/dingtalk_dida/local）和关键词过滤。",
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
			Description: "在星舵收件箱中创建一条新任务（支持纯本地任务或指定同步到滴答清单/云效）。",
			InputSchema: objSchema(map[string]any{
				"title":        map[string]any{"type": "string", "description": "任务标题"},
				"description":  map[string]any{"type": "string", "description": "任务详细描述"},
				"priority":     map[string]any{"type": "integer", "description": "优先级 0-5"},
				"due":          map[string]any{"type": "string", "description": "截止时间，如 2026-12-05 或 今日 18:00"},
				"tags":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"repoPath":     map[string]any{"type": "string", "description": "关联工作区/仓库路径"},
				"isCodeTask":   map[string]any{"type": "boolean", "description": "是否为代码开发任务"},
				"targetSource": map[string]any{"type": "string", "description": "可选创建目标：local（默认）| dida365 | yunxiao"},
				"projectId":    map[string]any{"type": "string", "description": "可选目标清单/项目 ID"},
			}, []string{"title"}),
		},
		{
			Name:        "update_task",
			Description: "更新任务的标题、描述、补充说明、优先级、开始/截止时间、标签或状态（可同步至云效/滴答）。",
			InputSchema: objSchema(map[string]any{
				"taskId":      map[string]any{"type": "string"},
				"title":       map[string]any{"type": "string"},
				"description": map[string]any{"type": "string"},
				"extraNotes":  map[string]any{"type": "string"},
				"startAt":     map[string]any{"type": "string"},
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
			Name:        "edit_comment",
			Description: "原位修改指定任务的一条已有评论并按配置同步远端。",
			InputSchema: objSchema(map[string]any{
				"taskId":    map[string]any{"type": "string"},
				"commentId": map[string]any{"type": "string"},
				"content":   map[string]any{"type": "string"},
			}, []string{"taskId", "commentId", "content"}),
		},
		{
			Name:        "delete_comment",
			Description: "删除指定任务的一条评论并按配置同步远端。",
			InputSchema: objSchema(map[string]any{
				"taskId":    map[string]any{"type": "string"},
				"commentId": map[string]any{"type": "string"},
			}, []string{"taskId", "commentId"}),
		},
		{
			Name:        "attach_files",
			Description: "向任务附加本地文件路径或纯文本说明附件，可选立即发送给运行中的智能体。",
			InputSchema: objSchema(map[string]any{
				"taskId":     map[string]any{"type": "string", "description": "任务 ID"},
				"paths":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "本地文件路径列表（与 name/content 二选一）"},
				"deliverNow": map[string]any{"type": "boolean", "description": "附加文件后是否立即推送给运行中智能体，默认 true"},
				"name":       map[string]any{"type": "string", "description": "纯文本附件文件名（如 spec.md）"},
				"content":    map[string]any{"type": "string", "description": "纯文本附件正文"},
			}, []string{"taskId"}),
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
			Name:        "shelve_task",
			Description: "搁置单个或多个任务（关闭后台会话但完整保留上下文与终端输出，可随时恢复）。",
			InputSchema: objSchema(map[string]any{
				"taskId":  map[string]any{"type": "string", "description": "单个任务 ID"},
				"taskIds": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "批量搁置任务 ID 列表"},
			}, nil),
		},
		{
			Name:        "unshelve_task",
			Description: "将已搁置任务恢复回收件箱或待验收状态。",
			InputSchema: objSchema(map[string]any{
				"taskId":       map[string]any{"type": "string"},
				"targetStatus": map[string]any{"type": "string", "description": "可选目标状态：inbox | review（留空按原状态恢复）"},
			}, []string{"taskId"}),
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
			Description: "完成或流转任务状态（支持单个任务和批处理子项逐个指定目标状态，并同步回写云效/滴答；可选同时记入发版中心）。",
			InputSchema: objSchema(map[string]any{
				"taskId":                map[string]any{"type": "string"},
				"note":                  map[string]any{"type": "string", "description": "完结备注/评论"},
				"syncRemote":            map[string]any{"type": "boolean", "description": "是否同步远端平台"},
				"statusId":              map[string]any{"type": "string", "description": "目标状态 ID"},
				"statusName":            map[string]any{"type": "string", "description": "目标状态名称"},
				"subtaskIds":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"subtaskStatuses":       map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				"releaseStage":          map[string]any{"type": "string", "description": "可选：pending_prod | released_prod"},
				"releaseBatch":          map[string]any{"type": "string", "description": "可选发版批次/版本号"},
				"releaseNotes":          map[string]any{"type": "string", "description": "可选发布备注"},
				"directProd":            map[string]any{"type": "boolean", "description": "是否为直发生产"},
				"markSourceReleasedIds": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "当完结发版任务时，同步标记已发布的源待发任务 ID 列表"},
			}, []string{"taskId"}),
		},
		{
			Name:        "batch_close_tasks",
			Description: "批量完结或归档多条待验收/活跃任务，支持逐条自定义完结备注、远端回写与目标状态。",
			InputSchema: objSchema(map[string]any{
				"items": map[string]any{
					"type":        "array",
					"description": "批量完结条目数组",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"taskId":         map[string]any{"type": "string"},
							"note":           map[string]any{"type": "string"},
							"writeback":      map[string]any{"type": "boolean"},
							"targetStatusId": map[string]any{"type": "string"},
							"targetStatus":   map[string]any{"type": "string"},
							"action":         map[string]any{"type": "string", "description": "close（默认）| archive"},
						},
						"required": []string{"taskId"},
					},
				},
			}, []string{"items"}),
		},
		{
			Name:        "set_task_dependency",
			Description: "为任务设置或清除前置依赖任务（留空 dependsOnId 即清除依赖；支持前置完成后自动派发）。",
			InputSchema: objSchema(map[string]any{
				"taskId":       map[string]any{"type": "string", "description": "下游任务 ID"},
				"dependsOnId":  map[string]any{"type": "string", "description": "前置依赖任务 ID，留空则清除依赖"},
				"autoDispatch": map[string]any{"type": "boolean", "description": "前置任务验收通过后是否自动派发下游任务"},
			}, []string{"taskId"}),
		},
		{
			Name:        "dispatch_tasks",
			Description: "将一条或多条待办任务派发到星舵智能体工位执行（需要星舵桌面端运行中）。",
			InputSchema: objSchema(map[string]any{
				"taskIds":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"stationId":  map[string]any{"type": "string", "description": "工位 ID：cloud_ai | orca | claude | codex | agy | t3code | cursor | custom:<id>"},
				"strategy":   map[string]any{"type": "string", "description": "merge（合并为一个会话）| split（拆分独立会话）"},
				"repoPath":        map[string]any{"type": "string"},
				"repoCanonicalId": map[string]any{"type": "string", "description": "可选：跨端执行时的仓库规范标识（用于目标主机自动映射本地代码仓库）"},
				"targetHostId":    map[string]any{"type": "string", "description": "可选：指定执行主机 ID 或主机名（跨端执行）；留空默认本机"},
				"isCodeTask":      map[string]any{"type": "boolean"},
				"mode":       map[string]any{"type": "string", "description": "readonly | editable | autonomous_local"},
				"model":      map[string]any{"type": "string"},
				"effort":     map[string]any{"type": "string"},
				"subAgent":   map[string]any{"type": "string"},
				"extraNotes": map[string]any{"type": "string"},
			}, []string{"taskIds", "stationId"}),
		},
		{
			Name:        "update_task_run_config",
			Description: "动态调整任务的运行模型、推理强度、审批权限模式或沙箱策略。",
			InputSchema: objSchema(map[string]any{
				"taskId":  map[string]any{"type": "string"},
				"model":   map[string]any{"type": "string"},
				"effort":  map[string]any{"type": "string", "description": "low | medium | high"},
				"mode":    map[string]any{"type": "string", "description": "readonly | editable | autonomous_local"},
				"sandbox": map[string]any{"type": "string"},
			}, []string{"taskId"}),
		},
		{
			Name:        "send_steer",
			Description: "向运行中、暂停、已搁置或待验收任务的智能体会话发送追问/纠偏指令。",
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
			Name:        "advise_checkpoint",
			Description: "利用 AI 分析当前检查点上下文并给出推荐决策建议。",
			InputSchema: objSchema(map[string]any{
				"taskId": map[string]any{"type": "string"},
				"useAi":  map[string]any{"type": "boolean", "description": "是否调用 AI 分析，默认 true"},
			}, []string{"taskId"}),
		},
		{
			Name:        "reset_task_to_inbox",
			Description: "将已暂停、失败、取消或待验收的任务退回「待派发」收件箱。",
			InputSchema: objSchema(map[string]any{"taskId": map[string]any{"type": "string"}}, []string{"taskId"}),
		},
		{
			Name:        "withdraw_queued",
			Description: "将排队等待执行中的任务撤回「待派发」收件箱。",
			InputSchema: objSchema(map[string]any{"taskId": map[string]any{"type": "string"}}, []string{"taskId"}),
		},
		{
			Name:        "sync_desktop_session",
			Description: "立即向 Orca / T3 Code / 外部 CLI 会话同步指定任务的最新状态与终端画面。",
			InputSchema: objSchema(map[string]any{"taskId": map[string]any{"type": "string"}}, []string{"taskId"}),
		},
		{
			Name:        "adopt_session",
			Description: "将当前非星舵创建的外部智能体会话（Orca 手动开的终端、独立 CLI 如 Antigravity/Claude Code/Codex/Cursor 或其他桌面/IDE 客户端）一键纳管到星舵：快速创建任务（或关联到已有任务/单号）并将当前会话挂载为执行会话，不重启不打断当前对话，自动同步会话输出与当前工作区代码改动，支持星舵桌面端/手机端查看、验收工作台与独立复审。",
			InputSchema: objSchema(map[string]any{
				"taskId":                 map[string]any{"type": "string", "description": "可选：关联到星舵中已有任务的 ID 或外部单号（如 tsk_xxx / WTFP-1987）；留空则自动新建本地任务"},
				"title":                  map[string]any{"type": "string", "description": "新建任务标题（关联已有任务时可省略）"},
				"description":            map[string]any{"type": "string", "description": "可选：任务需求描述或当前排查/开发背景"},
				"priority":               map[string]any{"type": "string", "description": "可选：优先级 P0/P1/P2/P3，默认 P2"},
				"repoPath":               map[string]any{"type": "string", "description": "可选：当前会话所在代码仓库或工作目录；留空时自动从调用方工作目录识别"},
				"engine":                 map[string]any{"type": "string", "description": "可选：当前智能体类型提示，如 orca / agy / claude / codex / cursor / t3code / external；留空自动检测"},
				"sessionId":              map[string]any{"type": "string", "description": "可选：当前外部会话的 conversationId / sessionId / Orca 终端句柄；留空自动从环境与本地记录探测"},
				"transcriptPath":         map[string]any{"type": "string", "description": "可选：本地对话记录 JSONL 路径，提供后立即挂载实时输出追踪"},
				"orcaPaneKey":            map[string]any{"type": "string", "description": "可选：Orca 面板键，留空时 MCP 自动从 ORCA_PANE_KEY 环境变量读取"},
				"summary":                map[string]any{"type": "string", "description": "可选：当前已聊进展或阶段结论摘要，立即展示在任务卡片与成果速览中"},
				"status":                 map[string]any{"type": "string", "description": "可选：初始状态 running（默认，执行中）或 review（已完成待验收）"},
				"includeExistingChanges": map[string]any{"type": "boolean", "description": "可选：是否将当前工作区已有未提交改动直接纳入任务改动清单，默认 true"},
			}, nil),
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
			Name:        "remove_subtask",
			Description: "从批处理任务中移除指定子项（可选通知智能体回退对应改动）。",
			InputSchema: objSchema(map[string]any{
				"taskId":        map[string]any{"type": "string"},
				"subtaskId":     map[string]any{"type": "string"},
				"note":          map[string]any{"type": "string"},
				"revertChanges": map[string]any{"type": "boolean"},
			}, []string{"taskId", "subtaskId"}),
		},
		{
			Name:        "abort_task",
			Description: "中止正在运行的任务。",
			InputSchema: objSchema(map[string]any{"taskId": map[string]any{"type": "string"}}, []string{"taskId"}),
		},
		{
			Name:        "review_accept",
			Description: "验收通过待验收任务并可选回写云效/滴答状态与备注，同时可一步记入待发生产清单或标记已直发生产。",
			InputSchema: objSchema(map[string]any{
				"taskId":                map[string]any{"type": "string"},
				"writeback":             map[string]any{"type": "boolean"},
				"note":                  map[string]any{"type": "string"},
				"statusId":              map[string]any{"type": "string"},
				"statusName":            map[string]any{"type": "string"},
				"subtaskIds":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"subtaskStatuses":       map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				"releaseStage":          map[string]any{"type": "string", "description": "可选：pending_prod（测试通过记入待发生产）| released_prod（直发生产并归档发布记录）"},
				"releaseBatch":          map[string]any{"type": "string", "description": "可选发版批次/版本号，如 v1.2.0 或 2026-12-05"},
				"releaseNotes":          map[string]any{"type": "string", "description": "可选发布备注"},
				"directProd":            map[string]any{"type": "boolean", "description": "是否一次完成测试与生产发布"},
				"markSourceReleasedIds": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "当验收的是发版任务时，勾选实际已上线的源待发任务 ID 列表以批量标记已发生产"},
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
			Name:        "refresh_task_git_changes",
			Description: "纯本地扫描任务关联的 Git 仓库当前分支与改动文件清单（不依赖云效）。",
			InputSchema: objSchema(map[string]any{
				"taskId":       map[string]any{"type": "string"},
				"forceRefresh": map[string]any{"type": "boolean", "description": "是否强制重扫，默认 true"},
			}, []string{"taskId"}),
		},
		{
			Name:        "get_task_file_diff",
			Description: "获取任务指定改动文件的统一格式行级 Git Diff。",
			InputSchema: objSchema(map[string]any{
				"taskId":   map[string]any{"type": "string"},
				"filePath": map[string]any{"type": "string", "description": "文件相对路径（如 app.go 或 subrepo/app.go）"},
			}, []string{"taskId", "filePath"}),
		},
		{
			Name:        "send_line_review_feedback",
			Description: "对指定改动文件的某一行提交行级评审批注并打回智能体修复。",
			InputSchema: objSchema(map[string]any{
				"taskId":   map[string]any{"type": "string"},
				"filePath": map[string]any{"type": "string"},
				"line":     map[string]any{"type": "integer", "description": "目标行号"},
				"comment":  map[string]any{"type": "string", "description": "评审修改意见"},
			}, []string{"taskId", "filePath", "line", "comment"}),
		},
		{
			Name:        "run_cross_review",
			Description: "触发独立双视角复审，扫描任务本次代码改动的潜在缺陷、安全与回归风险。",
			InputSchema: objSchema(map[string]any{
				"taskId": map[string]any{"type": "string"},
				"useAi":  map[string]any{"type": "boolean", "description": "是否启用 AI 深度复审，默认 true"},
			}, []string{"taskId"}),
		},
		{
			Name:        "generate_review_checklist",
			Description: "对照任务需求与实际代码改动自动生成验收核对清单。",
			InputSchema: objSchema(map[string]any{
				"taskId": map[string]any{"type": "string"},
				"useAi":  map[string]any{"type": "boolean", "description": "是否启用 AI 分析，默认 true"},
			}, []string{"taskId"}),
		},
		{
			Name:        "preview_agent_rollback",
			Description: "预览安全回滚智能体改动将还原/删除/保护的文件清单（只读，不修改磁盘）。",
			InputSchema: objSchema(map[string]any{"taskId": map[string]any{"type": "string"}}, []string{"taskId"}),
		},
		{
			Name:        "rollback_agent_changes",
			Description: "执行外科手术式安全回滚：仅还原智能体修改与新增文件，严格保护用户原有未提交修改。",
			InputSchema: objSchema(map[string]any{"taskId": map[string]any{"type": "string"}}, []string{"taskId"}),
		},
		{
			Name:        "get_task_devops_status",
			Description: "查询任务可选关联的云效 Codeup MR 与 Flow 流水线运行状态（未配置云效时安全跳过）。",
			InputSchema: objSchema(map[string]any{
				"taskId":       map[string]any{"type": "string"},
				"forceRefresh": map[string]any{"type": "boolean"},
			}, []string{"taskId"}),
		},
		{
			Name:        "scan_worktree_cleanup",
			Description: "扫描可安全清理的过期 Git worktree 候选目录。",
			InputSchema: objSchema(map[string]any{
				"olderThanDays": map[string]any{"type": "integer", "description": "仅列出超过指定天数未更新的候选，默认 7"},
			}, nil),
		},
		{
			Name:        "clean_worktree_candidates",
			Description: "清理指定任务 ID 对应的过期 Git worktree 目录。",
			InputSchema: objSchema(map[string]any{
				"taskIds": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			}, []string{"taskIds"}),
		},
		{
			Name:        "sync_sources",
			Description: "立即触发已配置的云效、滴答清单与钉钉来源同步。",
			InputSchema: objSchema(nil, nil),
		},
		{
			Name:        "dismiss_source_updates",
			Description: "批量忽略多条任务的来源动态变更提醒（可在已忽略列表随时恢复）。",
			InputSchema: objSchema(map[string]any{
				"taskIds": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			}, []string{"taskIds"}),
		},
		{
			Name:        "recommend_task_batches",
			Description: "利用 AI 分析待派发的未拆/不拆/子单任务（自动排除已拆父需求），推荐合理的合并打包分组方案与单独处理项；支持传 taskIds 指定分析范围。",
			InputSchema: objSchema(map[string]any{
				"refresh": map[string]any{"type": "boolean", "description": "是否强制重新分析"},
				"taskIds": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "可选：仅分析指定的任务 ID 列表"},
			}, nil),
		},
		{
			Name:        "analyze_task_preflight",
			Description: "派发前 AI 预检：评估任务复杂度、推荐工位/仓库、匹配历史经验与潜在冲突。",
			InputSchema: objSchema(map[string]any{
				"taskId":   map[string]any{"type": "string"},
				"repoPath": map[string]any{"type": "string", "description": "可选目标仓库路径"},
			}, []string{"taskId"}),
		},
		{
			Name:        "find_similar_tasks",
			Description: "检索与指定任务高度相似的历史任务及其解决经验。",
			InputSchema: objSchema(map[string]any{
				"taskId": map[string]any{"type": "string"},
				"limit":  map[string]any{"type": "integer", "description": "最多返回条数，默认 5"},
			}, []string{"taskId"}),
		},
		{
			Name:        "detect_workspace_conflicts",
			Description: "检测指定任务派发到目标仓库/分支时是否与正在运行的任务存在并发写入冲突。",
			InputSchema: objSchema(map[string]any{
				"taskId":     map[string]any{"type": "string"},
				"repoPath":   map[string]any{"type": "string"},
				"branchName": map[string]any{"type": "string"},
			}, []string{"taskId"}),
		},
		{
			Name:        "split_task_proposal",
			Description: "利用 AI 将产品需求或复杂任务拆分为跨职能（APP/算法/后端/前端）协作子单或本地执行步骤，并自动拉取云效成员与合法子工作项类型。",
			InputSchema: objSchema(map[string]any{
				"taskId": map[string]any{"type": "string"},
				"useAi":  map[string]any{"type": "boolean", "description": "默认 true"},
				"mode":   map[string]any{"type": "string", "description": "可选：requirement（产品需求多端协作拆解）或 steps（本地步骤拆解）；留空自动判断"},
			}, []string{"taskId"}),
		},
		{
			Name:        "apply_task_split",
			Description: "应用需求/任务拆解方案：批量创建关联原需求的云效子单（父子挂载 + DEPEND_ON 依赖）及/或本地待派发子任务，并在原需求下记录协作追踪。",
			InputSchema: objSchema(map[string]any{
				"taskId": map[string]any{"type": "string", "description": "父需求/父任务 ID"},
				"items": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"title":            map[string]any{"type": "string"},
							"description":      map[string]any{"type": "string"},
							"acceptance":       map[string]any{"type": "string"},
							"rationale":        map[string]any{"type": "string"},
							"role":             map[string]any{"type": "string", "description": "app | algorithm | backend_self | backend_other | frontend | qa"},
							"ownerScope":       map[string]any{"type": "string", "description": "self | other"},
							"assigneeId":       map[string]any{"type": "string"},
							"assigneeName":     map[string]any{"type": "string"},
							"createYunxiao":    map[string]any{"type": "boolean"},
							"createLocalTask":  map[string]any{"type": "boolean"},
							"workitemCategory": map[string]any{"type": "string", "description": "Task（推荐）或 Req"},
							"workitemTypeId":   map[string]any{"type": "string"},
							"dependsOnIndex":   map[string]any{"type": "integer", "description": "-1 表示独立；>=0 表示依赖 items 中对应下标子任务（支持前向/后向依赖）"},
						},
						"required": []string{"title"},
					},
				},
			}, []string{"taskId", "items"}),
		},
		{
			Name:        "refresh_split_children",
			Description: "刷新某需求下所有已拆分云效子单的实时状态与负责人，并同步发现云效新增的 SUB 子单。",
			InputSchema: objSchema(map[string]any{
				"taskId": map[string]any{"type": "string", "description": "父需求任务 ID"},
			}, []string{"taskId"}),
		},
		{
			Name:        "sync_split_children_from_yunxiao",
			Description: "从云效同步父需求下已有的 SUB 子单（或按指定云效单号/ID 列表绑定已有子单）到父任务的 splitChildren 拆单追踪中；严格只读云效、绝不重复建单，按 YunxiaoID 幂等去重并自动触发父任务追踪/待验收状态评估。",
			InputSchema: objSchema(map[string]any{
				"taskId": map[string]any{"type": "string", "description": "父需求任务 ID"},
				"workItemIds": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"description": "可选；指定要绑定的云效子单 ID 或单号列表（如 [\"WTFP-2153\", \"WTFP-2154\"]）。留空时自动按父需求在云效的 SUB 子项关系拉取。",
				},
				"enterTracking": map[string]any{
					"type":        "boolean",
					"description": "可选；为 true 时在关联云效子单后主动将父任务移入「拆分追踪」（适合从搁置/已完结等状态重新纳入追踪）。",
				},
			}, []string{"taskId"}),
		},
		{
			Name:        "retry_split_child_yunxiao",
			Description: "对单条云效建单失败的拆分子单发起重试（不重复创建已成功的兄弟子单）。",
			InputSchema: objSchema(map[string]any{
				"taskId":  map[string]any{"type": "string", "description": "父需求任务 ID"},
				"childId": map[string]any{"type": "string", "description": "拆分子单记录 ID"},
			}, []string{"taskId", "childId"}),
		},
		{
			Name:        "remove_split_child",
			Description: "从父需求的拆分子单追踪记录中移除一条已废弃或失败的子单记录。",
			InputSchema: objSchema(map[string]any{
				"taskId":  map[string]any{"type": "string", "description": "父需求任务 ID"},
				"childId": map[string]any{"type": "string", "description": "拆分子单记录 ID"},
			}, []string{"taskId", "childId"}),
		},
		{
			Name:        "parse_quick_capture",
			Description: "将一段自然语言速记文本智能解析为结构化任务标题、描述、优先级、截止时间与标签。",
			InputSchema: objSchema(map[string]any{
				"rawText":  map[string]any{"type": "string"},
				"hasImage": map[string]any{"type": "boolean"},
			}, []string{"rawText"}),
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
			Name:        "list_quality_lessons",
			Description: "列出星舵质量经验库中的所有防复发规则。",
			InputSchema: objSchema(nil, nil),
		},
		{
			Name:        "save_quality_lesson",
			Description: "新增或更新一条质量经验库防复发规则（会在后续派发预检与提示词中自动生效）。",
			InputSchema: objSchema(map[string]any{
				"id":      map[string]any{"type": "string", "description": "可选，留空新建，填写则更新"},
				"title":   map[string]any{"type": "string", "description": "规则标题"},
				"rule":    map[string]any{"type": "string", "description": "具体避坑要求与检查规范"},
				"project": map[string]any{"type": "string", "description": "可选适用项目名"},
				"repo":    map[string]any{"type": "string", "description": "可选适用仓库名"},
			}, []string{"title", "rule"}),
		},
		{
			Name:        "delete_quality_lesson",
			Description: "删除一条质量经验库规则。",
			InputSchema: objSchema(map[string]any{
				"id": map[string]any{"type": "string"},
			}, []string{"id"}),
		},
		{
			Name:        "analyze_rework_lessons",
			Description: "让 AI 自动复盘近期打回返工历史，提炼出新的质量经验规则候选。",
			InputSchema: objSchema(map[string]any{
				"useAi": map[string]any{"type": "boolean", "description": "默认 true"},
			}, nil),
		},
		{
			Name:        "polish_dingtalk_reply",
			Description: "使用 AI 按指定风格润色对外回复或钉钉消息草稿。",
			InputSchema: objSchema(map[string]any{
				"taskId":       map[string]any{"type": "string"},
				"draft":        map[string]any{"type": "string", "description": "原始回复草稿"},
				"style":        map[string]any{"type": "string", "description": "professional | tech_report | sync_progress | schedule | one_liner | custom"},
				"customPrompt": map[string]any{"type": "string"},
				"target":       map[string]any{"type": "string", "description": "可选回复对象称呼"},
			}, []string{"taskId", "draft"}),
		},
		{
			Name:        "send_dingtalk_reply",
			Description: "发送钉钉群聊或单聊回复（已接入 dws 时直接发出，否则自动复制并唤起钉钉）。",
			InputSchema: objSchema(map[string]any{
				"taskId":     map[string]any{"type": "string"},
				"targetMode": map[string]any{"type": "string", "description": "group（群聊）| dm（单聊）"},
				"target":     map[string]any{"type": "string", "description": "群名或联系人名称"},
				"targetId":   map[string]any{"type": "string", "description": "可选 openConversationId 或 openDingTalkId"},
				"content":    map[string]any{"type": "string", "description": "回复正文"},
			}, []string{"taskId", "content"}),
		},
		{
			Name:        "list_automations",
			Description: "列出星舵所有自动化规则及其调度状态与最近执行记录摘要。",
			InputSchema: objSchema(nil, nil),
		},
		{
			Name:        "list_automation_templates",
			Description: "列出星舵内置的全部自动化规则模板（可直接参考结构或修改后调用 save_automation 创建）。",
			InputSchema: objSchema(nil, nil),
		},
		{
			Name:        "save_automation",
			Description: "创建或更新一条星舵自动化规则（id 留空即新建；支持 cron/interval/daily/weekly/manual/event 触发器、智能体/模型/提示词与 Webhook/钉钉/通知/续建任务回调）。",
			InputSchema: objSchema(map[string]any{
				"rule": automationRuleSchema(),
			}, []string{"rule"}),
		},
		{
			Name:        "toggle_automation",
			Description: "启用或停用一条自动化规则。",
			InputSchema: objSchema(map[string]any{
				"id":      map[string]any{"type": "string", "description": "自动化规则 ID"},
				"enabled": map[string]any{"type": "boolean", "description": "true 启用 / false 停用"},
			}, []string{"id", "enabled"}),
		},
		{
			Name:        "delete_automation",
			Description: "删除一条自动化规则及其历史执行记录。",
			InputSchema: objSchema(map[string]any{
				"id": map[string]any{"type": "string", "description": "自动化规则 ID"},
			}, []string{"id"}),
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
				"limit":        map[string]any{"type": "integer", "description": "最大返回条数，默认 30"},
			}, nil),
		},
		{
			Name:        "test_automation_callback",
			Description: "测试一条自动化回调配置（Webhook / 钉钉 / 系统通知）是否可达并验证签名格式。",
			InputSchema: objSchema(map[string]any{
				"callback": automationCallbackSchema(),
			}, []string{"callback"}),
		},
		{
			Name:        "list_release_center",
			Description: "查询发版中心数据：待发生产清单、已发布历史（含直发生产）、跨任务重叠提示与可选实时 Git 落后/新增提交检查。",
			InputSchema: objSchema(map[string]any{
				"refreshGit": map[string]any{"type": "boolean", "description": "是否实时探测本地 Git 仓库最新提交与远端状态"},
			}, nil),
		},
		{
			Name:        "stage_task_release",
			Description: "设置或切换任务的生产发布阶段（加入待发生产 pending_prod、标记直发生产 released_prod、或从发版中心移除）。",
			InputSchema: objSchema(map[string]any{
				"taskId":     map[string]any{"type": "string"},
				"stage":      map[string]any{"type": "string", "description": "pending_prod | released_prod | 空字符串(移除)"},
				"batch":      map[string]any{"type": "string", "description": "可选批次/版本标签"},
				"notes":      map[string]any{"type": "string", "description": "可选发布备注"},
				"directProd": map[string]any{"type": "boolean", "description": "是否为直发生产"},
			}, []string{"taskId"}),
		},
		{
			Name:        "save_release_manifest",
			Description: "保存或手工登记一条待发生产发布清单（支持修改配置变更、SQL/脚本、依赖顺序、验证要点、多仓库分支/提交，或 taskId 留空手工登记非星舵改动项）。",
			InputSchema: objSchema(map[string]any{
				"taskId":       map[string]any{"type": "string", "description": "已有任务 ID；留空则手工新建一条待发项"},
				"title":        map[string]any{"type": "string", "description": "手工新建待发项时必填标题"},
				"stage":        map[string]any{"type": "string", "description": "pending_prod | released_prod"},
				"batch":        map[string]any{"type": "string"},
				"repos":        map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "仓库分支/提交/MR 清单"},
				"configs":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "配置中心/环境变量变更条目"},
				"migrations":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "SQL/脚本/缓存清理清单"},
				"dependencies": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "服务联动/发布顺序说明"},
				"verifyPoints": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "线上回归/验证要点"},
				"notes":        map[string]any{"type": "string"},
				"directProd":   map[string]any{"type": "boolean"},
				"releaseTag":   map[string]any{"type": "string", "description": "可选 Git Release Tag / 版本号"},
				"autoExtract":  map[string]any{"type": "boolean", "description": "true 表示重新从 Git 与摘要自动提取"},
			}, nil),
		},
		{
			Name:        "mark_tasks_released",
			Description: "将全部或勾选的待发生产任务标记为已发布到生产（或 revert=true 撤回回滚至待发生产，remove=true 移出发版中心）。",
			InputSchema: objSchema(map[string]any{
				"taskIds":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "目标任务 ID 列表；留空且 revert/remove 均为 false 时标记全部非阻塞待发项"},
				"batch":      map[string]any{"type": "string", "description": "发布批次/版本号"},
				"releaseTag": map[string]any{"type": "string", "description": "可选发布 Tag"},
				"notes":      map[string]any{"type": "string", "description": "发布说明或回滚原因"},
				"revert":     map[string]any{"type": "boolean", "description": "true 表示撤回/回滚回 pending_prod"},
				"remove":     map[string]any{"type": "boolean", "description": "true 表示清除任务的发版追踪记录"},
			}, nil),
		},
		{
			Name:        "analyze_release_plan",
			Description: "统一分析整体或自选待发生产清单：实时核对多仓库 Git 现状、检测跨任务代码/配置覆盖与自选遗漏耦合，并用 AI（或离线规则兜底）合成最终发版真相、技术发版单和群发通告。",
			InputSchema: objSchema(map[string]any{
				"taskIds": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "留空表示整体发布分析全部待发项；传入 ID 列表表示自选发布分析"},
				"useAI":   map[string]any{"type": "boolean", "description": "是否调用 AI 深度合成（默认 true，未配置 AI 时自动降级离线规则合成）"},
			}, nil),
		},
		{
			Name:        "create_release_deploy_task",
			Description: "根据待发生产清单（整体或自选）生成一条带完整发版核对上下文的发版/核对任务卡片，并关联源待发任务 ID。",
			InputSchema: objSchema(map[string]any{
				"taskIds":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "留空表示全部非阻塞待发项；传入 ID 表示自选发布"},
				"mode":     map[string]any{"type": "string", "description": "verify（只读核对清单）| deploy（协助执行发版流程）"},
				"batch":    map[string]any{"type": "string"},
				"repoPath": map[string]any{"type": "string", "description": "可选指定工作区/仓库路径"},
				"useAi":    map[string]any{"type": "boolean"},
			}, nil),
		},
		{
			Name:        "call_action",
			Description: "高级通用入口：按动作名与 JSON 参数直接调用星舵底层任意 RPC 操作（支持全部操作）。",
			InputSchema: objSchema(map[string]any{
				"action":  map[string]any{"type": "string", "description": "星舵 RPC 动作名，如 snapshot、listLocalSkills、appInfo 等"},
				"payload": map[string]any{"type": "object", "description": "传递给该动作的 JSON 参数对象"},
			}, []string{"action"}),
		},
	}
}

func automationCallbackSchema() map[string]any {
	return map[string]any{
		"type":        "object",
		"description": "自动化执行完成后的回调配置",
		"properties": map[string]any{
			"id":             map[string]any{"type": "string", "description": "可选回调 ID"},
			"kind":           map[string]any{"type": "string", "enum": []string{"webhook", "dingtalk", "notify", "create_task"}, "description": "回调类型：webhook | dingtalk | notify | create_task"},
			"enabled":        map[string]any{"type": "boolean", "description": "是否启用，默认 true"},
			"onStatus":       map[string]any{"type": "string", "enum": []string{"all", "completed", "failed"}, "description": "触发条件：all | completed | failed"},
			"url":            map[string]any{"type": "string", "description": "Webhook URL（kind=webhook 时必填）"},
			"headers":        map[string]any{"type": "object", "description": "可选 Webhook 自定义请求头"},
			"secret":         map[string]any{"type": "string", "description": "可选 Webhook HMAC 签名密钥"},
			"dingTalkTarget": map[string]any{"type": "string", "description": "钉钉群名/联系人或 openConversationId（kind=dingtalk 时填写）"},
			"dingTalkMode":   map[string]any{"type": "string", "enum": []string{"group", "dm"}, "description": "钉钉投递模式：group | dm"},
			"followUpTitle":  map[string]any{"type": "string", "description": "续建任务标题（kind=create_task 时填写）"},
			"followUpPrompt": map[string]any{"type": "string", "description": "续建任务说明（kind=create_task 时填写）"},
		},
		"required": []string{"kind"},
	}
}

func automationRuleSchema() map[string]any {
	return map[string]any{
		"type":        "object",
		"description": "AutomationRule 完整配置对象（id 留空即新建）",
		"properties": map[string]any{
			"id":          map[string]any{"type": "string", "description": "规则 ID，新建时留空，更新时传入已有 ID"},
			"name":        map[string]any{"type": "string", "description": "自动化规则名称（必填）"},
			"description": map[string]any{"type": "string", "description": "可选规则用途说明"},
			"enabled":     map[string]any{"type": "boolean", "description": "是否立即启用调度（默认 true）"},
			"trigger": map[string]any{
				"type":        "object",
				"description": "触发器配置",
				"properties": map[string]any{
					"kind":            map[string]any{"type": "string", "enum": []string{"cron", "interval", "daily", "weekly", "manual", "event"}, "description": "触发类型：cron | interval | daily | weekly | manual | event"},
					"cronExpr":        map[string]any{"type": "string", "description": "标准 5 段 Cron 表达式（kind=cron 时必填，如 0 9 * * 1-5）"},
					"intervalMinutes": map[string]any{"type": "integer", "description": "间隔分钟数（kind=interval 时必填，如 60）"},
					"timeOfDay":       map[string]any{"type": "string", "description": "本地执行时刻 HH:MM（kind=daily/weekly 时填写，如 09:30）"},
					"weekdays":        map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "每周执行星期（0=周日..6=周六，kind=weekly 时填写）"},
					"eventKind":       map[string]any{"type": "string", "enum": []string{"task_completed", "task_failed"}, "description": "事件类型（kind=event 时填写）：task_completed | task_failed"},
				},
				"required": []string{"kind"},
			},
			"prompt":         map[string]any{"type": "string", "description": "执行提示词正文（必填，支持说明执行目标与产出格式）"},
			"stationId":      map[string]any{"type": "string", "description": "执行工位 ID：cloud_ai | orca | claude | codex | agy | t3code | cursor | custom:<id>"},
			"subAgent":       map[string]any{"type": "string", "description": "可选子智能体名称"},
			"model":          map[string]any{"type": "string", "description": "可选运行模型名称"},
			"effort":         map[string]any{"type": "string", "description": "可选推理强度：low | medium | high"},
			"repoPath":        map[string]any{"type": "string", "description": "可选关联代码仓库或工作区目录路径"},
			"repoCanonicalId": map[string]any{"type": "string", "description": "可选：跨端执行时的仓库规范标识（用于目标主机自动映射本地代码仓库）"},
			"runOnHostId":     map[string]any{"type": "string", "description": "可选：指定运行主机 ID 或主机名（跨端执行）；留空表示任意在线主机"},
			"isCodeTask":      map[string]any{"type": "boolean", "description": "是否为代码类任务（决定是否启用 Git 基线与验收工作台）"},
			"permissionMode": map[string]any{"type": "string", "enum": []string{"readonly", "editable", "autonomous_local"}, "description": "权限模式：readonly | editable | autonomous_local"},
			"sandbox":        map[string]any{"type": "string", "description": "可选沙箱策略"},
			"autoAccept":     map[string]any{"type": "boolean", "description": "执行完毕后是否自动验收完结"},
			"callbacks": map[string]any{
				"type":        "array",
				"description": "可选执行后回调动作列表（Webhook / 钉钉 / 系统通知 / 续建任务）",
				"items":       automationCallbackSchema(),
			},
		},
		"required": []string{"name", "trigger", "prompt"},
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
	dataRoot  string
	store     *store.Store
	rpcCall   func(ctx context.Context, action string, raw json.RawMessage) (any, bool, error)
	wakeMu    sync.Mutex
	wakeAddr  string
	wakeToken string
	guiClient *http.Client
}

// NewServer constructs an MCP server bound to dataRoot (optionally with an injected store or live RPC handler for tests).
func NewServer(dataRoot string, st *store.Store, liveRPC func(ctx context.Context, action string, raw json.RawMessage) (any, error)) *Server {
	s := &Server{
		dataRoot: dataRoot,
		store:    st,
		guiClient: &http.Client{
			Timeout: 90 * time.Second,
			Transport: &http.Transport{
				Proxy:               nil,
				MaxIdleConns:        8,
				MaxIdleConnsPerHost: 4,
				IdleConnTimeout:     90 * time.Second,
			},
		},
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
					{"uri": "starhelm://quality-lessons", "name": "StarHelm Quality Lessons", "mimeType": "application/json"},
					{"uri": "starhelm://dashboard", "name": "StarHelm Dashboard Stats", "mimeType": "application/json"},
					{"uri": "starhelm://releases", "name": "StarHelm Release Center (Pending & Released Production Items)", "mimeType": "application/json"},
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

func validateWakeAddr(addr string) bool {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		return false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != portStr {
		return false
	}
	return true
}

func (s *Server) loadWakeCredentials(forceReload bool) (string, string, bool) {
	if s.dataRoot == "" {
		return "", "", false
	}
	s.wakeMu.Lock()
	defer s.wakeMu.Unlock()
	if !forceReload && s.wakeAddr != "" && s.wakeToken != "" {
		return s.wakeAddr, s.wakeToken, true
	}
	addrBytes, err := os.ReadFile(filepath.Join(s.dataRoot, "wake.addr"))
	if err != nil {
		s.wakeAddr = ""
		s.wakeToken = ""
		return "", "", false
	}
	tokBytes, err := os.ReadFile(filepath.Join(s.dataRoot, "wake.token"))
	if err != nil {
		s.wakeAddr = ""
		s.wakeToken = ""
		return "", "", false
	}
	addr := strings.TrimSpace(string(addrBytes))
	token := strings.TrimSpace(string(tokBytes))
	if !validateWakeAddr(addr) || token == "" {
		s.wakeAddr = ""
		s.wakeToken = ""
		return "", "", false
	}
	s.wakeAddr = addr
	s.wakeToken = token
	return addr, token, true
}

func (s *Server) invalidateWakeCredentials() {
	s.wakeMu.Lock()
	s.wakeAddr = ""
	s.wakeToken = ""
	s.wakeMu.Unlock()
}

func (s *Server) getGUIClient() *http.Client {
	s.wakeMu.Lock()
	cli := s.guiClient
	if cli == nil {
		cli = &http.Client{
			Timeout: 90 * time.Second,
			Transport: &http.Transport{
				Proxy:               nil,
				MaxIdleConns:        8,
				MaxIdleConnsPerHost: 4,
				IdleConnTimeout:     90 * time.Second,
			},
		}
		s.guiClient = cli
	}
	s.wakeMu.Unlock()
	return cli
}

func (s *Server) callRunningGUI(ctx context.Context, action string, raw json.RawMessage) (any, bool, error) {
	addr, token, ok := s.loadWakeCredentials(false)
	if !ok {
		return nil, false, nil
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage(`{}`)
	}
	bodyBytes, _ := json.Marshal(map[string]any{
		"action":  action,
		"payload": raw,
	})
	client := s.getGUIClient()
	var resp *http.Response
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/rpc", bytes.NewReader(bodyBytes))
		if err != nil {
			return nil, false, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		var doErr error
		resp, doErr = client.Do(req)
		if doErr != nil {
			s.invalidateWakeCredentials()
			if attempt == 0 {
				newAddr, newTok, ok2 := s.loadWakeCredentials(true)
				if ok2 && (newAddr != addr || newTok != token) {
					addr, token = newAddr, newTok
					continue
				}
			}
			return nil, false, nil
		}
		if resp.StatusCode == http.StatusUnauthorized {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			s.invalidateWakeCredentials()
			if attempt == 0 {
				newAddr, newTok, ok2 := s.loadWakeCredentials(true)
				if ok2 && (newAddr != addr || newTok != token) {
					addr, token = newAddr, newTok
					continue
				}
			}
			return nil, false, nil
		}
		break
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusServiceUnavailable {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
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

func compactMCPResult(action string, res any) any {
	if action == "snapshot" {
		return res
	}
	m, ok := res.(map[string]any)
	if !ok {
		return res
	}
	// Strip bloated embedded UI snapshots so MCP responses stay concise and token-friendly.
	if _, hasSnap := m["snapshot"]; hasSnap {
		out := make(map[string]any, len(m))
		for k, v := range m {
			if k == "snapshot" {
				continue
			}
			out[k] = v
		}
		if len(out) == 0 {
			out["ok"] = true
		}
		return out
	}
	// If the underlying UI RPC returned a raw full Snapshot object directly, summarize cleanly.
	if tasksRaw, hasTasks := m["tasks"].([]any); hasTasks {
		if _, hasSettings := m["settings"]; hasSettings {
			return map[string]any{"ok": true, "action": action, "taskCount": len(tasksRaw)}
		}
	}
	return res
}

func (s *Server) proxyAction(ctx context.Context, action string, raw json.RawMessage) (any, error) {
	if s.rpcCall != nil {
		res, connected, err := s.rpcCall(ctx, action, raw)
		if connected {
			if err != nil {
				return nil, err
			}
			return compactMCPResult(action, res), nil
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
	case "starhelm://quality-lessons":
		return s.callTool(ctx, "list_quality_lessons", json.RawMessage(`{}`))
	case "starhelm://dashboard":
		return s.callTool(ctx, "get_dashboard_stats", json.RawMessage(`{"days":14}`))
	case "starhelm://releases":
		return s.callTool(ctx, "list_release_center", json.RawMessage(`{"refreshGit":false}`))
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
		allTasks, err := s.store.ListTasksLight(ctx)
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
				"starred":      t.Starred,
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
		// Strip embedded invisible OSC tool-summary metadata (`\x1b]777;sh-tools:...\x07`) so MCP callers receive clean text.
		if strings.Contains(scr, "\x1b]777;sh-tools:") {
			for {
				sIdx := strings.Index(scr, "\x1b]777;sh-tools:")
				if sIdx < 0 {
					break
				}
				eIdx := strings.IndexByte(scr[sIdx:], '\x07')
				if eIdx < 0 {
					break
				}
				scr = scr[:sIdx] + scr[sIdx+eIdx+1:]
			}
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
					var best map[string]any
					bestInbox := false
					var bestCreated, bestUpdated time.Time
					for _, item := range tasksRaw {
						tm, okItem := item.(map[string]any)
						if !okItem || strings.TrimSpace(fmt.Sprint(tm["title"])) != wantTitle {
							continue
						}
						isInbox := strings.EqualFold(taskMapStatus(tm), string(domain.StatusInbox))
						candCreated := parseTaskMapTime(tm["createdAt"])
						candUpdated := parseTaskMapTime(tm["updatedAt"])
						if best == nil ||
							(isInbox && !bestInbox) ||
							(isInbox == bestInbox && taskMapNewerOrEqual(candCreated, candUpdated, bestCreated, bestUpdated)) {
							best = tm
							bestInbox = isInbox
							bestCreated = candCreated
							bestUpdated = candUpdated
						}
					}
					if best != nil {
						return map[string]any{"ok": true, "task": best}, nil
					}
				}
			}
			return map[string]any{"ok": true, "title": strings.TrimSpace(p.Title)}, nil
		}
		targetSource := strings.TrimSpace(p.TargetSource)
		if targetSource != "" && !strings.EqualFold(targetSource, "local") {
			return nil, fmt.Errorf("创建远端来源任务（%s）需要星舵桌面端（StarHelm.exe）处于运行状态", targetSource)
		}
		if s.store == nil {
			return nil, errors.New("store unavailable")
		}
		now := time.Now().UTC()
		id := "loc_" + uuid.NewString()[:8]
		desc := strings.TrimSpace(p.Description)
		t := domain.Task{
			ID:              id,
			Source:          domain.SourceLocal,
			ExternalID:      id,
			SourceLabel:     "本地任务",
			Title:           strings.TrimSpace(p.Title),
			Description:     desc,
			Priority:        p.Priority,
			DueAt:           strings.TrimSpace(p.Due),
			Tags:            p.Tags,
			RepoPath:        strings.TrimSpace(p.RepoPath),
			IsCodeTask:      p.IsCodeTask,
			Status:          domain.StatusInbox,
			WritebackStatus: domain.WritebackNone,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		if desc != "" {
			t.Fields = []domain.TaskField{{Key: "说明", Value: desc}}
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
		var cur *domain.Task
		if s.store != nil {
			var gErr error
			cur, gErr = s.store.GetTask(ctx, mergedReq.TaskID)
			if gErr != nil {
				return nil, gErr
			}
			if cur == nil {
				return nil, errors.New("任务不存在")
			}
		} else {
			if s.rpcCall == nil {
				return nil, errors.New("store unavailable")
			}
			res, ok, rErr := s.rpcCall(ctx, "snapshot", json.RawMessage(`{}`))
			if !ok {
				return nil, errors.New("此操作（editTask）需要星舵桌面端（StarHelm.exe）处于运行状态")
			}
			if rErr != nil {
				return nil, rErr
			}
			cur = findTaskInSnapshot(res, mergedReq.TaskID)
			if cur == nil {
				return nil, errors.New("任务不存在")
			}
		}
		mergedReq.Title = cur.Title
		mergedReq.Description = cur.Description
		mergedReq.ExtraNotes = cur.ExtraNotes
		mergedReq.StartAt = cur.StartAt
		mergedReq.Due = cur.DueAt
		mergedReq.Priority = cur.Priority
		mergedReq.Tags = cur.Tags
		mergedReq.StatusID = cur.SourceStatusID
		mergedReq.StatusName = cur.SourceStatus
		if patch.Description == nil && patch.ExtraNotes == nil {
			mergedReq.PreserveOmittedBody = true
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
	case "global_search":
		return s.proxyAction(ctx, "globalSearch", args)
	case "get_dashboard_stats":
		return s.proxyAction(ctx, "dashboardStats", args)
	case "get_quality_radar":
		return s.proxyAction(ctx, "getQualityRadar", args)
	case "add_comment":
		return s.proxyAction(ctx, "addTaskComment", args)
	case "edit_comment":
		return s.proxyAction(ctx, "editTaskComment", args)
	case "delete_comment":
		return s.proxyAction(ctx, "deleteTaskComment", args)
	case "attach_files":
		var p struct {
			TaskID     string   `json:"taskId"`
			Paths      []string `json:"paths"`
			DeliverNow *bool    `json:"deliverNow"`
			Name       string   `json:"name"`
			Content    string   `json:"content"`
		}
		if err := json.Unmarshal(args, &p); err != nil || strings.TrimSpace(p.TaskID) == "" {
			return nil, errors.New("taskId 不能为空")
		}
		if len(p.Paths) > 0 {
			return s.proxyAction(ctx, "attachFilePaths", args)
		}
		if strings.TrimSpace(p.Content) != "" {
			return s.proxyAction(ctx, "attachText", args)
		}
		return nil, errors.New("请提供 paths 或 content")
	case "pin_task":
		return s.proxyAction(ctx, "togglePinTask", args)
	case "shelve_task":
		var p struct {
			TaskID  string   `json:"taskId"`
			TaskIDs []string `json:"taskIds"`
		}
		if err := json.Unmarshal(args, &p); err != nil {
			return nil, err
		}
		if len(p.TaskIDs) > 0 {
			return s.proxyAction(ctx, "shelveTasks", args)
		}
		if strings.TrimSpace(p.TaskID) != "" {
			return s.proxyAction(ctx, "shelveTask", args)
		}
		return nil, errors.New("taskId 或 taskIds 不能为空")
	case "unshelve_task":
		return s.proxyAction(ctx, "unshelveTask", args)
	case "archive_task":
		return s.proxyAction(ctx, "archiveTask", args)
	case "restore_task":
		return s.proxyAction(ctx, "unarchiveTask", args)
	case "close_task":
		return s.proxyAction(ctx, "closeTask", args)
	case "batch_close_tasks":
		return s.proxyAction(ctx, "batchCloseTasks", args)
	case "set_task_dependency":
		return s.proxyAction(ctx, "setTaskDependency", args)
	case "dispatch_tasks":
		return s.proxyAction(ctx, "dispatch", args)
	case "update_task_run_config":
		return s.proxyAction(ctx, "updateTaskRunConfig", args)
	case "send_steer":
		return s.proxyAction(ctx, "sendSteer", args)
	case "send_terminal_input":
		return s.proxyAction(ctx, "sendTerminalInput", args)
	case "reply_checkpoint":
		return s.proxyAction(ctx, "replyCheckpoint", args)
	case "advise_checkpoint":
		return s.proxyAction(ctx, "adviseCheckpoint", args)
	case "reset_task_to_inbox":
		return s.proxyAction(ctx, "resetTaskToInbox", args)
	case "withdraw_queued":
		return s.proxyAction(ctx, "withdrawQueued", args)
	case "sync_desktop_session":
		return s.proxyAction(ctx, "syncDesktopSession", args)
	case "adopt_session":
		var payload map[string]any
		if len(bytes.TrimSpace(args)) > 0 {
			if err := json.Unmarshal(args, &payload); err != nil {
				return nil, err
			}
		}
		if payload == nil {
			payload = map[string]any{}
		}
		envCtx := detectCallerSessionContext()
		if _, ok := payload["callerCwd"]; !ok && envCtx.Cwd != "" {
			payload["callerCwd"] = envCtx.Cwd
		}
		if v, _ := payload["orcaPaneKey"].(string); strings.TrimSpace(v) == "" && envCtx.OrcaPane != "" {
			payload["orcaPaneKey"] = envCtx.OrcaPane
		}
		if _, ok := payload["callerEnvEngine"]; !ok && envCtx.Engine != "" {
			payload["callerEnvEngine"] = envCtx.Engine
		}
		if _, ok := payload["callerEnvSessionId"]; !ok && envCtx.SessionID != "" {
			payload["callerEnvSessionId"] = envCtx.SessionID
		}
		enriched, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		return s.proxyAction(ctx, "adoptExternalSession", enriched)
	case "append_subtasks":
		return s.proxyAction(ctx, "appendSubtasks", args)
	case "remove_subtask":
		return s.proxyAction(ctx, "removeSubtask", args)
	case "abort_task":
		return s.proxyAction(ctx, "abortTask", args)
	case "review_accept":
		return s.proxyAction(ctx, "reviewAccept", args)
	case "review_rework":
		return s.proxyAction(ctx, "reviewRework", args)
	case "refresh_task_git_changes":
		return s.proxyAction(ctx, "refreshTaskGitChanges", args)
	case "get_task_file_diff":
		return s.proxyAction(ctx, "getTaskFileDiff", args)
	case "send_line_review_feedback":
		return s.proxyAction(ctx, "sendLineReviewFeedback", args)
	case "run_cross_review":
		return s.proxyAction(ctx, "runCrossReview", args)
	case "generate_review_checklist":
		return s.proxyAction(ctx, "generateReviewChecklist", args)
	case "preview_agent_rollback":
		return s.proxyAction(ctx, "previewAgentRollback", args)
	case "rollback_agent_changes":
		return s.proxyAction(ctx, "rollbackAgentChanges", args)
	case "get_task_devops_status":
		return s.proxyAction(ctx, "getTaskDevOpsStatus", args)
	case "scan_worktree_cleanup":
		return s.proxyAction(ctx, "scanWorktreeCleanup", args)
	case "clean_worktree_candidates":
		return s.proxyAction(ctx, "cleanWorktreeCandidates", args)
	case "sync_sources":
		return s.proxyAction(ctx, "syncSources", json.RawMessage(`{}`))
	case "dismiss_source_updates":
		return s.proxyAction(ctx, "dismissSourceUpdates", args)
	case "recommend_task_batches":
		return s.proxyAction(ctx, "recommendTaskBatches", args)
	case "analyze_task_preflight":
		return s.proxyAction(ctx, "analyzeTaskPreflight", args)
	case "find_similar_tasks":
		return s.proxyAction(ctx, "findSimilarTasks", args)
	case "detect_workspace_conflicts":
		return s.proxyAction(ctx, "detectWorkspaceConflicts", args)
	case "split_task_proposal":
		return s.proxyAction(ctx, "splitTaskProposal", args)
	case "apply_task_split":
		return s.proxyAction(ctx, "applyTaskSplit", args)
	case "refresh_split_children":
		return s.proxyAction(ctx, "refreshSplitChildren", args)
	case "sync_split_children_from_yunxiao":
		return s.proxyAction(ctx, "syncSplitChildrenFromYunxiao", args)
	case "retry_split_child_yunxiao":
		return s.proxyAction(ctx, "retrySplitChildYunxiao", args)
	case "remove_split_child":
		return s.proxyAction(ctx, "removeSplitChild", args)
	case "parse_quick_capture":
		return s.proxyAction(ctx, "parseQuickCapture", args)
	case "generate_close_comment":
		return s.proxyAction(ctx, "generateCloseComment", args)
	case "list_quality_lessons":
		return s.proxyAction(ctx, "listQualityLessons", json.RawMessage(`{}`))
	case "save_quality_lesson":
		return s.proxyAction(ctx, "saveQualityLesson", args)
	case "delete_quality_lesson":
		return s.proxyAction(ctx, "deleteQualityLesson", args)
	case "analyze_rework_lessons":
		return s.proxyAction(ctx, "analyzeReworkLessons", args)
	case "polish_dingtalk_reply":
		return s.proxyAction(ctx, "polishDingTalkReply", args)
	case "send_dingtalk_reply":
		return s.proxyAction(ctx, "sendDingTalkReply", args)
	case "list_automations":
		if res, ok, err := s.rpcCall(ctx, "listAutomations", json.RawMessage(`{}`)); ok {
			return compactMCPResult("listAutomations", res), err
		}
		if s.store != nil {
			return s.store.ListAutomations(ctx)
		}
		return nil, errors.New("store unavailable")
	case "list_automation_templates":
		return s.proxyAction(ctx, "listAutomationTemplates", json.RawMessage(`{}`))
	case "save_automation":
		var wrap struct {
			Rule json.RawMessage `json:"rule"`
		}
		ruleRaw := args
		if json.Unmarshal(args, &wrap) == nil && len(bytes.TrimSpace(wrap.Rule)) > 0 {
			ruleRaw = wrap.Rule
		}
		var rule domain.AutomationRule
		if err := json.Unmarshal(ruleRaw, &rule); err != nil || strings.TrimSpace(rule.Name) == "" {
			return nil, errors.New("rule.name 不能为空，请传入有效的 AutomationRule JSON 对象")
		}
		if res, ok, err := s.rpcCall(ctx, "saveAutomation", ruleRaw); ok {
			return compactMCPResult("saveAutomation", res), err
		}
		if s.store == nil {
			return nil, errors.New("store unavailable")
		}
		rule.Name = strings.TrimSpace(rule.Name)
		rule.Prompt = strings.TrimSpace(rule.Prompt)
		if rule.Prompt == "" {
			return nil, errors.New("rule.prompt 不能为空，请提供执行提示词")
		}
		rule.ID = strings.TrimSpace(rule.ID)
		if rule.ID == "" {
			rule.ID = "auto_" + uuid.NewString()[:8]
		} else if existing, err := s.store.GetAutomation(ctx, rule.ID); err == nil && existing != nil {
			rule.CreatedAt = existing.CreatedAt
			rule.LastRunAt = existing.LastRunAt
			rule.LastStatus = existing.LastStatus
			rule.RunCount = existing.RunCount
			if strings.TrimSpace(rule.SyncKey) == "" {
				rule.SyncKey = existing.SyncKey
			}
			if strings.TrimSpace(rule.RepoCanonicalID) == "" && strings.TrimSpace(rule.RepoPath) == strings.TrimSpace(existing.RepoPath) {
				rule.RepoCanonicalID = existing.RepoCanonicalID
			}
		}
		rule.RunOnHostID = strings.TrimSpace(rule.RunOnHostID)
		rule.RepoCanonicalID = strings.TrimSpace(rule.RepoCanonicalID)
		if strings.TrimSpace(rule.Trigger.Kind) == "" {
			rule.Trigger.Kind = "cron"
		}
		if rule.StationID == "" {
			cfg, _ := s.store.LoadSettings(ctx)
			if !cfg.EffectiveFeatures().CLIStations && cfg.EffectiveFeatures().CloudAIStation {
				rule.StationID = domain.StationCloudAI
			} else {
				rule.StationID = domain.StationOrca
			}
		}
		if rule.PermissionMode == "" {
			rule.PermissionMode = domain.PermAutonomousLocal
		}
		for i := range rule.Callbacks {
			if strings.TrimSpace(rule.Callbacks[i].ID) == "" {
				rule.Callbacks[i].ID = "cb_" + uuid.NewString()[:6]
			}
			if strings.TrimSpace(rule.Callbacks[i].OnStatus) == "" {
				rule.Callbacks[i].OnStatus = "all"
			}
		}
		if rule.MaxRetainRuns < 0 {
			rule.MaxRetainRuns = 0
		}
		if rule.MaxRetainRuns > 1000 {
			rule.MaxRetainRuns = 1000
		}
		if rule.MaxRetainDays < 0 {
			rule.MaxRetainDays = 0
		}
		if rule.MaxRetainDays > 3650 {
			rule.MaxRetainDays = 3650
		}
		if strings.TrimSpace(rule.SyncKey) == "" {
			rule.SyncKey = store.ComputeAutomationSyncKey(rule)
		}
		now := time.Now()
		probe := rule
		probe.Enabled = true
		if _, err := scheduler.ComputeNextAutomationRun(probe, now); err != nil {
			return nil, err
		}
		nextRun, err := scheduler.ComputeNextAutomationRun(rule, now)
		if err != nil {
			return nil, err
		}
		rule.NextRunAt = nextRun
		if err := s.store.SaveAutomation(ctx, rule); err != nil {
			return nil, err
		}
		return rule, nil
	case "toggle_automation":
		var p struct {
			ID      string `json:"id"`
			Enabled bool   `json:"enabled"`
		}
		if err := json.Unmarshal(args, &p); err != nil || strings.TrimSpace(p.ID) == "" {
			return nil, errors.New("id 不能为空")
		}
		if res, ok, err := s.rpcCall(ctx, "toggleAutomation", args); ok {
			return compactMCPResult("toggleAutomation", res), err
		}
		if s.store == nil {
			return nil, errors.New("store unavailable")
		}
		existing, err := s.store.GetAutomation(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		if existing == nil {
			return nil, errors.New("自动化规则不存在")
		}
		existing.Enabled = p.Enabled
		nextRun, err := scheduler.ComputeNextAutomationRun(*existing, time.Now())
		if err != nil {
			return nil, err
		}
		existing.NextRunAt = nextRun
		if strings.TrimSpace(existing.SyncKey) == "" {
			existing.SyncKey = store.ComputeAutomationSyncKey(*existing)
		}
		if err := s.store.SaveAutomation(ctx, *existing); err != nil {
			return nil, err
		}
		return existing, nil
	case "delete_automation":
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(args, &p); err != nil || strings.TrimSpace(p.ID) == "" {
			return nil, errors.New("id 不能为空")
		}
		if res, ok, err := s.rpcCall(ctx, "deleteAutomation", args); ok {
			return compactMCPResult("deleteAutomation", res), err
		}
		if s.store == nil {
			return nil, errors.New("store unavailable")
		}
		if _, err := s.store.DeleteAutomation(ctx, p.ID); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	case "run_automation":
		return s.proxyAction(ctx, "runAutomationNow", args)
	case "list_automation_runs":
		if res, ok, err := s.rpcCall(ctx, "listAutomationRuns", args); ok {
			return compactMCPResult("listAutomationRuns", res), err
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
	case "test_automation_callback":
		var wrap struct {
			Callback json.RawMessage `json:"callback"`
		}
		cbRaw := args
		if json.Unmarshal(args, &wrap) == nil && len(bytes.TrimSpace(wrap.Callback)) > 0 {
			cbRaw = wrap.Callback
		}
		return s.proxyAction(ctx, "testAutomationCallback", cbRaw)
	case "list_release_center":
		if res, ok, err := s.rpcCall(ctx, "listReleaseCenter", args); ok {
			return compactMCPResult("listReleaseCenter", res), err
		}
		if s.store != nil {
			tasks, err := s.store.ListTasksLight(ctx)
			if err != nil {
				return nil, err
			}
			return scheduler.BuildReleaseCenterViewFromTasks(tasks), nil
		}
		return nil, errors.New("store unavailable")
	case "stage_task_release":
		return s.proxyAction(ctx, "stageTaskRelease", args)
	case "save_release_manifest":
		return s.proxyAction(ctx, "saveReleaseManifest", args)
	case "mark_tasks_released":
		return s.proxyAction(ctx, "markTasksReleased", args)
	case "analyze_release_plan":
		return s.proxyAction(ctx, "analyzeReleasePlan", args)
	case "create_release_deploy_task":
		return s.proxyAction(ctx, "createReleaseDeployTask", args)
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
	stFilter := strings.ToLower(strings.TrimSpace(status))
	srcFilter := strings.ToLower(strings.TrimSpace(source))
	q := strings.ToLower(strings.TrimSpace(search))
	var (
		all []domain.Task
		err error
	)
	if stFilter != "" {
		all, err = s.store.ListTasksByStatuses(ctx, domain.TaskStatus(stFilter))
	} else {
		all, err = s.store.ListTasksLight(ctx)
	}
	if err != nil {
		return nil, err
	}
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

func taskMapStatus(tm map[string]any) string {
	for _, k := range []string{"st", "status"} {
		v, ok := tm[k]
		if !ok || v == nil {
			continue
		}
		if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
			return s
		}
	}
	return ""
}

func findTaskInSnapshot(res any, taskID string) *domain.Task {
	if res == nil || taskID == "" {
		return nil
	}
	switch v := res.(type) {
	case domain.Snapshot:
		for i := range v.Tasks {
			if v.Tasks[i].ID == taskID {
				cp := v.Tasks[i]
				return &cp
			}
		}
		return nil
	case *domain.Snapshot:
		if v == nil {
			return nil
		}
		for i := range v.Tasks {
			if v.Tasks[i].ID == taskID {
				cp := v.Tasks[i]
				return &cp
			}
		}
		return nil
	}
	b, err := json.Marshal(res)
	if err != nil {
		return nil
	}
	var snap struct {
		Tasks []domain.Task `json:"tasks"`
	}
	if err := json.Unmarshal(b, &snap); err != nil {
		return nil
	}
	for i := range snap.Tasks {
		if snap.Tasks[i].ID == taskID {
			cp := snap.Tasks[i]
			return &cp
		}
	}
	return nil
}

func parseTaskMapTime(v any) time.Time {
	switch tv := v.(type) {
	case time.Time:
		return tv.UTC()
	case string:
		s := strings.TrimSpace(tv)
		if s == "" {
			return time.Time{}
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC()
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func taskMapNewerOrEqual(candCreated, candUpdated, bestCreated, bestUpdated time.Time) bool {
	cPrimary := candCreated
	if cPrimary.IsZero() {
		cPrimary = candUpdated
	}
	bPrimary := bestCreated
	if bPrimary.IsZero() {
		bPrimary = bestUpdated
	}
	if !cPrimary.Equal(bPrimary) {
		return cPrimary.After(bPrimary)
	}
	if !candUpdated.Equal(bestUpdated) {
		return candUpdated.After(bestUpdated)
	}
	return true
}

func formatJSONText(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}
