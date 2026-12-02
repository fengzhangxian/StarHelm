package probe

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"starhelm/internal/domain"

	_ "modernc.org/sqlite"
)

// Prober performs non-blocking auto-detection of local agent CLIs, MCP endpoints, T3 Code DingTalk jobs, and git repos (§4.1).
type Prober struct {
	httpClient   *http.Client
	agyModelsMu  sync.Mutex
	agyModels    []string
}

func New() *Prober {
	return &Prober{
		httpClient: &http.Client{Timeout: 3 * time.Second},
	}
}

var semverRe = regexp.MustCompile(`\d+\.\d+(?:\.\d+)?`)
var cursorVerDirRe = regexp.MustCompile(`^\d{4}\.\d{1,2}\.\d{1,2}(?:-\d{2}-\d{2}-\d{2})?-[a-f0-9]+$`)

var defaultAgyModels = []string{
	"gemini-4-neon-high",
	"gemini-4-neon-xhigh",
	"gemini-4-neon-medium",
	"gemini-4-neon-low",
	"gemini-4-carbon-high",
	"gemini-4-carbon-medium",
	"claude-opus-5-5-high",
	"claude-sonnet-4-6-high",
}

var defaultCodexModels = []string{
	"gpt-5.4",
	"gpt-5.3-codex",
	"gpt-5.2-codex",
	"o3",
}

var defaultCursorModels = []string{
	"auto",
	"claude-4-sonnet",
	"claude-4-opus",
	"gpt-5",
	"gemini-2.5-pro",
}

var defaultDeepSeekHarnessModels = []string{
	"deepseek-chat",
	"deepseek-reasoner",
}

// ProbeStations detects all built-in agent engines concurrently while strictly honoring manual overrides (§4.1 / J1-J2).
func (p *Prober) ProbeStations(ctx context.Context, overrides map[domain.StationID]domain.StationOverride) []domain.StationProbe {
	return p.probeStationsOpts(ctx, overrides, false)
}

// ProbeStationsFast detects all built-in agent engines without running slow/noisy subcommands (like `agy models`,
// which boots every configured local MCP server & PowerShell/cmd hook on startup).
func (p *Prober) ProbeStationsFast(ctx context.Context, overrides map[domain.StationID]domain.StationOverride) []domain.StationProbe {
	return p.probeStationsOpts(ctx, overrides, true)
}

// ProbeAllStations detects all 7 built-in stations plus all configured custom agent stations.
func (p *Prober) ProbeAllStations(ctx context.Context, cfg domain.AppSettings, fast bool) []domain.StationProbe {
	builtIn := p.probeStationsOpts(ctx, cfg.StationOverrides, fast)
	custom := BuildCustomStationProbes(cfg.CustomAgents, cfg.StationOverrides, cfg.MCPServers)
	return append(builtIn, custom...)
}

// ProbeSingleStation runs a targeted live probe for one station ID (used for on-demand self-healing before failing dispatch).
func (p *Prober) ProbeSingleStation(ctx context.Context, cfg domain.AppSettings, id domain.StationID) (domain.StationProbe, bool) {
	if domain.IsCustomStationID(id) {
		for _, st := range BuildCustomStationProbes(cfg.CustomAgents, cfg.StationOverrides, cfg.MCPServers) {
			if st.ID == id {
				return st, true
			}
		}
		return domain.StationProbe{}, false
	}
	var ov *domain.StationOverride
	if cfg.StationOverrides != nil {
		if v, ok := cfg.StationOverrides[id]; ok {
			cp := v
			ov = &cp
		}
	}
	st := p.probeOneStation(ctx, id, ov, true)
	if st.Name == "" && st.EffectivePath == "" {
		return domain.StationProbe{}, false
	}
	return st, true
}

// BuildCustomStationProbes synthesizes live StationProbe entries for every configured custom agent.
func BuildCustomStationProbes(agents []domain.CustomAgentConfig, overrides map[domain.StationID]domain.StationOverride, mcps []domain.MCPServerConfig) []domain.StationProbe {
	if len(agents) == 0 {
		return nil
	}
	now := time.Now().UTC()
	enabledMCP := make(map[string]bool, len(mcps))
	for _, m := range mcps {
		if m.Enabled {
			enabledMCP[m.ID] = true
		}
	}
	out := make([]domain.StationProbe, 0, len(agents))
	for _, ca := range agents {
		id := domain.StationIDForCustomAgent(ca.ID)
		ov := overrides[id]
		proto := strings.ToLower(strings.TrimSpace(ca.Protocol))
		if proto != "anthropic" {
			proto = "openai"
		}
		protoLbl := "OpenAI 兼容"
		if proto == "anthropic" {
			protoLbl = "Anthropic 兼容"
		}
		role := strings.TrimSpace(ca.Role)
		if role == "" {
			role = "自定义大模型智能体"
		}
		model := strings.TrimSpace(ca.Model)
		baseURL := strings.TrimSpace(ca.BaseURL)
		hasKey := strings.TrimSpace(ca.APIKey) != "" || ca.HasAPIKey
		localEp := isLocalLLMEndpoint(baseURL)

		ready := ca.Enabled && baseURL != "" && model != "" && (hasKey || localEp)
		reason := ""
		fixHint := ""
		if !ca.Enabled {
			reason = "已停用"
			fixHint = "在工位设置中重新启用即可派发"
		} else if baseURL == "" {
			reason = "未配置 API Base URL"
			fixHint = "请填写模型接口地址"
		} else if model == "" {
			reason = "未配置模型名"
			fixHint = "请填写模型标识"
		} else if !hasKey && !localEp {
			reason = "未配置 API Key"
			fixHint = "请填写 API Key（本地 Ollama/vLLM 地址可免填）"
		}

		mcpCount := 0
		for _, mid := range ca.MCPServerIDs {
			if enabledMCP[mid] {
				mcpCount++
			}
		}
		var capParts []string
		capParts = append(capParts, protoLbl)
		if model != "" {
			capParts = append(capParts, "模型 "+model)
		}
		if ca.ToolsEnabled {
			capParts = append(capParts, "内置工具已开启")
		} else {
			capParts = append(capParts, "纯对话模式")
		}
		if mcpCount > 0 {
			capParts = append(capParts, fmt.Sprintf("挂载 %d 个 MCP", mcpCount))
		}

		verRunes := []rune(model)
		ver := model
		if len(verRunes) > 24 {
			ver = string(verRunes[:24]) + "…"
		}
		var models []string
		if model != "" {
			models = []string{model}
		}
		out = append(out, domain.StationProbe{
			ID:                   id,
			Name:                 strings.TrimSpace(ca.Name),
			Role:                 role,
			Ready:                ready,
			Version:              ver,
			EffectivePath:        baseURL,
			AvailableModels:      models,
			Reason:               reason,
			FixHint:              fixHint,
			SupportsDetach:       true,
			SupportsResume:       true,
			SupportsNativePrompt: true,
			SupportsHardDeny:     true,
			CapabilityNote:       strings.Join(capParts, " · "),
			IsCustom:             true,
			ShowInDock:           ca.Enabled && ca.ShowInDock && !ov.HiddenInDock,
			Protocol:             proto,
			CheckedAt:            now,
		})
	}
	return out
}

