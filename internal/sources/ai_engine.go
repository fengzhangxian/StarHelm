package sources

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/sysutil"
)

// IsLocalEndpointURL reports whether rawURL points to a loopback/local endpoint that may not require an API key.
func IsLocalEndpointURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || h == "0.0.0.0"
}

func isLocalEndpointURL(rawURL string) bool {
	return IsLocalEndpointURL(rawURL)
}

// HelperAIOptions configures a lightweight single-turn AI helper call (DingTalk triage, reply polish, release extract, etc.).
type HelperAIOptions struct {
	PreferredEngine    string
	StrictEngine       bool // when true with a specific PreferredEngine (not "" / "auto"), only try that engine and fail directly if unavailable/errored
	SystemPrompt       string
	UserPrompt         string
	Temperature        float64
	Timeout            time.Duration
	BackgroundBudget   bool     // when true, enforces allowBackgroundCLICall() for local CLI engines (custom HTTP APIs exempt)
	WorkDir            string   // optional working directory for read-only codebase inspection
	AllowReadOnlyTools bool     // when true, allows read-only Read/Grep/Glob inspection on local CLI engines
	AddDirs            []string // optional extra read-only directories (e.g. task attachments) for Claude --add-dir
	Effort             string   // optional CLI reasoning effort ("low" | "medium" | "high")
}

