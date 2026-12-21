package sources

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
)

type helperEngineHealth struct {
	lastSuccessAt time.Time
	cooldownUntil time.Time
	hardFailure   bool // auth/login/model-unsupported config failure
}

var (
	helperHealthMu sync.Mutex
	helperHealth   = map[string]helperEngineHealth{}
)

// ResetHelperHealthForTest clears the in-memory helper station health tracker for deterministic tests.
func ResetHelperHealthForTest() {
	helperHealthMu.Lock()
	helperHealth = map[string]helperEngineHealth{}
	helperHealthMu.Unlock()
}

func isHardHelperConfigErr(msg string) bool {
	low := strings.ToLower(strings.TrimSpace(msg))
	if low == "" {
		return false
	}
	for _, kw := range []string{
		"authentication required",
		"please run 'agent login'",
		"not logged in",
		"missing api key",
		"invalid api key",
		"invalid_api_key",
		"is not supported",
		"unauthorized",
		"401 ",
		"(401)",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func recordHelperSuccess(key string) {
	now := time.Now()
	helperHealthMu.Lock()
	helperHealth[key] = helperEngineHealth{lastSuccessAt: now}
	helperHealthMu.Unlock()
}

func recordHelperFailure(key string, timedOut bool, errMsg string) {
	now := time.Now()
	hard := !timedOut && isHardHelperConfigErr(errMsg)
	dur := 90 * time.Second
	if hard {
		dur = 15 * time.Minute
	} else if timedOut {
		dur = 5 * time.Minute
	}
	helperHealthMu.Lock()
	cur := helperHealth[key]
	cur.cooldownUntil = now.Add(dur)
	cur.hardFailure = hard
	helperHealth[key] = cur
	helperHealthMu.Unlock()
}

func getHelperHealth(key string) helperEngineHealth {
	helperHealthMu.Lock()
	h := helperHealth[key]
	helperHealthMu.Unlock()
	return h
}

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
	NoTimeout          bool     // when true, never impose a deadline; run until completion or explicit ctx cancellation (e.g. AI split with Stop button)
	MaxCandidates      int      // optional cap on how many fallback candidates to attempt serially (0 = unlimited)
	BackgroundBudget   bool     // when true, enforces allowBackgroundCLICall() for local CLI engines (custom HTTP APIs exempt)
	WorkDir               string   // optional working directory for codebase inspection or full-capability chat
	AllowReadOnlyTools    bool     // when true, allows read-only Read/Grep/Glob inspection on local CLI engines
	AllowFullCapabilities bool     // when true, unlocks full CLI/MCP/shell/write capabilities (e.g. interactive Chat)
	EnableSlashCommands   bool     // when true, keeps slash skills/commands enabled on CLI engines (e.g. /weekly-report in chat)
	ResumeSessionID       string   // optional native CLI conversation/session ID to resume across turns
	ResumeEngine          string   // canonical station key owning ResumeSessionID (e.g. "agy", "claude")
	AddDirs               []string // optional extra directories (e.g. task attachments or extra repos)
	ImagePaths            []string                           // optional local image files attached directly to engines that support native image flags (e.g. Codex -i)
	Effort                string                             // optional CLI reasoning effort ("low" | "medium" | "high")
	OnStatus              func(engine string)                // optional callback invoked when a candidate engine starts
	OnChunk               func(partial string, eng string)   // optional live partial-text streaming callback
	OnActivity            func(activity string, eng string)  // optional live tool/thinking activity callback
	OnSessionID           func(nativeID string, engKey string) // optional callback capturing native CLI session ID
}

// RunUnifiedHelperAI dispatches a lightweight AI helper prompt to ANY configured StarHelm station:
// Custom Agents (OpenAI/Anthropic HTTP), legacy custom API, Claude Code, Codex, Cursor, DeepSeek Harness, or Antigravity.
// Honors the user's preferred station first and gracefully falls back to other ready stations on error/timeout.
func RunUnifiedHelperAI(ctx context.Context, cfg domain.AppSettings, stations []domain.StationProbe, opts HelperAIOptions) (string, string, error) {
	timeout := opts.Timeout
	if !opts.NoTimeout && timeout <= 0 {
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
		permMode := domain.PermReadOnly
		execMode := opts.ExecMode
		if opts.AllowFullCapabilities {
			permMode = domain.PermAutonomousLocal
			if execMode == "" {
				execMode = agents.HeadlessModePersistent
			}
		}
		resumeID := ""
		if strings.TrimSpace(opts.ResumeSessionID) != "" &&
			(strings.TrimSpace(opts.ResumeEngine) == "" || strings.EqualFold(strings.TrimSpace(opts.ResumeEngine), string(stID))) {
			resumeID = strings.TrimSpace(opts.ResumeSessionID)
		}
		return agents.HeadlessTurnSpec{
			StationID:             stID,
			ExecutablePath:        exePath,
			WorkDir:               opts.WorkDir,
			ExtraDirs:             opts.AddDirs,
			ImagePaths:            opts.ImagePaths,
			Model:                 opts.Model,
			Effort:                opts.Effort,
			PermissionMode:        permMode,
			Mode:                  execMode,
			AllowReadOnlyTools:    opts.AllowReadOnlyTools || opts.AllowFullCapabilities,
			AllowFullCapabilities: opts.AllowFullCapabilities,
			EnableSlashCommands:   opts.EnableSlashCommands || opts.AllowFullCapabilities,
			ResumeSessionID:       resumeID,
			StationOverride:       cfg.StationOverrides[stID],
			SystemPrompt:          opts.SystemPrompt,
			UserPrompt:            opts.UserPrompt,
			Temperature:           opts.Temperature,
		}
	}
	modelLabel := func(base, override string) string {
		if m := strings.TrimSpace(override); m != "" {
			return base + " · " + m
		}
		return base
	}

	// 3. Built-in CLI stations (Claude Code, Codex, Cursor, DeepSeek Harness, Antigravity)
	coveredDirectKinds := map[string]bool{}
	if st, ok := probeByID[domain.StationClaude]; ok && st.Ready && strings.TrimSpace(st.EffectivePath) != "" {
		coveredDirectKinds["claude"] = true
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
		coveredDirectKinds["codex"] = true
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
		coveredDirectKinds["cursor"] = true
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
		coveredDirectKinds["agy"] = true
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

	pref := strings.TrimSpace(opts.PreferredEngine)
	for _, hostSpec := range []struct {
		id    domain.StationID
		label string
	}{
		{domain.StationOrca, "Orca"},
		{domain.StationT3Code, "T3 Code"},
	} {
		if st, ok := probeByID[hostSpec.id]; ok && st.Ready {
			preferredKind := agents.ResolveHostSubAgentKind(opts.SubAgent, cfg.StationOverrides[hostSpec.id], st)
			resolvedKind := preferredKind
			var subDisplay string
			var subRun func(context.Context) (string, error)
			if preferredKind != "" {
				subDisplay, subRun = trySubKind(preferredKind)
			}
			if subRun == nil {
				for _, k := range []string{"claude", "codex", "agy", "cursor"} {
					if d, fn := trySubKind(k); fn != nil {
						resolvedKind = k
						subDisplay, subRun = d, fn
						break
					}
				}
			}
			// Avoid burning 2x timeout running Orca(agy) / T3Code(claude) as fallbacks when the exact
			// same underlying CLI binary is already in the candidate list (unless explicitly requested).
			explicitHost := strings.EqualFold(pref, string(hostSpec.id))
			if subRun != nil && (explicitHost || !coveredDirectKinds[resolvedKind]) {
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

	// When AllowReadOnlyTools or AllowFullCapabilities is requested, prefer local CLI engines (Claude/Codex/Agy/Cursor/Orca/T3Code)
	// before pure-text HTTP APIs that cannot inspect local files, screenshots, or invoke local MCP tools.
	needToolStation := opts.AllowReadOnlyTools || opts.AllowFullCapabilities
	if needToolStation && len(candidates) > 1 {
		var toolCapable, textOnly []aiCandidate
		for _, c := range candidates {
			if isToolCapableStationKey(c.key) {
				toolCapable = append(toolCapable, c)
			} else {
				textOnly = append(textOnly, c)
			}
		}
		if len(toolCapable) > 0 {
			candidates = append(toolCapable, textOnly...)
		}
	}

	// Reorder so preferred engine is tried first; in StrictEngine mode, only run the chosen engine.
	// In auto mode, rank recently-succeeded healthy stations ahead of untested/cooldown stations and
	// skip known auth/model-broken stations while at least one healthy station is available.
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
	} else if len(candidates) > 1 {
		now := time.Now()
		type rankedCand struct {
			cand      aiCandidate
			origIdx   int
			toolGroup int // 0=tool-capable (or tools not required), 1=text-only fallback when AllowReadOnlyTools=true
			tier      int // 0=healthy+recentSuccess, 1=healthy, 2=softCooldown, 3=hardConfigCooldown
			successAt time.Time
		}
		ranked := make([]rankedCand, 0, len(candidates))
		healthyCnt := 0
		for i, c := range candidates {
			h := getHelperHealth(c.key)
			inCool := now.Before(h.cooldownUntil)
			tier := 1
			if !inCool && !h.lastSuccessAt.IsZero() {
				tier = 0
				healthyCnt++
			} else if !inCool {
				tier = 1
				healthyCnt++
			} else if h.hardFailure {
				tier = 3
			} else {
				tier = 2
			}
			tg := 0
			if needToolStation && !isToolCapableStationKey(c.key) {
				tg = 1
			}
			ranked = append(ranked, rankedCand{cand: c, origIdx: i, toolGroup: tg, tier: tier, successAt: h.lastSuccessAt})
		}
		sort.SliceStable(ranked, func(i, j int) bool {
			if ranked[i].toolGroup != ranked[j].toolGroup {
				return ranked[i].toolGroup < ranked[j].toolGroup
			}
			if ranked[i].tier != ranked[j].tier {
				return ranked[i].tier < ranked[j].tier
			}
			if ranked[i].tier == 0 && !ranked[i].successAt.Equal(ranked[j].successAt) {
				return ranked[i].successAt.After(ranked[j].successAt)
			}
			return ranked[i].origIdx < ranked[j].origIdx
		})
		filtered := make([]aiCandidate, 0, len(ranked))
		for _, r := range ranked {
			// Skip known auth/model-incompatible stations while healthy stations exist.
			if healthyCnt > 0 && r.tier == 3 {
				continue
			}
			filtered = append(filtered, r.cand)
		}
		if len(filtered) > 0 {
			candidates = filtered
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
			if errors.Is(ctx.Err(), context.Canceled) {
				return "", "", ctx.Err()
			}
			break
		}
		var cCtx context.Context
		var cancel context.CancelFunc
		if opts.NoTimeout {
			cCtx, cancel = context.WithCancel(ctx)
		} else {
			cCtx, cancel = context.WithTimeout(ctx, timeout)
		}
		if opts.OnStatus != nil {
			opts.OnStatus(cand.name)
		}
		if opts.OnChunk != nil {
			engName := cand.name
			cCtx = agents.WithStreamTextCallback(cCtx, func(partial string) {
				opts.OnChunk(partial, engName)
			})
		}
		if opts.OnActivity != nil {
			engName := cand.name
			cCtx = agents.WithStreamActivityCallback(cCtx, func(activity string) {
				opts.OnActivity(activity, engName)
			})
		}
		if opts.OnSessionID != nil {
			engKey := cand.key
			cCtx = agents.WithNativeSessionIDCallback(cCtx, func(nativeID string) {
				opts.OnSessionID(nativeID, engKey)
			})
		}
		out, err := cand.run(cCtx)
		perCandTimedOut := !opts.NoTimeout && ctx.Err() == nil && cCtx.Err() == context.DeadlineExceeded
		outerTimedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
		cancel()
		if err == nil && strings.TrimSpace(out) != "" {
			recordHelperSuccess(cand.key)
			return strings.TrimSpace(out), cand.name, nil
		}
		if perCandTimedOut {
			recordHelperFailure(cand.key, true, "timeout")
			errs = append(errs, fmt.Sprintf("%s 超时(>%ds)", cand.name, int(timeout.Seconds())))
		} else if outerTimedOut {
			recordHelperFailure(cand.key, true, "timeout")
			errs = append(errs, fmt.Sprintf("%s 超时", cand.name))
			break
		} else if err != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				return "", "", ctx.Err()
			}
			detail := strings.TrimSpace(err.Error())
			recordHelperFailure(cand.key, false, detail)
			if runes := []rune(detail); len(runes) > 90 {
				detail = string(runes[:90]) + "…"
			}
			errs = append(errs, fmt.Sprintf("%s 失败(%s)", cand.name, detail))
		} else {
			recordHelperFailure(cand.key, false, "empty")
			errs = append(errs, fmt.Sprintf("%s 未返回有效内容", cand.name))
		}
	}
	if len(errs) > 0 {
		return "", "", errors.New(strings.Join(errs, "，"))
	}
	if ctx.Err() != nil {
		return "", "", ctx.Err()
	}
	return "", "", errors.New("所有候选 AI 引擎均未返回有效内容")
}

func isToolCapableStationKey(k string) bool {
	return k == string(domain.StationClaude) || k == string(domain.StationCodex) || k == string(domain.StationCursor) || k == string(domain.StationAgy) || k == string(domain.StationOrca) || k == string(domain.StationT3Code)
}

// IsToolCapableEngineName reports whether an engine display name returned by RunUnifiedHelperAI
// corresponds to a local CLI capable of read-only file/code/image inspection (not a text-only HTTP API).
func IsToolCapableEngineName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return false
	}
	for _, tok := range []string{"claude", "codex", "cursor", "antigravity", "agy", "orca", "t3code"} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}