func isLocalLLMEndpoint(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "localhost" || host == "127.0.0.1" || host == "::1" || host == "0.0.0.0"
}

func (p *Prober) probeStationsOpts(ctx context.Context, overrides map[domain.StationID]domain.StationOverride, fast bool) []domain.StationProbe {
	ids := []domain.StationID{
		domain.StationClaude,
		domain.StationCodex,
		domain.StationCursor,
		domain.StationDeepSeekHarness,
		domain.StationOrca,
		domain.StationAgy,
		domain.StationT3Code,
	}
	results := make([]domain.StationProbe, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(idx int, sid domain.StationID) {
			defer wg.Done()
			var ov *domain.StationOverride
			if overrides != nil {
				if v, ok := overrides[sid]; ok {
					cp := v
					ov = &cp
				}
			}
			results[idx] = p.probeOneStation(ctx, sid, ov, fast)
		}(i, id)
	}
	wg.Wait()
	return results
}

func (p *Prober) probeOneStation(ctx context.Context, id domain.StationID, ov *domain.StationOverride, fast bool) domain.StationProbe {
	now := time.Now().UTC()
	base := domain.StationProbe{
		ID:         id,
		CheckedAt:  now,
		ShowInDock: ov == nil || !ov.HiddenInDock,
	}
	switch id {
	case domain.StationClaude:
		base.Name = "Claude Code"
		base.Role = "深度编码理解、架构重构与严格审查"
		base.SupportsDetach = true
		base.SupportsResume = true
		base.SupportsNativePrompt = true
		base.SupportsHardDeny = true
		base.SupportsNativePTY = true
		base.SupportedModes = []string{"pty", "stream"}
		base.LaunchMode = "pty"
		if ov != nil && strings.EqualFold(strings.TrimSpace(ov.LaunchMode), "stream") {
			base.LaunchMode = "stream"
		}
		base.AvailableModels = []string{"sonnet", "opus", "haiku", "fable"}
		base.CapabilityNote = "默认原生交互终端（ConPTY + xterm.js）与结构化对话流双视图同步，支持 /model、Shift+Tab 与 --resume 续接"
		// Prefer direct native claude.exe binaries BEFORE generic "claude" / "claude.cmd"
		// so Windows never resolves the npm claude.cmd batch shim (which spawns cmd.exe on startup & triage).
		claudeCandidates := []string{"claude.exe"}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			claudeCandidates = append(claudeCandidates, filepath.Join(home, ".local", "bin", "claude.exe"))
		}
		if appData := os.Getenv("APPDATA"); appData != "" {
			claudeCandidates = append(claudeCandidates, filepath.Join(appData, "npm", "node_modules", "@anthropic-ai", "claude-code", "bin", "claude.exe"))
		}
		claudeCandidates = append(claudeCandidates, "claude", "claude.cmd")
		return p.probeCLI(ctx, base, ov, claudeCandidates, []string{"--version"}, "npm i -g @anthropic-ai/claude-code")

	case domain.StationOrca:
		base.Name = "Orca"
		base.Role = "多 Worktree 物理隔离与并行调度"
		base.SupportsDetach = true
		base.SupportsResume = true
		base.SupportsNativePrompt = false
		base.SupportsHardDeny = false
		base.AvailableModels = []string{"sonnet", "opus", "haiku", "gemini-4-neon-high", "claude-opus-5-5-high"}
		base.CapabilityNote = "原生 worktree 与托管终端隔离；派发后直接在 Orca 桌面端工作区可见并可随时接管"
		candidates := []string{"orca.exe", "orca"}
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			candidates = append(candidates, filepath.Join(local, "Programs", "orca", "resources", "bin", "orca.exe"))
		}
		res := p.probeCLI(ctx, base, ov, candidates, []string{"--version"}, "安装或启动 Orca Desktop 并确保 orca.exe 在 PATH 中")
		if res.EffectivePath != "" {
			// Check whether Orca runtime is reachable (stdout-only JSON so stderr warnings never break parsing).
			stCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			out, err := runHiddenStdout(stCtx, res.EffectivePath, "status", "--json")
			cancel()
			var stResp struct {
				OK     bool `json:"ok"`
				Result struct {
					App struct {
						Running bool `json:"running"`
					} `json:"app"`
					Runtime struct {
						Reachable  bool   `json:"reachable"`
						AppVersion string `json:"appVersion"`
					} `json:"runtime"`
				} `json:"result"`
			}
			if err == nil && json.Unmarshal([]byte(out), &stResp) == nil &&
				(stResp.OK || stResp.Result.Runtime.AppVersion != "" || stResp.Result.App.Running || stResp.Result.Runtime.Reachable) {
				if !res.Ready {
					if stResp.Result.Runtime.AppVersion != "" {
						res.Version = "v" + strings.TrimPrefix(stResp.Result.Runtime.AppVersion, "v")
					}
					res.Ready = true
					res.Reason = ""
					res.FixHint = ""
				}
				if stResp.Result.App.Running && stResp.Result.Runtime.Reachable {
					res.CapabilityNote = "Orca 运行时在线 · " + res.CapabilityNote
				} else {
					res.CapabilityNote = "Orca CLI 就绪（派发时自动拉起桌面端）· " + res.CapabilityNote
				}
			} else if res.Ready {
				res.CapabilityNote = "Orca CLI 就绪（派发时自动拉起运行时）· " + res.CapabilityNote
			}
		}
		return res

	case domain.StationAgy:
		base.Name = "Antigravity"
		base.Role = "沙箱实测、浏览器验证与工具协同"
		base.SupportsDetach = true
		base.SupportsResume = true
		base.SupportsNativePrompt = true
		base.SupportsHardDeny = true
		base.SupportsNativePTY = true
		base.SupportedModes = []string{"pty", "stream"}
		base.LaunchMode = "pty"
		if ov != nil && strings.EqualFold(strings.TrimSpace(ov.LaunchMode), "stream") {
			base.LaunchMode = "stream"
		}
		base.CapabilityNote = "默认原生交互终端与对话流双视图同步，支持 --conversation 续接、模型/推理强度切换与自主执行"
		candidates := []string{"agy.exe", "agy"}
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			candidates = append(candidates, filepath.Join(local, "agy", "bin", "agy.exe"))
		}
		res := p.probeCLI(ctx, base, ov, candidates, []string{"--version"}, "安装 Antigravity CLI 并确认 agy.exe 可执行")
		if res.Ready {
			p.agyModelsMu.Lock()
			cached := append([]string(nil), p.agyModels...)
			p.agyModelsMu.Unlock()
			if len(cached) > 0 {
				res.AvailableModels = cached
			} else {
				res.AvailableModels = append([]string(nil), defaultAgyModels...)
			}
			// `agy models` boots all local MCP servers (pwsh/powershell/cmd hooks, 7-10s),
			// so skip it during fast cold startup and only live-refresh on explicit probe calls.
			if !fast {
				mCtx, mCancel := context.WithTimeout(ctx, 10*time.Second)
				if mOut, mErr := runHiddenCmd(mCtx, res.EffectivePath, "models"); mErr == nil {
					var discovered []string
					for _, ln := range strings.Split(mOut, "\n") {
						ln = strings.TrimSpace(ln)
						if ln == "" || strings.HasPrefix(ln, "Fetching") {
							continue
						}
						fields := strings.Fields(ln)
						if len(fields) >= 1 && !strings.HasPrefix(fields[0], "-") {
							discovered = append(discovered, fields[0])
						}
					}
					if len(discovered) > 0 {
						res.AvailableModels = discovered
						p.agyModelsMu.Lock()
						p.agyModels = append([]string(nil), discovered...)
						p.agyModelsMu.Unlock()
					}
				}
				mCancel()
			}
		}
		return res

	case domain.StationCodex:
		base.Name = "Codex"
		base.Role = "OpenAI 深度代码工程与自动化改造（CLI + 桌面端联动）"
		base.SupportsDetach = true
		base.SupportsResume = true
		base.SupportsNativePrompt = true
		base.SupportsHardDeny = false
		base.SupportsNativePTY = true
		base.SupportedModes = []string{"pty", "stream"}
		base.AvailableModels = discoverCodexModels()
		bundledCLI, desktopReady, desktopPath := ResolveCodexDesktopCLI()
		base.DesktopReady = desktopReady
		base.DesktopPath = desktopPath
		launchMode := "pty"
		preferDesktopBin := desktopReady
		if ov != nil {
			switch strings.ToLower(strings.TrimSpace(ov.LaunchMode)) {
			case "stream", "headless":
				launchMode = "stream"
			case "cli":
				launchMode = "pty"
				preferDesktopBin = false
			case "desktop":
				launchMode = "pty"
				preferDesktopBin = true
			case "pty":
				launchMode = "pty"
			}
		}
		base.LaunchMode = launchMode
		candidates := []string{"codex.exe", "codex", "codex.cmd"}
		if appData := os.Getenv("APPDATA"); appData != "" {
			candidates = append(candidates, filepath.Join(appData, "npm", "codex.cmd"))
		}
		if bundledCLI != "" {
			if preferDesktopBin {
				candidates = append([]string{bundledCLI}, candidates...)
			} else {
				candidates = append(candidates, bundledCLI)
			}
		}
		res := p.probeCLI(ctx, base, ov, candidates, []string{"--version"}, "npm i -g @openai/codex 或安装官方 Codex 桌面端")
		if res.Ready {
			if desktopReady {
				res.CapabilityNote = "官方 Codex CLI + 桌面端就绪 · 原生交互终端与对话流双视图同步，支持 resume 续聊与一键跳转桌面端"
			} else {
				res.CapabilityNote = "官方 Codex CLI 就绪 · 原生交互终端与对话流双视图同步，支持 resume 会话续聊"
			}
		}
		return res

	case domain.StationCursor:
		base.Name = "Cursor"
		base.Role = "Cursor Agent 编码、审查与 IDE 联动"
		base.SupportsDetach = true
		base.SupportsResume = true
		base.SupportsNativePrompt = true
		base.SupportsHardDeny = false
		base.SupportsNativePTY = true
		base.SupportedModes = []string{"pty", "headless", "acp"}
		base.AvailableModels = append([]string(nil), defaultCursorModels...)
		launchMode := "pty"
		if ov != nil {
			switch strings.ToLower(strings.TrimSpace(ov.LaunchMode)) {
			case "acp", "headless", "pty":
				launchMode = strings.ToLower(strings.TrimSpace(ov.LaunchMode))
			}
		}
		base.LaunchMode = launchMode
		cliPath, desktopReady, desktopPath := ResolveCursorAgentCLI()
		base.DesktopReady = desktopReady
		base.DesktopPath = desktopPath
		return p.probeCursorCLI(ctx, base, ov, cliPath)

	case domain.StationDeepSeekHarness:
		base.Name = "DeepSeek Harness"
		base.Role = "DeepSeek 官方 Agent Harness（原生终端 / ACP 双模式）"
		base.SupportsDetach = true
		base.SupportsResume = true
		base.SupportsNativePrompt = true
		base.SupportsHardDeny = false
		base.SupportsNativePTY = true
		base.SupportedModes = []string{"pty", "acp", "headless", "custom"}
		base.AvailableModels = append([]string(nil), defaultDeepSeekHarnessModels...)
		launchMode := "pty"
		if ov != nil {
			switch strings.ToLower(strings.TrimSpace(ov.LaunchMode)) {
			case "headless", "custom", "acp", "pty":
				launchMode = strings.ToLower(strings.TrimSpace(ov.LaunchMode))
			}
		}
		base.LaunchMode = launchMode
		candidates := []string{"dsh.exe", "dsh", "dsh.cmd"}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			candidates = append(candidates,
				filepath.Join(home, ".local", "bin", "dsh.exe"),
				filepath.Join(home, ".local", "bin", "dsh"),
				filepath.Join(home, ".cargo", "bin", "dsh.exe"),
				filepath.Join(home, ".cargo", "bin", "dsh"),
			)
		}
		if appData := os.Getenv("APPDATA"); appData != "" {
			candidates = append(candidates, filepath.Join(appData, "npm", "dsh.cmd"))
		}
		res := p.probeCLI(ctx, base, ov, candidates, []string{"--version"}, "安装 deepseek-harness (dsh) 并确保在 PATH 中")
		if res.Ready {
			profNote := "默认 --profile acp 双向流式"
			if launchMode == "headless" {
				profNote = "headless 无头模式"
			} else if launchMode == "custom" && ov != nil && strings.TrimSpace(ov.Profile) != "" {
				profNote = "自定义 Profile: " + strings.TrimSpace(ov.Profile)
			}
			res.CapabilityNote = "官方 dsh 就绪 · " + profNote + " · 支持复用本地配置或星舵内覆写 Key/模型"
		}
		return res

	case domain.StationT3Code:
		base.Name = "T3 Code"
		base.Role = "长程持久线程、定时校准与自动闭环"
		base.SupportsDetach = true
		base.SupportsResume = true
		base.SupportsNativePrompt = false
		base.SupportsHardDeny = false
		base.CapabilityNote = "官方 t3 CLI 线程引擎；派发后直接在 T3 Code 桌面端线程列表可见，支持实时追踪与继续对话"
		return p.probeT3Code(ctx, base, ov)
	}
	base.Reason = "未知工位类型"
	return base
}

