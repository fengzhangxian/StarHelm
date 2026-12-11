package sources

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"runtime"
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
	SubAgent           string   // optional sub-agent for host stations ("orca" | "t3code"), e.g. "claude", "codex", "antigravity", "cursor"
	StrictEngine       bool     // when true with a specific PreferredEngine (not "" / "auto"), only try that engine and fail directly if unavailable/errored
	Model              string   // optional model override for the chosen station
	SystemPrompt       string
	UserPrompt         string
	Temperature        float64
	Timeout            time.Duration
	BackgroundBudget   bool     // when true, enforces allowBackgroundCLICall() for local CLI engines (custom HTTP APIs exempt)
	WorkDir            string   // optional working directory for read-only codebase inspection
	AllowReadOnlyTools bool     // when true, allows read-only Read/Grep/Glob inspection on local CLI engines
	AddDirs            []string // optional extra read-only directories (e.g. task attachments or extra repos)
	ImagePaths         []string // optional local image files attached directly to engines that support native image flags (e.g. Codex -i)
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
			if m := strings.TrimSpace(opts.Model); m != "" {
				caCopy.Model = m
			}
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
		cfgCopy := cfg
		if m := strings.TrimSpace(opts.Model); m != "" {
			cfgCopy.PolishModel = m
		}
		candidates = append(candidates, aiCandidate{
			key:  "api",
			name: "自定义 API (" + firstNonEmptyStr(strings.TrimSpace(cfgCopy.PolishModel), "gpt-4o-mini") + ")",
			run: func(cCtx context.Context) (string, error) {
				out, _, err := callOpenAICompatChat(cCtx, cfgCopy, opts.SystemPrompt, opts.UserPrompt, opts.Temperature)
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
		if m := strings.TrimSpace(opts.Model); m != "" {
			caCopy.Model = m
		}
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
	modelLabel := func(base, override string) string {
		if m := strings.TrimSpace(override); m != "" {
			return base + " · " + m
		}
		return base
	}

	// 3. Built-in CLI stations (Claude Code, Codex, Cursor, DeepSeek Harness, Antigravity)
	if st, ok := probeByID[domain.StationClaude]; ok && st.Ready && strings.TrimSpace(st.EffectivePath) != "" {
		path := st.EffectivePath
		candidates = append(candidates, aiCandidate{
			key:  string(domain.StationClaude),
			name: modelLabel("Claude Code", opts.Model),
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
			name: modelLabel("Codex", opts.Model),
			run: func(cCtx context.Context) (string, error) {
				if !checkCLIBudget() {
					return "", errors.New("后台自动调用频控已触发")
				}
				return runCodexHeadlessPromptWithOptions(cCtx, path, combinedPrompt, opts)
			},
		})
	}

	if st, ok := probeByID[domain.StationCursor]; ok && st.Ready && strings.TrimSpace(st.EffectivePath) != "" {
		path := st.EffectivePath
		candidates = append(candidates, aiCandidate{
			key:  string(domain.StationCursor),
			name: modelLabel("Cursor", opts.Model),
			run: func(cCtx context.Context) (string, error) {
				if !checkCLIBudget() {
					return "", errors.New("后台自动调用频控已触发")
				}
				return runCursorHeadlessPromptWithOptions(cCtx, path, combinedPrompt, opts)
			},
		})
	}

	if st, ok := probeByID[domain.StationDeepSeekHarness]; ok && st.Ready && strings.TrimSpace(st.EffectivePath) != "" {
		path := st.EffectivePath
		ov := cfg.StationOverrides[domain.StationDeepSeekHarness]
		if m := strings.TrimSpace(opts.Model); m != "" {
			ov.DefaultModel = m
		}
		candidates = append(candidates, aiCandidate{
			key:  string(domain.StationDeepSeekHarness),
			name: modelLabel("DeepSeek Harness", ov.DefaultModel),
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
			name: modelLabel("Antigravity", opts.Model),
			run: func(cCtx context.Context) (string, error) {
				if !checkCLIBudget() {
					return "", errors.New("后台自动调用频控已触发")
				}
				return runOfficialAgyPromptWithOptions(cCtx, path, combinedPrompt, opts)
			},
		})
	}

	// Host multi-agent stations (Orca / T3 Code): resolve the selected (or default) underlying sub-agent CLI
	// and execute ephemerally in read-only mode so desktop Orca tabs / T3 threads stay clean.
	resolveHostSubAgent := func(hostID domain.StationID, st domain.StationProbe) (subKind string, subDisplay string, runner func(context.Context) (string, error)) {
		normKind := func(raw string) string {
			switch strings.ToLower(strings.TrimSpace(raw)) {
			case "claude", "claudeagent", "claude-code", "claude_code":
				return "claude"
			case "codex":
				return "codex"
			case "antigravity", "agy":
				return "agy"
			case "cursor":
				return "cursor"
			default:
				return ""
			}
		}
		tryKind := func(kind string) (string, string, func(context.Context) (string, error)) {
			switch kind {
			case "claude":
				if cs, ok := probeByID[domain.StationClaude]; ok && cs.Ready && strings.TrimSpace(cs.EffectivePath) != "" {
					p := cs.EffectivePath
					return "claude", "Claude Code", func(cCtx context.Context) (string, error) {
						return runClaudeHeadlessPromptWithOptions(cCtx, p, combinedPrompt, opts)
					}
				}
			case "codex":
				if codexPath != "" {
					p := codexPath
					return "codex", "Codex", func(cCtx context.Context) (string, error) {
						return runCodexHeadlessPromptWithOptions(cCtx, p, combinedPrompt, opts)
					}
				}
			case "agy":
				if as, ok := probeByID[domain.StationAgy]; ok && as.Ready && strings.TrimSpace(as.EffectivePath) != "" {
					p := as.EffectivePath
					return "agy", "Antigravity", func(cCtx context.Context) (string, error) {
						return runOfficialAgyPromptWithOptions(cCtx, p, combinedPrompt, opts)
					}
				}
			case "cursor":
				if rs, ok := probeByID[domain.StationCursor]; ok && rs.Ready && strings.TrimSpace(rs.EffectivePath) != "" {
					p := rs.EffectivePath
					return "cursor", "Cursor", func(cCtx context.Context) (string, error) {
						return runCursorHeadlessPromptWithOptions(cCtx, p, combinedPrompt, opts)
					}
				}
			}
			return "", "", nil
		}

		// Resolve a raw sub-agent ID/driver (including custom aliases like T3 Code's "magpie" whose Driver is "claudeAgent").
		resolveSubID := func(raw string) string {
			clean := strings.TrimSpace(raw)
			if clean == "" {
				return ""
			}
			for _, sa := range st.SubAgents {
				if strings.EqualFold(strings.TrimSpace(sa.ID), clean) || strings.EqualFold(strings.TrimSpace(sa.Name), clean) {
					if k := normKind(firstNonEmptyStr(sa.Driver, sa.ID)); k != "" {
						return k
					}
				}
			}
			return normKind(clean)
		}

		// 1. Explicit SubAgent choice from caller
		if want := resolveSubID(opts.SubAgent); want != "" {
			if k, d, fn := tryKind(want); fn != nil {
				return k, d, fn
			}
		}
		// 2. Configured station override DefaultSubAgent
		if ov, ok := cfg.StationOverrides[hostID]; ok {
			if want := resolveSubID(ov.DefaultSubAgent); want != "" {
				if k, d, fn := tryKind(want); fn != nil {
					return k, d, fn
				}
			}
		}
		// 3. Probed host default SubAgent
		for _, sa := range st.SubAgents {
			if sa.Default {
				if want := normKind(firstNonEmptyStr(sa.Driver, sa.ID)); want != "" {
					if k, d, fn := tryKind(want); fn != nil {
						return k, d, fn
					}
				}
			}
		}
		// 4. First ready underlying agent
		for _, k := range []string{"claude", "codex", "agy", "cursor"} {
			if rk, d, fn := tryKind(k); fn != nil {
				return rk, d, fn
			}
		}
		return "", "", nil
	}

	for _, hostSpec := range []struct {
		id    domain.StationID
		label string
	}{
		{domain.StationOrca, "Orca"},
		{domain.StationT3Code, "T3 Code"},
	} {
		if st, ok := probeByID[hostSpec.id]; ok && st.Ready {
			_, subDisplay, subRun := resolveHostSubAgent(hostSpec.id, st)
			if subRun != nil {
				baseName := hostSpec.label + " (" + subDisplay + ")"
				fn := subRun
				candidates = append(candidates, aiCandidate{
					key:  string(hostSpec.id),
					name: modelLabel(baseName, opts.Model),
					run: func(cCtx context.Context) (string, error) {
						if !checkCLIBudget() {
							return "", errors.New("后台自动调用频控已触发")
						}
						return fn(cCtx)
					},
				})
			}
		}
	}

	// When AllowReadOnlyTools is requested (code/image grounding), prefer local CLI engines (Claude/Codex/Agy/Cursor/Orca/T3Code)
	// before pure-text HTTP APIs that cannot inspect local files or screenshots.
	if opts.AllowReadOnlyTools && len(candidates) > 1 {
		var toolCapable, textOnly []aiCandidate
		for _, c := range candidates {
			if c.key == string(domain.StationClaude) || c.key == string(domain.StationCodex) || c.key == string(domain.StationCursor) || c.key == string(domain.StationAgy) || c.key == string(domain.StationOrca) || c.key == string(domain.StationT3Code) {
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
	return runCodexHeadlessPromptWithOptions(ctx, codexPath, prompt, HelperAIOptions{})
}

func runCodexHeadlessPromptWithDir(ctx context.Context, codexPath, prompt, workDir string) (string, error) {
	return runCodexHeadlessPromptWithOptions(ctx, codexPath, prompt, HelperAIOptions{WorkDir: workDir})
}

// codexSandboxSafeEnv strips Microsoft\WindowsApps from PATH on Windows so Codex's restricted-token
// read-only sandbox (CreateProcessAsUserW) uses System32 powershell.exe/cmd.exe instead of failing with
// Error 5 (Access Denied) on Microsoft Store AppExecutionAlias pwsh.exe.
func codexSandboxSafeEnv() []string {
	env := os.Environ()
	if runtime.GOOS != "windows" {
		return env
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 || !strings.EqualFold(kv[:eq], "PATH") {
			out = append(out, kv)
			continue
		}
		parts := strings.Split(kv[eq+1:], ";")
		kept := make([]string, 0, len(parts))
		for _, p := range parts {
			low := strings.ToLower(strings.TrimSpace(p))
			if low == "" || strings.Contains(low, `microsoft\windowsapps`) {
				continue
			}
			kept = append(kept, p)
		}
		out = append(out, kv[:eq+1]+strings.Join(kept, ";"))
	}
	return out
}

func buildCodexHeadlessArgs(opts HelperAIOptions, legacy bool) ([]string, string) {
	args := []string{"exec", "--skip-git-repo-check"}
	if !legacy {
		args = append(args, "--ephemeral")
	}
	// Non-interactive `codex exec` has no human client to approve requests: force approval_policy="never"
	// so read-only shell commands never hit "Rejected(approval request failed)".
	args = append(args, "-s", "read-only", "-c", `approval_policy="never"`)
	if !legacy {
		args = append(args, "-c", "features.hooks=false")
	}
	if m := strings.TrimSpace(opts.Model); m != "" {
		args = append(args, "-m", m)
	}
	if ef := strings.ToLower(strings.TrimSpace(opts.Effort)); ef == "low" || ef == "medium" || ef == "high" {
		args = append(args, "-c", fmt.Sprintf(`model_reasoning_effort=%q`, ef))
	}
	workDir := strings.TrimSpace(opts.WorkDir)
	if workDir == "" && opts.AllowReadOnlyTools && len(opts.AddDirs) > 0 {
		workDir = strings.TrimSpace(opts.AddDirs[0])
	}
	validWorkDir := ""
	if workDir != "" {
		if fi, err := os.Stat(workDir); err == nil && fi.IsDir() {
			validWorkDir = workDir
			args = append(args, "-C", validWorkDir)
		}
	}
	if opts.AllowReadOnlyTools && len(opts.AddDirs) > 0 {
		seenDir := map[string]bool{}
		if validWorkDir != "" {
			seenDir[strings.ToLower(validWorkDir)] = true
		}
		for _, d := range opts.AddDirs {
			d = strings.TrimSpace(d)
			if d == "" || seenDir[strings.ToLower(d)] {
				continue
			}
			if fi, err := os.Stat(d); err == nil && fi.IsDir() {
				seenDir[strings.ToLower(d)] = true
				args = append(args, "--add-dir", d)
			}
		}
	}
	if len(opts.ImagePaths) > 0 {
		seenImg := map[string]bool{}
		imgCount := 0
		for _, p := range opts.ImagePaths {
			p = strings.TrimSpace(p)
			if p == "" || seenImg[strings.ToLower(p)] {
				continue
			}
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				seenImg[strings.ToLower(p)] = true
				args = append(args, "-i", p)
				imgCount++
				if imgCount >= 6 {
					break
				}
			}
		}
	}
	args = append(args, "-")
	return args, validWorkDir
}

func runCodexHeadlessPromptWithOptions(ctx context.Context, codexPath, prompt string, opts HelperAIOptions) (string, error) {
	args, validWorkDir := buildCodexHeadlessArgs(opts, false)
	cmd := exec.CommandContext(ctx, codexPath, args...)
	if validWorkDir != "" {
		cmd.Dir = validWorkDir
	}
	cmd.Env = codexSandboxSafeEnv()
	cmd.Stdin = strings.NewReader(prompt)
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	sysutil.ConfigureCmdLifecycle(cmd)
	out, err := cmd.Output()
	if err == nil && strings.TrimSpace(string(out)) != "" {
		return strings.TrimSpace(string(out)), nil
	}
	// Fallback ONLY when an older Codex CLI rejects --ephemeral or newer -c keys, keeping -s read-only & approval_policy="never" intact.
	errLow := strings.ToLower(stderrBuf.String())
	if err != nil && ctx.Err() == nil && (strings.Contains(errLow, "ephemeral") || strings.Contains(errLow, "unexpected argument") || strings.Contains(errLow, "unknown option") || strings.Contains(errLow, "unknown field")) {
		legacyArgs, _ := buildCodexHeadlessArgs(opts, true)
		cmd2 := exec.CommandContext(ctx, codexPath, legacyArgs...)
		if validWorkDir != "" {
			cmd2.Dir = validWorkDir
		}
		cmd2.Env = cmd.Env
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
	if err != nil {
		if msg := extractConciseCLIError(stderrBuf.String()); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func extractConciseCLIError(stderr string) string {
	lines := strings.Split(strings.ReplaceAll(stderr, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		ln := strings.TrimSpace(lines[i])
		if ln == "" {
			continue
		}
		low := strings.ToLower(ln)
		if strings.Contains(low, "error") || strings.Contains(low, "failed") || strings.Contains(low, "denied") || strings.Contains(low, "auth") || strings.Contains(low, "invalid") || strings.Contains(low, "rejected") {
			return ln
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if ln := strings.TrimSpace(lines[i]); ln != "" {
			return ln
		}
	}
	return ""
}

func runCursorHeadlessPrompt(ctx context.Context, cursorPath, prompt string) (string, error) {
	return runCursorHeadlessPromptWithOptions(ctx, cursorPath, prompt, HelperAIOptions{})
}

func runCursorHeadlessPromptWithOptions(ctx context.Context, cursorPath, prompt string, opts HelperAIOptions) (string, error) {
	args := []string{"-p", "--output-format", "text", "--mode", "ask"}
	if m := strings.TrimSpace(opts.Model); m != "" {
		args = append(args, "--model", m)
	}
	wd := strings.TrimSpace(opts.WorkDir)
	if wd == "" && opts.AllowReadOnlyTools && len(opts.AddDirs) > 0 {
		wd = strings.TrimSpace(opts.AddDirs[0])
	}
	validWorkDir := ""
	if wd != "" {
		if fi, err := os.Stat(wd); err == nil && fi.IsDir() {
			validWorkDir = wd
			args = append(args, "--workspace", validWorkDir)
		}
	}
	if opts.AllowReadOnlyTools && len(opts.AddDirs) > 0 {
		seenDir := map[string]bool{}
		if validWorkDir != "" {
			seenDir[strings.ToLower(validWorkDir)] = true
		}
		for _, d := range opts.AddDirs {
			d = strings.TrimSpace(d)
			if d == "" || seenDir[strings.ToLower(d)] {
				continue
			}
			if fi, err := os.Stat(d); err == nil && fi.IsDir() {
				seenDir[strings.ToLower(d)] = true
				args = append(args, "--add-dir", d)
			}
		}
	}
	cmd := agents.BuildCursorCommand(ctx, cursorPath, args...)
	if validWorkDir != "" {
		cmd.Dir = validWorkDir
	}
	cmd.Stdin = strings.NewReader(prompt)
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	sysutil.ConfigureCmdLifecycle(cmd)
	out, err := cmd.Output()
	if err != nil {
		if msg := extractConciseCLIError(stderrBuf.String()); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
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