// RunUnifiedHelperAI dispatches a lightweight AI helper prompt to ANY configured StarHelm station:
// Custom Agents (OpenAI/Anthropic HTTP), legacy custom API, Claude Code, Codex, Cursor, DeepSeek Harness, or Antigravity.
// Honors the user's preferred station first and gracefully falls back to other ready stations on error/timeout.
func RunUnifiedHelperAI(ctx context.Context, cfg domain.AppSettings, stations []domain.StationProbe, opts HelperAIOptions) (string, string, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 50 * time.Second
	}

	cliBudgetChecked := false
	cliBudgetAllowed := true
	checkCLIBudget := func() bool {
		if !opts.BackgroundBudget {
			return true
		}
		if !cliBudgetChecked {
			cliBudgetChecked = true
			cliBudgetAllowed = allowBackgroundCLICall()
		}
		return cliBudgetAllowed
	}

	probeByID := make(map[domain.StationID]domain.StationProbe, len(stations))
	for _, st := range stations {
		probeByID[st.ID] = st
	}

	type aiCandidate struct {
		key  string
		name string
		run  func(context.Context) (string, error)
	}

	var candidates []aiCandidate

	// 0. Zero-dependency Cloud AI Assistant (explicit CloudAI* or Polish fallback via EffectiveCloudAgentConfig)
	// Avoid adding both "cloud_ai" and legacy "api" pointing to the exact same PolishBaseURL so fallback never burns 2x timeout on the same endpoint.
	hasExplicitCloud := strings.TrimSpace(cfg.CloudAIBaseURL) != ""
	hasLegacyPolish := strings.TrimSpace(cfg.PolishBaseURL) != "" && (strings.TrimSpace(cfg.PolishAPIKey) != "" || IsLocalEndpointURL(cfg.PolishBaseURL))
	preferLegacyAPI := strings.EqualFold(strings.TrimSpace(opts.PreferredEngine), "api")
	cloudAddedViaPolish := false
	if hasExplicitCloud || (hasLegacyPolish && !preferLegacyAPI) {
		if ca, ready := cfg.EffectiveCloudAgentConfig(); ready {
			caCopy := ca
			if !hasExplicitCloud {
				cloudAddedViaPolish = true
			}
			candidates = append(candidates, aiCandidate{
				key:  string(domain.StationCloudAI),
				name: "AI 助手（云端 · " + caCopy.Model + "）",
				run: func(cCtx context.Context) (string, error) {
					return agents.RunCustomAgentSingleTurn(cCtx, caCopy, opts.SystemPrompt, opts.UserPrompt, opts.Temperature)
				},
			})
		}
	}

	// 1. Legacy custom polish API (only when distinct from CloudAI or explicitly preferred as "api")
	if hasLegacyPolish && !cloudAddedViaPolish {
		candidates = append(candidates, aiCandidate{
			key:  "api",
			name: "自定义 API (" + firstNonEmptyStr(strings.TrimSpace(cfg.PolishModel), "gpt-4o-mini") + ")",
			run: func(cCtx context.Context) (string, error) {
				out, _, err := callOpenAICompatChat(cCtx, cfg, opts.SystemPrompt, opts.UserPrompt, opts.Temperature)
				return out, err
			},
		})
	}

	// 2. Enabled Custom Agent stations (direct HTTP OpenAI/Anthropic calls — fastest, no CLI boot overhead!)
	for _, ca := range cfg.CustomAgents {
		if !ca.Enabled || strings.TrimSpace(ca.BaseURL) == "" || strings.TrimSpace(ca.Model) == "" {
			continue
		}
		if strings.TrimSpace(ca.APIKey) == "" && !isLocalEndpointURL(ca.BaseURL) {
			continue
		}
		caCopy := ca
		stID := string(domain.StationIDForCustomAgent(caCopy.ID))
		label := strings.TrimSpace(caCopy.Name)
		if label == "" {
			label = caCopy.Model
		}
		candidates = append(candidates, aiCandidate{
			key:  stID,
			name: label + " (" + caCopy.Model + ")",
			run: func(cCtx context.Context) (string, error) {
				return agents.RunCustomAgentSingleTurn(cCtx, caCopy, opts.SystemPrompt, opts.UserPrompt, opts.Temperature)
			},
		})
	}

	// Combined prompt for CLI engines that take a single prompt payload
	combinedPrompt := opts.UserPrompt
	if sp := strings.TrimSpace(opts.SystemPrompt); sp != "" && !strings.Contains(opts.UserPrompt, sp) {
		combinedPrompt = sp + "\n\n" + opts.UserPrompt
	}

	// 3. Built-in CLI stations (Claude Code, Codex, Cursor, DeepSeek Harness, Antigravity)
	if st, ok := probeByID[domain.StationClaude]; ok && st.Ready && strings.TrimSpace(st.EffectivePath) != "" {
		path := st.EffectivePath
		candidates = append(candidates, aiCandidate{
			key:  string(domain.StationClaude),
			name: "Claude Code",
			run: func(cCtx context.Context) (string, error) {
				if !checkCLIBudget() {
					return "", errors.New("后台自动调用频控已触发")
				}
				return runClaudeHeadlessPromptWithOptions(cCtx, path, combinedPrompt, opts)
			},
		})
	}

	codexPath := ""
	if st, ok := probeByID[domain.StationCodex]; ok {
		if st.Ready && strings.TrimSpace(st.EffectivePath) != "" {
			codexPath = st.EffectivePath
		}
	} else if p, err := exec.LookPath("codex"); err == nil && p != "" {
		codexPath = p
	}
	if codexPath != "" {
		path := codexPath
		candidates = append(candidates, aiCandidate{
			key:  string(domain.StationCodex),
			name: "Codex",
			run: func(cCtx context.Context) (string, error) {
				if !checkCLIBudget() {
					return "", errors.New("后台自动调用频控已触发")
				}
				workDir := opts.WorkDir
				if strings.TrimSpace(workDir) == "" && opts.AllowReadOnlyTools && len(opts.AddDirs) > 0 {
					workDir = opts.AddDirs[0]
				}
				return runCodexHeadlessPromptWithDir(cCtx, path, combinedPrompt, workDir)
			},
		})
	}

	if st, ok := probeByID[domain.StationCursor]; ok && st.Ready && strings.TrimSpace(st.EffectivePath) != "" {
		path := st.EffectivePath
		candidates = append(candidates, aiCandidate{
			key:  string(domain.StationCursor),
			name: "Cursor",
			run: func(cCtx context.Context) (string, error) {
				if !checkCLIBudget() {
					return "", errors.New("后台自动调用频控已触发")
				}
				return runCursorHeadlessPrompt(cCtx, path, combinedPrompt)
			},
		})
	}

	if st, ok := probeByID[domain.StationDeepSeekHarness]; ok && st.Ready && strings.TrimSpace(st.EffectivePath) != "" {
		path := st.EffectivePath
		ov := cfg.StationOverrides[domain.StationDeepSeekHarness]
		candidates = append(candidates, aiCandidate{
			key:  string(domain.StationDeepSeekHarness),
			name: "DeepSeek Harness",
			run: func(cCtx context.Context) (string, error) {
				if !checkCLIBudget() {
					return "", errors.New("后台自动调用频控已触发")
				}
				return runDeepSeekHarnessPrompt(cCtx, path, ov, combinedPrompt)
			},
		})
	}

	if st, ok := probeByID[domain.StationAgy]; ok && st.Ready && strings.TrimSpace(st.EffectivePath) != "" {
		path := st.EffectivePath
		candidates = append(candidates, aiCandidate{
			key:  string(domain.StationAgy),
			name: "Antigravity",
			run: func(cCtx context.Context) (string, error) {
				if !checkCLIBudget() {
					return "", errors.New("后台自动调用频控已触发")
				}
				return runOfficialAgyPrompt(cCtx, path, combinedPrompt)
			},
		})
	}

	// When AllowReadOnlyTools is requested (code/image grounding), prefer local CLI engines (Claude/Codex)
	// before pure-text HTTP APIs that cannot inspect local files or screenshots.
	if opts.AllowReadOnlyTools && len(candidates) > 1 {
		var toolCapable, textOnly []aiCandidate
		for _, c := range candidates {
			if c.key == string(domain.StationClaude) || c.key == string(domain.StationCodex) || c.key == string(domain.StationCursor) {
				toolCapable = append(toolCapable, c)
			} else {
				textOnly = append(textOnly, c)
			}
		}
		if len(toolCapable) > 0 {
			candidates = append(toolCapable, textOnly...)
		}
	}

	// Reorder so preferred engine is tried first; in StrictEngine mode, only run the chosen engine
	pref := strings.TrimSpace(opts.PreferredEngine)
	if pref != "" && !strings.EqualFold(pref, "auto") {
		matched := make([]aiCandidate, 0, 1)
		others := make([]aiCandidate, 0, len(candidates))
		for _, c := range candidates {
			if strings.EqualFold(c.key, pref) {
				matched = append(matched, c)
			} else {
				others = append(others, c)
			}
		}
		if opts.StrictEngine {
			if len(matched) == 0 {
				return "", "", fmt.Errorf("指定的 AI 引擎「%s」当前未就绪或未配置", pref)
			}
			candidates = matched
		} else {
			candidates = append(matched, others...)
		}
	}

	if len(candidates) == 0 {
		return "", "", errors.New("本机暂无可用的 AI 智能体或自定义模型")
	}

	var errs []string
	for _, cand := range candidates {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		cCtx, cancel := context.WithTimeout(ctx, timeout)
		out, err := cand.run(cCtx)
		timedOut := ctx.Err() == nil && cCtx.Err() == context.DeadlineExceeded
		cancel()
		if err == nil && strings.TrimSpace(out) != "" {
			return strings.TrimSpace(out), cand.name, nil
		}
		if timedOut {
			errs = append(errs, fmt.Sprintf("%s 超时(>%ds)", cand.name, int(timeout.Seconds())))
		} else if err != nil {
			detail := strings.TrimSpace(err.Error())
			if runes := []rune(detail); len(runes) > 90 {
				detail = string(runes[:90]) + "…"
			}
			errs = append(errs, fmt.Sprintf("%s 失败(%s)", cand.name, detail))
		} else {
			errs = append(errs, fmt.Sprintf("%s 未返回有效内容", cand.name))
		}
	}
	if len(errs) > 0 {
		return "", "", errors.New(strings.Join(errs, "，"))
	}
	return "", "", errors.New("所有候选 AI 引擎均未返回有效内容")
}