func discoverCodexModels() []string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return append([]string(nil), defaultCodexModels...)
	}
	data, err := os.ReadFile(filepath.Join(home, ".codex", "models_cache.json"))
	if err != nil || len(data) == 0 {
		return append([]string(nil), defaultCodexModels...)
	}
	var cache struct {
		Models []struct {
			Slug string `json:"slug"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &cache); err != nil || len(cache.Models) == 0 {
		return append([]string(nil), defaultCodexModels...)
	}
	seen := make(map[string]bool, len(cache.Models))
	var out []string
	for _, m := range cache.Models {
		slug := strings.TrimSpace(m.Slug)
		if slug == "" || seen[slug] {
			continue
		}
		seen[slug] = true
		out = append(out, slug)
		if len(out) >= 24 {
			break
		}
	}
	if len(out) == 0 {
		return append([]string(nil), defaultCodexModels...)
	}
	return out
}

func (p *Prober) probeCursorCLI(ctx context.Context, base domain.StationProbe, ov *domain.StationOverride, detected string) domain.StationProbe {
	const fixHint = "安装官方 Cursor CLI（Windows: irm 'https://cursor.com/install?win32=true' | iex）并执行 cursor-agent login"
	base.DetectedPath = detected
	effective := detected
	if ov != nil && strings.TrimSpace(ov.CustomPath) != "" {
		effective = strings.TrimSpace(ov.CustomPath)
		base.Overridden = true
	}
	base.EffectivePath = effective
	if effective == "" {
		base.Ready = false
		base.Reason = "未检测到官方 Cursor CLI (cursor-agent)"
		base.FixHint = fixHint
		return base
	}
	vCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var out string
	var err error
	if strings.HasSuffix(strings.ToLower(effective), ".js") {
		nodeExe := filepath.Join(filepath.Dir(effective), "node.exe")
		if _, stErr := os.Stat(nodeExe); stErr != nil {
			nodeExe = resolveExecutable([]string{"node.exe", "node"})
		}
		if nodeExe == "" {
			base.Ready = false
			base.Reason = "未找到配套 node.exe 运行 Cursor CLI"
			base.FixHint = fixHint
			return base
		}
		cmd := exec.CommandContext(vCtx, nodeExe, effective, "--version")
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			cmd.Env = append(os.Environ(), "NODE_COMPILE_CACHE="+filepath.Join(local, "cursor-compile-cache"))
		}
		hideWindow(cmd)
		rawOut, cErr := cmd.CombinedOutput()
		out, err = string(rawOut), cErr
	} else {
		out, err = runHiddenCmd(vCtx, effective, "--version")
	}
	if err != nil {
		base.Ready = false
		if vCtx.Err() == context.DeadlineExceeded {
			base.Reason = "版本探测超时（>12s，可点击「重新检测」重试）"
		} else {
			base.Reason = fmt.Sprintf("版本探测失败：%v", err)
		}
		base.FixHint = fixHint
		return base
	}
	if m := semverRe.FindString(out); m != "" {
		base.Version = "v" + m
	} else {
		base.Version = strings.TrimSpace(firstLine(out))
	}
	base.Ready = true
	modeLbl := "Headless stream-json 流式执行"
	if base.LaunchMode == "acp" {
		modeLbl = "官方 ACP 协议模式"
	}
	if base.DesktopReady {
		base.CapabilityNote = "官方 Cursor CLI 就绪（" + modeLbl + "）· 支持 --resume 续聊与一键用 Cursor IDE 打开目录"
	} else {
		base.CapabilityNote = "官方 Cursor CLI 就绪（" + modeLbl + "）· 支持 --resume 会话续聊与三档权限"
	}
	return base
}

func (p *Prober) probeCLI(ctx context.Context, base domain.StationProbe, ov *domain.StationOverride, candidates []string, verArgs []string, fixHint string) domain.StationProbe {
	detected := resolveExecutable(candidates)
	base.DetectedPath = detected
	effective := detected
	if ov != nil && strings.TrimSpace(ov.CustomPath) != "" {
		effective = strings.TrimSpace(ov.CustomPath)
		base.Overridden = true
	}
	base.EffectivePath = effective
	if effective == "" {
		base.Ready = false
		base.Reason = "未检测到可执行文件"
		base.FixHint = fixHint
		return base
	}
	if _, err := os.Stat(effective); err != nil {
		if _, lookErr := exec.LookPath(effective); lookErr != nil {
			base.Ready = false
			base.Reason = fmt.Sprintf("路径不可访问：%s", effective)
			base.FixHint = "请检查手工覆写路径或恢复自动识别"
			return base
		}
	}
	var out string
	var err error
	var timedOut bool
	for attempt := 0; attempt < 2; attempt++ {
		vCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		out, err = runHiddenCmd(vCtx, effective, verArgs...)
		timedOut = vCtx.Err() == context.DeadlineExceeded
		cancel()
		if err == nil {
			break
		}
		if attempt == 0 && (timedOut || strings.TrimSpace(out) == "") {
			time.Sleep(150 * time.Millisecond)
			continue
		}
		break
	}
	if err != nil {
		base.Ready = false
		if timedOut {
			base.Reason = "版本探测超时（>12s，可点击「重新检测」重试）"
		} else if detail := firstLine(out); detail != "" {
			base.Reason = fmt.Sprintf("版本探测失败：%v（%s）", err, detail)
		} else {
			base.Reason = fmt.Sprintf("版本探测失败：%v", err)
		}
		base.FixHint = fixHint
		return base
	}
	if m := semverRe.FindString(out); m != "" {
		base.Version = "v" + m
	} else {
		base.Version = strings.TrimSpace(firstLine(out))
	}
	base.Ready = true
	return base
}

func (p *Prober) probeT3Code(ctx context.Context, base domain.StationProbe, ov *domain.StationOverride) domain.StationProbe {
	home, _ := os.UserHomeDir()
	local := os.Getenv("LOCALAPPDATA")

	// Prefer the official `t3` CLI launcher so dispatched tasks create real visible threads inside T3 Code Desktop!
	cliCandidates := []string{"t3.cmd", "t3.exe", "t3"}
	if home != "" {
		cliCandidates = append(cliCandidates,
			filepath.Join(home, ".t3", "bin", "t3.cmd"),
			filepath.Join(home, ".t3", "bin", "t3.exe"),
		)
	}
	cliPath := resolveExecutable(cliCandidates)

	exePath := ""
	if local != "" {
		cand := filepath.Join(local, "Programs", "t3code", "T3 Code (Nightly).exe")
		if _, err := os.Stat(cand); err == nil {
			exePath = cand
		}
	}
	dbPath := ""
	if home != "" {
		cand := filepath.Join(home, ".t3", "userdata", "statev2.sqlite")
		if _, err := os.Stat(cand); err == nil {
			dbPath = cand
		}
	}
	base.DetectedPath = cliPath
	if base.DetectedPath == "" {
		base.DetectedPath = exePath
	}
	if base.DetectedPath == "" {
		base.DetectedPath = dbPath
	}
	effective := base.DetectedPath
	if ov != nil && strings.TrimSpace(ov.CustomPath) != "" {
		effective = strings.TrimSpace(ov.CustomPath)
		base.Overridden = true
	}
	base.EffectivePath = effective
	if effective == "" {
		base.Ready = false
		base.Reason = "未检测到 T3 Code CLI（t3.cmd）或本地安装目录"
		base.FixHint = "请安装并打开一次 T3 Code 桌面端以生成 ~/.t3/bin/t3.cmd，或在设置中指定路径"
		return base
	}

	if ov != nil && strings.TrimSpace(ov.CustomPath) != "" {
		if _, err := os.Stat(effective); err != nil {
			if _, lookErr := exec.LookPath(effective); lookErr != nil {
				base.Ready = false
				base.Reason = fmt.Sprintf("路径不可访问：%s", effective)
				base.FixHint = "请检查手工覆写路径或恢复自动识别"
				return base
			}
		}
	}

	verStr := "v2.x"
	noManualOverride := ov == nil || strings.TrimSpace(ov.CustomPath) == ""
	if cliPath == "" && resolveExecutable([]string{"claude.exe", "claude", "claude.cmd", "agy.exe", "agy"}) == "" && noManualOverride {
		base.Ready = false
		base.Reason = "已发现 T3 Code 数据目录，但未检测到 t3 CLI 或可用底层引擎"
		base.FixHint = "打开 T3 Code 桌面端自动安装 t3 命令，或安装 Claude Code / Antigravity CLI"
		return base
	}
	if noManualOverride {
		serverBin := ""
		if exePath != "" {
			asarPath := filepath.Join(filepath.Dir(exePath), "resources", "server.asar")
			// On Windows/macOS Electron packages server.asar as a single archive file (not an OS directory),
			// so stat server.asar itself before passing the virtual inner path to ELECTRON_RUN_AS_NODE=1.
			if info, sErr := os.Stat(asarPath); sErr == nil && !info.IsDir() {
				serverBin = filepath.Join(asarPath, "apps", "server", "dist", "bin.mjs")
			}
		}
		if (exePath != "" && serverBin != "") || cliPath != "" {
			vCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			var out string
			var err error
			if exePath != "" && serverBin != "" {
				// Prefer invoking the bundled Electron binary with ELECTRON_RUN_AS_NODE=1 directly instead of
				// spawning cmd.exe via t3.cmd on Windows startup (faster & eliminates batch wrapper overhead).
				cmd := exec.CommandContext(vCtx, exePath, serverBin, "--version")
				cmd.Env = append(os.Environ(), "ELECTRON_RUN_AS_NODE=1", "T3CODE_DESKTOP_CLI_LAUNCHER=1")
				hideWindow(cmd)
				var raw []byte
				raw, err = cmd.CombinedOutput()
				out = string(raw)
			} else if cliPath != "" {
				out, err = runHiddenCmd(vCtx, cliPath, "--version")
			}
			if err == nil {
				if m := semverRe.FindString(out); m != "" {
					verStr = "v" + m
				} else if ln := strings.TrimSpace(firstLine(out)); ln != "" {
					verStr = ln
				}
			}
			cancel()
		}
	}
	base.Ready = true
	base.Version = verStr
	if ov != nil && ov.CustomPort > 0 {
		base.CapabilityNote = fmt.Sprintf("自定义端口 %d · %s", ov.CustomPort, base.CapabilityNote)
	}
	if dbPath != "" {
		jobs, err := ReadT3DingTalkHealth(dbPath)
		if err == nil && len(jobs) > 0 {
			base.Version = fmt.Sprintf("%s · %d 定时任务", verStr, len(jobs))
		}
		if mods := discoverT3Models(ctx, dbPath); len(mods) > 0 {
			base.AvailableModels = mods
		}
	}
	return base
}

// discoverT3Models reads distinct real model slugs recently used in T3 Code Desktop so the UI
// dropdown offers valid T3 provider models instead of incompatible hardcoded aliases.
func discoverT3Models(ctx context.Context, dbPath string) []string {
	uriPath := filepath.ToSlash(dbPath)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	u := &url.URL{Scheme: "file", Path: uriPath}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(1500)")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil
	}
	defer db.Close()
	qCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	rows, err := db.QueryContext(qCtx, `SELECT payload_json FROM orchestration_v2_projection_threads WHERE payload_json IS NOT NULL ORDER BY updated_at DESC LIMIT 40`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	seen := make(map[string]bool)
	var out []string
	for rows.Next() {
		var pj string
		if rows.Scan(&pj) != nil || pj == "" {
			continue
		}
		var obj map[string]any
		if json.Unmarshal([]byte(pj), &obj) != nil {
			continue
		}
		m, _ := obj["model"].(string)
		if m == "" {
			if sel, ok := obj["modelSelection"].(map[string]any); ok {
				m, _ = sel["model"].(string)
			}
		}
		m = strings.TrimSpace(m)
		if m != "" && !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

// ReadT3DingTalkHealth reads the existing DingTalk→Dida scheduled tasks from T3 Code SQLite in safe read-only mode (§1.2 / §4.1).
func ReadT3DingTalkHealth(dbPath string) ([]domain.DingTalkJobHealth, error) {
	if dbPath == "" {
		home, _ := os.UserHomeDir()
		if home != "" {
			dbPath = filepath.Join(home, ".t3", "userdata", "statev2.sqlite")
		}
	}
	if dbPath == "" {
		return nil, os.ErrNotExist
	}
	if _, err := os.Stat(dbPath); err != nil {
		return nil, err
	}
	uriPath := filepath.ToSlash(dbPath)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	u := &url.URL{Scheme: "file", Path: uriPath}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(2000)")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	defer db.Close()

	qCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	rows, err := db.QueryContext(qCtx, `
SELECT task_id, title, enabled, COALESCE(last_run_at, ''), COALESCE(last_run_status, ''), COALESCE(last_run_error, ''), COALESCE(run_count, 0)
FROM scheduled_tasks
ORDER BY updated_at DESC
LIMIT 20`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.DingTalkJobHealth
	for rows.Next() {
		var j domain.DingTalkJobHealth
		var enabled int
		if err := rows.Scan(&j.TaskID, &j.Title, &enabled, &j.LastRunAt, &j.LastRunStatus, &j.LastRunError, &j.RunCount); err != nil {
			continue
		}
		j.Enabled = enabled != 0
		out = append(out, j)
	}
	return out, rows.Err()
}

// ProbeSources inspects local MCP config files & endpoints for Dida365, Yunxiao, and DingTalk-via-T3 without printing secrets (§4.1 / §4.9).
func (p *Prober) ProbeSources(ctx context.Context, cfg domain.AppSettings) ([]domain.SourceStatus, []domain.DingTalkJobHealth) {
	detectedDidaURL, detectedYunxiaoURL := DiscoverLocalMCPEndpoints()
	didaURL := strings.TrimSpace(cfg.DidaEndpoint)
	if didaURL == "" {
		didaURL = detectedDidaURL
	}
	yxURL := strings.TrimSpace(cfg.YunxiaoEndpoint)
	if yxURL == "" {
		yxURL = detectedYunxiaoURL
	}

	var sources []domain.SourceStatus

	// 1. Yunxiao via Magpie Hub or custom MCP
	yx := domain.SourceStatus{ID: "yunxiao", Name: "云效工作项", Endpoint: yxURL}
	if yxURL == "" {
		yx.Reason = "未检测到云效 MCP 入口（请在「设置 → 云效」填写端点或确认 Magpie Hub 运行中）"
	} else if err := p.pingMCP(ctx, yxURL, cfg.YunxiaoToken, ""); err != nil {
		yx.Reason = fmt.Sprintf("连接未就绪：%v", err)
		yx.LastError = err.Error()
	} else {
		yx.Ready = true
		if strings.Contains(yxURL, "127.0.0.1:3425") {
			yx.Detail = "已通过本机 Magpie Hub 自动识别"
		} else {
			yx.Detail = "云效 MCP 连通正常"
		}
	}
	sources = append(sources, yx)

	// 2. Dida365
	dida := domain.SourceStatus{ID: "dida365", Name: "滴答清单", Endpoint: didaURL}
	if didaURL == "" {
		dida.Reason = "未检测到滴答清单 MCP 配置"
	} else if strings.TrimSpace(cfg.DidaToken) == "" && strings.TrimSpace(cfg.DidaMCPHeaders) == "" && strings.HasPrefix(didaURL, "https://mcp.dida365.com") {
		dida.Ready = false
		dida.Reason = "需要授权登录：请在「设置 → 滴答清单」点击一键浏览器授权或填入令牌"
		dida.Detail = "已识别远程端点 https://mcp.dida365.com，待完成 OAuth 授权或配置令牌"
	} else if err := p.pingMCP(ctx, didaURL, cfg.DidaToken, cfg.DidaMCPHeaders); err != nil {
		dida.Reason = fmt.Sprintf("连接未就绪：%v", err)
		dida.LastError = err.Error()
	} else {
		dida.Ready = true
		dida.Detail = "滴答清单 MCP 连通正常"
	}
	sources = append(sources, dida)

	// 3. DingTalk pipeline health (native StarHelm dws listener | legacy T3 Code | optional direct MCP)
	var jobs []domain.DingTalkJobHealth
	dt := domain.SourceStatus{ID: "dingtalk_t3", Name: "钉钉消息直收"}
	if cfg.DingTalkMode == "" || cfg.DingTalkMode == "native_dws" {
		dwsName := "dws"
		if runtime.GOOS == "windows" {
			dwsName = "dws.exe"
		}
		dwsBin := ""
		customPath := strings.TrimSpace(cfg.DWSPath)
		if customPath != "" {
			if st, sErr := os.Stat(customPath); sErr == nil && !st.IsDir() {
				dwsBin = customPath
			}
		} else {
			var cands []string
			if exe, e := os.Executable(); e == nil && exe != "" {
				dir := filepath.Dir(exe)
				cands = append(cands, filepath.Join(dir, "tools", dwsName), filepath.Join(dir, dwsName))
			}
			if runtime.GOOS == "windows" {
				if local := os.Getenv("LOCALAPPDATA"); local != "" {
					cands = append(cands, filepath.Join(local, "StarHelm", "bin", "dws.exe"))
				}
			}
			if p, err := exec.LookPath("dws"); err == nil && p != "" {
				cands = append(cands, p)
			}
			if home, _ := os.UserHomeDir(); home != "" {
				if runtime.GOOS == "darwin" {
					cands = append(cands, filepath.Join(home, "Library", "Application Support", "StarHelm", "bin", "dws"))
				}
				cands = append(cands, filepath.Join(home, ".local", "bin", dwsName), filepath.Join(home, "bin", dwsName))
				if runtime.GOOS == "windows" {
					cands = append(cands, filepath.Join(home, ".local", "bin", "dws.EXE"))
				}
			}
			for _, c := range cands {
				if st, sErr := os.Stat(c); sErr == nil && !st.IsDir() {
					dwsBin = c
					break
				}
			}
		}
		if dwsBin == "" {
			dt.Ready = false
			if customPath != "" {
				dt.Reason = "配置的 dws 路径无效或文件不存在：" + customPath
			} else {
				dt.Reason = "未检测到 dws 组件（可在「设置 → 钉钉」一键下载安装）"
			}
		} else {
			dt.Ready = true
			dt.Endpoint = dwsBin
			dt.Detail = "星舵内置 dws 实时监听 + 智能体判定已就绪"
		}
	} else if cfg.DingTalkMode == "mcp" && strings.TrimSpace(cfg.DingTalkMCPEndpoint) != "" {
		dt.Name = "钉钉 MCP 直连"
		dt.Endpoint = strings.TrimSpace(cfg.DingTalkMCPEndpoint)
		if pErr := p.pingMCP(ctx, dt.Endpoint, cfg.DingTalkToken, ""); pErr != nil {
			dt.Ready = false
			dt.Reason = fmt.Sprintf("钉钉 MCP 未就绪：%v", pErr)
			dt.LastError = pErr.Error()
		} else {
			dt.Ready = true
			dt.Detail = "直连钉钉 MCP 连通正常"
		}
	} else {
		dt.Name = "钉钉→滴答（T3）"
		var err error
		jobs, err = ReadT3DingTalkHealth(cfg.T3DBPath)
		if err != nil {
			dt.Ready = false
			dt.Reason = fmt.Sprintf("未读取到 T3 Code 定时任务库：%v", err)
		} else if len(jobs) == 0 {
			dt.Ready = false
			dt.Reason = "T3 Code 中未发现定时同步任务"
		} else {
			allOK := true
			totalRuns := 0
			for _, j := range jobs {
				totalRuns += j.RunCount
				if !j.Enabled || (j.LastRunStatus != "" && j.LastRunStatus != "succeeded") {
					allOK = false
				}
			}
			dt.Ready = allOK
			dt.ItemCount = len(jobs)
			dt.Detail = fmt.Sprintf("已复用 %d 条 T3 定时任务（累计成功 %d 次）", len(jobs), totalRuns)
			if !allOK {
				dt.Reason = "部分定时任务未启用或最近一次执行异常"
			}
		}
	}
	sources = append(sources, dt)

	return sources, jobs
}

func (p *Prober) pingMCP(ctx context.Context, endpoint, bearer, extraHeaders string) error {
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"starhelm-probe","version":"1.0.0"}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if raw := strings.TrimSpace(extraHeaders); raw != "" {
		var hdrMap map[string]string
		if json.Unmarshal([]byte(raw), &hdrMap) == nil {
			for k, v := range hdrMap {
				if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
					req.Header.Set(strings.TrimSpace(k), strings.TrimSpace(v))
				}
			}
		} else {
			for _, ln := range strings.Split(raw, "\n") {
				if idx := strings.IndexByte(ln, ':'); idx > 0 {
					k := strings.TrimSpace(ln[:idx])
					v := strings.TrimSpace(ln[idx+1:])
					if k != "" && v != "" {
						req.Header.Set(k, v)
					}
				}
			}
		}
	}
	if bearer != "" && req.Header.Get("Authorization") == "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

// DiscoverLocalMCPEndpoints inspects local ~/.gemini/config/mcp_config.json and ~/.claude.json for Dida365 & Magpie endpoints.
func DiscoverLocalMCPEndpoints() (didaURL, yunxiaoURL string) {
	home, _ := os.UserHomeDir()
	if home == "" {
		return "", ""
	}
	candidates := []string{
		filepath.Join(home, ".gemini", "config", "mcp_config.json"),
		filepath.Join(home, ".claude.json"),
	}
	for _, f := range candidates {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var raw map[string]any
		if err := json.Unmarshal(b, &raw); err != nil {
			continue
		}
		servers, _ := raw["mcpServers"].(map[string]any)
		if servers == nil {
			continue
		}
		if didaURL == "" {
			if sv, ok := servers["dida365"].(map[string]any); ok {
				if u, ok := sv["url"].(string); ok && u != "" {
					didaURL = u
				}
			}
		}
		if yunxiaoURL == "" {
			if sv, ok := servers["magpie"].(map[string]any); ok {
				if u, ok := sv["url"].(string); ok && u != "" {
					yunxiaoURL = u
				}
			}
		}
	}
	return didaURL, yunxiaoURL
}

// DiscoverRepos scans common workspace directories (depth 1) for local git repositories (§4.3).
func DiscoverRepos(roots []string) []domain.RepoEntry {
	seen := map[string]bool{}
	var out []domain.RepoEntry
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			full := filepath.Join(root, e.Name())
			key := strings.ToLower(filepath.Clean(full))
			if seen[key] {
				continue
			}
			if _, err := os.Stat(filepath.Join(full, ".git")); err == nil {
				seen[key] = true
				out = append(out, domain.RepoEntry{
					Name:  e.Name(),
					Path:  filepath.ToSlash(full),
					IsGit: true,
				})
			}
		}
	}
	return out
}

func resolveExecutable(candidates []string) string {
	for _, c := range candidates {
		if filepath.IsAbs(c) {
			if _, err := os.Stat(c); err == nil {
				return c
			}
			continue
		}
		if p, err := exec.LookPath(c); err == nil {
			return p
		}
	}
	return ""
}

func runHiddenCmd(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	hideWindow(cmd)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func runHiddenStdout(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	hideWindow(cmd)
	out, err := cmd.Output()
	return string(out), err
}

func firstLine(s string) string {
	for _, ln := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(ln); t != "" {
			return t
		}
	}
	return ""
}
