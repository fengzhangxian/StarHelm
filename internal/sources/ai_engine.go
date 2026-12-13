package sources

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"strings"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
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
	SubAgent           string              // optional sub-agent for host stations ("orca" | "t3code"), e.g. "claude", "codex", "antigravity", "cursor", "magpie"
	StrictEngine       bool                // when true with a specific PreferredEngine (not "" / "auto"), only try that engine and fail directly if unavailable/errored
	ExecMode           agents.HeadlessMode // "" / "ephemeral" (default: session-free & isolated) | "persistent" (shares interactive station config)
	Model              string              // optional model override for the chosen station
	SystemPrompt       string
	UserPrompt         string
	Temperature        float64
	Timeout            time.Duration
	MaxCandidates      int      // optional cap on how many fallback candidates to attempt serially (0 = unlimited)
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

	// Unified headless turn builder delegating all CLI/HTTP execution to internal/agents.RunHeadlessTurn.
	makeSpec := func(stID domain.StationID, exePath string) agents.HeadlessTurnSpec {
		return agents.HeadlessTurnSpec{
			StationID:          stID,
			ExecutablePath:     exePath,
			WorkDir:            opts.WorkDir,
			ExtraDirs:          opts.AddDirs,
			ImagePaths:         opts.ImagePaths,
			Model:              opts.Model,
			Effort:             opts.Effort,
			PermissionMode:     domain.PermReadOnly,
			Mode:               opts.ExecMode,
			AllowReadOnlyTools: opts.AllowReadOnlyTools,
			StationOverride:    cfg.StationOverrides[stID],
			SystemPrompt:       opts.SystemPrompt,
			UserPrompt:         opts.UserPrompt,
			Temperature:        opts.Temperature,
		}
	}
	modelLabel := func(base, override string) string {
		if m := strings.TrimSpace(override); m != "" {
			return base + " · " + m
		}
		return base
	}

	// 3. Built-in CLI stations (Claude Code, Codex, Cursor, DeepSeek Harness, Antigravity)
	if st, ok := probeByID[domain.StationClaude]; ok && st.Ready && strings.TrimSpace(st.EffectivePath) != "" {
		spec := makeSpec(domain.StationClaude, st.EffectivePath)
		candidates = append(candidates, aiCandidate{
			key:  string(domain.StationClaude),
			name: modelLabel("Claude Code", opts.Model),
			run: func(cCtx context.Context) (string, error) {
				if !checkCLIBudget() {
					return "", errors.New("后台自动调用频控已触发")
				}
				return agents.RunHeadlessTurn(cCtx, spec)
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
		spec := makeSpec(domain.StationCodex, codexPath)
		candidates = append(candidates, aiCandidate{
			key:  string(domain.StationCodex),
			name: modelLabel("Codex", opts.Model),
			run: func(cCtx context.Context) (string, error) {
				if !checkCLIBudget() {
					return "", errors.New("后台自动调用频控已触发")
				}
				return agents.RunHeadlessTurn(cCtx, spec)
			},
		})
	}

	if st, ok := probeByID[domain.StationCursor]; ok && st.Ready && strings.TrimSpace(st.EffectivePath) != "" {
		spec := makeSpec(domain.StationCursor, st.EffectivePath)
		candidates = append(candidates, aiCandidate{
			key:  string(domain.StationCursor),
			name: modelLabel("Cursor", opts.Model),
			run: func(cCtx context.Context) (string, error) {
				if !checkCLIBudget() {
					return "", errors.New("后台自动调用频控已触发")
				}
				return agents.RunHeadlessTurn(cCtx, spec)
			},
		})
	}

	if st, ok := probeByID[domain.StationDeepSeekHarness]; ok && st.Ready && strings.TrimSpace(st.EffectivePath) != "" {
		spec := makeSpec(domain.StationDeepSeekHarness, st.EffectivePath)
		dispModel := firstNonEmptyStr(strings.TrimSpace(opts.Model), strings.TrimSpace(spec.StationOverride.DefaultModel))
		candidates = append(candidates, aiCandidate{
			key:  string(domain.StationDeepSeekHarness),
			name: modelLabel("DeepSeek Harness", dispModel),
			run: func(cCtx context.Context) (string, error) {
				if !checkCLIBudget() {
					return "", errors.New("后台自动调用频控已触发")
				}
				return agents.RunHeadlessTurn(cCtx, spec)
			},
		})
	}

	if st, ok := probeByID[domain.StationAgy]; ok && st.Ready && strings.TrimSpace(st.EffectivePath) != "" {
		spec := makeSpec(domain.StationAgy, st.EffectivePath)
		candidates = append(candidates, aiCandidate{
			key:  string(domain.StationAgy),
			name: modelLabel("Antigravity", opts.Model),
			run: func(cCtx context.Context) (string, error) {
				if !checkCLIBudget() {
					return "", errors.New("后台自动调用频控已触发")
				}
				return agents.RunHeadlessTurn(cCtx, spec)
			},
		})
	}

	// Host multi-agent stations (Orca / T3 Code): resolve underlying sub-agent via shared agents.ResolveHostSubAgentKind
	// and execute via the unified agents.RunHeadlessTurn layer.
	trySubKind := func(kind string) (string, func(context.Context) (string, error)) {
		switch kind {
		case "claude":
			if cs, ok := probeByID[domain.StationClaude]; ok && cs.Ready && strings.TrimSpace(cs.EffectivePath) != "" {
				spec := makeSpec(domain.StationClaude, cs.EffectivePath)
				return "Claude Code", func(cCtx context.Context) (string, error) { return agents.RunHeadlessTurn(cCtx, spec) }
			}
		case "codex":
			if codexPath != "" {
				spec := makeSpec(domain.StationCodex, codexPath)
				return "Codex", func(cCtx context.Context) (string, error) { return agents.RunHeadlessTurn(cCtx, spec) }
			}
		case "agy":
			if as, ok := probeByID[domain.StationAgy]; ok && as.Ready && strings.TrimSpace(as.EffectivePath) != "" {
				spec := makeSpec(domain.StationAgy, as.EffectivePath)
				return "Antigravity", func(cCtx context.Context) (string, error) { return agents.RunHeadlessTurn(cCtx, spec) }
			}
		case "cursor":
			if rs, ok := probeByID[domain.StationCursor]; ok && rs.Ready && strings.TrimSpace(rs.EffectivePath) != "" {
				spec := makeSpec(domain.StationCursor, rs.EffectivePath)
				return "Cursor", func(cCtx context.Context) (string, error) { return agents.RunHeadlessTurn(cCtx, spec) }
			}
		}
		return "", nil
	}

	for _, hostSpec := range []struct {
		id    domain.StationID
		label string
	}{
		{domain.StationOrca, "Orca"},
		{domain.StationT3Code, "T3 Code"},
	} {
		if st, ok := probeByID[hostSpec.id]; ok && st.Ready {
			preferredKind := agents.ResolveHostSubAgentKind(opts.SubAgent, cfg.StationOverrides[hostSpec.id], st)
			var subDisplay string
			var subRun func(context.Context) (string, error)
			if preferredKind != "" {
				subDisplay, subRun = trySubKind(preferredKind)
			}
			if subRun == nil {
				for _, k := range []string{"claude", "codex", "agy", "cursor"} {
					if d, fn := trySubKind(k); fn != nil {
						subDisplay, subRun = d, fn
						break
					}
				}
			}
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
	if opts.MaxCandidates > 0 && len(candidates) > opts.MaxCandidates {
		candidates = candidates[:opts.MaxCandidates]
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