func runCodexHeadlessPrompt(ctx context.Context, codexPath, prompt string) (string, error) {
	return runCodexHeadlessPromptWithDir(ctx, codexPath, prompt, "")
}

func runCodexHeadlessPromptWithDir(ctx context.Context, codexPath, prompt, workDir string) (string, error) {
	// --ephemeral ensures helper calls never pollute the user's ~/.codex/sessions/ desktop history
	cmd := exec.CommandContext(ctx, codexPath, "exec", "--skip-git-repo-check", "--ephemeral", "-s", "read-only", "-")
	if wd := strings.TrimSpace(workDir); wd != "" {
		if fi, err := os.Stat(wd); err == nil && fi.IsDir() {
			cmd.Dir = wd
		}
	}
	cmd.Stdin = strings.NewReader(prompt)
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	sysutil.ConfigureCmdLifecycle(cmd)
	out, err := cmd.Output()
	if err == nil && strings.TrimSpace(string(out)) != "" {
		return strings.TrimSpace(string(out)), nil
	}
	// Fallback ONLY when an older Codex CLI rejects --ephemeral, keeping -s read-only intact
	errLow := strings.ToLower(stderrBuf.String())
	if err != nil && ctx.Err() == nil && (strings.Contains(errLow, "ephemeral") || strings.Contains(errLow, "unexpected argument") || strings.Contains(errLow, "unknown option")) {
		cmd2 := exec.CommandContext(ctx, codexPath, "exec", "--skip-git-repo-check", "-s", "read-only", "-")
		if cmd.Dir != "" {
			cmd2.Dir = cmd.Dir
		}
		cmd2.Stdin = strings.NewReader(prompt)
		sysutil.ConfigureCmdLifecycle(cmd2)
		out2, err2 := cmd2.Output()
		if err2 == nil && strings.TrimSpace(string(out2)) != "" {
			return strings.TrimSpace(string(out2)), nil
		}
		if err2 != nil {
			return "", err2
		}
	}
	return strings.TrimSpace(string(out)), err
}

func runCursorHeadlessPrompt(ctx context.Context, cursorPath, prompt string) (string, error) {
	cmd := agents.BuildCursorCommand(ctx, cursorPath, "-p", "--output-format", "text", "--mode", "ask")
	cmd.Stdin = strings.NewReader(prompt)
	sysutil.ConfigureCmdLifecycle(cmd)
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

func runDeepSeekHarnessPrompt(ctx context.Context, dshPath string, ov domain.StationOverride, prompt string) (string, error) {
	args := []string{"--profile", "headless"}
	if m := strings.TrimSpace(ov.DefaultModel); m != "" {
		args = append(args, "--model", m)
	}
	cmd := exec.CommandContext(ctx, dshPath, args...)
	env := os.Environ()
	if k := strings.TrimSpace(ov.APIKey); k != "" {
		env = append(env, "DEEPSEEK_API_KEY="+k)
	}
	if b := strings.TrimSpace(ov.BaseURL); b != "" {
		env = append(env, "DEEPSEEK_BASE_URL="+b)
	}
	if m := strings.TrimSpace(ov.DefaultModel); m != "" {
		env = append(env, "DEEPSEEK_MODEL="+m)
	}
	cmd.Env = env
	cmd.Stdin = strings.NewReader(prompt)
	sysutil.ConfigureCmdLifecycle(cmd)
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}
