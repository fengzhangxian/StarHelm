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
	"sort"
	"strings"
	"sync"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sysutil"
	"starhelm/internal/updater"

	_ "modernc.org/sqlite"
)

// Prober performs non-blocking auto-detection of local agent CLIs, MCP endpoints, T3 Code DingTalk jobs, and git repos (§4.1).
type Prober struct {
	httpClient         *http.Client
	agyModelsMu        sync.Mutex
	agyModels          []string
	codexModelsMu      sync.Mutex
	codexModelsCache   []string
	codexModelsCachedAt time.Time
}

func New() *Prober {
	return &Prober{
		httpClient: &http.Client{
			Timeout:   3 * time.Second,
			Transport: updater.NewProxyTransport(),
		},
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
	InvalidateHasNpmCache()
	p.invalidateCodexModelsCache()
	return p.probeStationsOpts(ctx, overrides, false)
}

// ProbeStationsFast detects all built-in agent engines without running slow/noisy subcommands (like `agy models`,
// which boots every configured local MCP server & PowerShell/cmd hook on startup).
func (p *Prober) ProbeStationsFast(ctx context.Context, overrides map[domain.StationID]domain.StationOverride) []domain.StationProbe {
	return p.probeStationsOpts(ctx, overrides, true)
}

// ProbeAllStations detects enabled stations according to the active feature flags (Cloud AI, local CLI, custom agents).
func (p *Prober) ProbeAllStations(ctx context.Context, cfg domain.AppSettings, fast bool) []domain.StationProbe {
	feats := cfg.EffectiveFeatures()
	var out []domain.StationProbe
	if feats.CloudAIStation && !feats.CLIStations {
		out = append(out, BuildCloudAIStationProbe(cfg))
	}
	if feats.CLIStations {
		out = append(out, p.probeStationsOpts(ctx, cfg.StationOverrides, fast)...)
	}
	if feats.CloudAIStation && feats.CLIStations {
		out = append(out, BuildCloudAIStationProbe(cfg))
	}
	custom := BuildCustomStationProbes(cfg.CustomAgents, cfg.StationOverrides, cfg.MCPServers)
	return append(out, custom...)
}

// ProbeSingleStation runs a targeted live probe for one station ID (used for on-demand self-healing before failing dispatch).
func (p *Prober) ProbeSingleStation(ctx context.Context, cfg domain.AppSettings, id domain.StationID) (domain.StationProbe, bool) {
	InvalidateHasNpmCache()
	p.invalidateCodexModelsCache()
	if id == domain.StationCloudAI {
		return BuildCloudAIStationProbe(cfg), true
	}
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
	switch id {
	case domain.StationOrca:
		p.populateOrcaAgentModels(&st, nil, ov)
	case domain.StationT3Code:
		p.populateT3SubAgents(ctx, &st, nil, ov)
	}
	if st.Name == "" && st.EffectivePath == "" {
		return domain.StationProbe{}, false
	}
	return st, true
}

// BuildCloudAIStationProbe synthesizes the zero-dependency Cloud AI Assistant station probe
// so product managers, QA, and operations teammates can run tasks without installing any CLI tools.
func BuildCloudAIStationProbe(cfg domain.AppSettings) domain.StationProbe {
	ca, ready := cfg.EffectiveCloudAgentConfig()
	ov := cfg.StationOverrides[domain.StationCloudAI]
	protoLbl := "OpenAI 兼容"
	if ca.Protocol == "anthropic" {
		protoLbl = "Anthropic 兼容"
	}
	reason := ""
	fixHint := ""
	if !ready {
		if strings.TrimSpace(ca.BaseURL) == "" {
			reason = "未配置云端 AI 接口地址"
			fixHint = "前往「设置 → 模式与协作」填写接口地址、API Key 与模型名，或导入团队配置模板"
		} else if !ca.HasAPIKey && !isLocalLLMEndpoint(ca.BaseURL) {
			reason = "未配置 API Key"
			fixHint = "填写 API Key（本地 Ollama/vLLM 地址可免填）"
		} else if strings.TrimSpace(ca.Model) == "" {
			reason = "未配置模型名"
			fixHint = "请填写模型标识（如 gpt-4o-mini / deepseek-chat / claude-sonnet-4）"
		}
	}
	ver := ca.Model
	if r := []rune(ver); len(r) > 24 {
		ver = string(r[:24]) + "…"
	}
	var models []string
	if strings.TrimSpace(ca.Model) != "" {
		models = []string{strings.TrimSpace(ca.Model)}
	}
	capNote := protoLbl + " · 免本地环境 · 纯对话协作"
	if ca.Model != "" {
		capNote = protoLbl + " · 模型 " + ca.Model + " · 免本地环境"
	}
	return domain.StationProbe{
		ID:                   domain.StationCloudAI,
		Name:                 "AI 助手（云端）",
		Role:                 ca.Role,
		Ready:                ready,
		Version:              ver,
		EffectivePath:        ca.BaseURL,
		AvailableModels:      models,
		Reason:               reason,
		FixHint:              fixHint,
		SupportsDetach:       true,
		SupportsResume:       true,
		SupportsNativePrompt: true,
		SupportsHardDeny:     true,
		CapabilityNote:       capNote,
		ShowInDock:           !ov.HiddenInDock,
		Protocol:             ca.Protocol,
		CheckedAt:            time.Now().UTC(),
	}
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
	for i := range results {
		switch results[i].ID {
		case domain.StationOrca:
			var orcaOv *domain.StationOverride
			if overrides != nil {
				if v, ok := overrides[domain.StationOrca]; ok {
					cp := v
					orcaOv = &cp
				}
			}
			p.populateOrcaAgentModels(&results[i], results, orcaOv)
		case domain.StationT3Code:
			var t3Ov *domain.StationOverride
			if overrides != nil {
				if v, ok := overrides[domain.StationT3Code]; ok {
					cp := v
					t3Ov = &cp
				}
			}
			p.populateT3SubAgents(ctx, &results[i], results, t3Ov)
		}
	}
	return results
}

func (p *Prober) populateOrcaAgentModels(orcaProbe *domain.StationProbe, stations []domain.StationProbe, ov *domain.StationOverride) {
	if orcaProbe == nil {
		return
	}
	p.agyModelsMu.Lock()
	cachedAgy := append([]string(nil), p.agyModels...)
	p.agyModelsMu.Unlock()
	if len(cachedAgy) == 0 {
		cachedAgy = append([]string(nil), defaultAgyModels...)
	}
	modelsByAgent := map[string][]string{
		"claude":      {"sonnet", "opus", "haiku", "fable"},
		"antigravity": cachedAgy,
		"agy":         cachedAgy,
		"cursor":      append([]string(nil), defaultCursorModels...),
	}
	readyByAgent := map[string]bool{}
	for _, s := range stations {
		switch s.ID {
		case domain.StationClaude:
			if len(s.AvailableModels) > 0 {
				modelsByAgent["claude"] = append([]string(nil), s.AvailableModels...)
			}
			readyByAgent["claude"] = s.Ready
		case domain.StationAgy:
			if len(s.AvailableModels) > 0 {
				modelsByAgent["antigravity"] = append([]string(nil), s.AvailableModels...)
				modelsByAgent["agy"] = append([]string(nil), s.AvailableModels...)
			}
			readyByAgent["antigravity"] = s.Ready
		case domain.StationCodex:
			if len(s.AvailableModels) > 0 {
				modelsByAgent["codex"] = append([]string(nil), s.AvailableModels...)
			}
			readyByAgent["codex"] = s.Ready
		case domain.StationCursor:
			if len(s.AvailableModels) > 0 {
				modelsByAgent["cursor"] = append([]string(nil), s.AvailableModels...)
			}
			readyByAgent["cursor"] = s.Ready
		}
	}
	if len(modelsByAgent["codex"]) == 0 {
		modelsByAgent["codex"] = p.cachedCodexModels()
	}
	if len(orcaProbe.SubAgents) == 0 {
		fallbackOrder := []domain.SubAgentOption{
			{ID: "claude", Name: "Claude Code"},
			{ID: "antigravity", Name: "Antigravity"},
			{ID: "codex", Name: "Codex"},
			{ID: "cursor", Name: "Cursor"},
		}
		var detected []domain.SubAgentOption
		for _, opt := range fallbackOrder {
			if readyByAgent[opt.ID] {
				detected = append(detected, opt)
			}
		}
		if len(detected) > 0 {
			orcaProbe.SubAgents = detected
		} else {
			orcaProbe.SubAgents = fallbackOrder
		}
	}
	for i := range orcaProbe.SubAgents {
		aid := strings.ToLower(strings.TrimSpace(orcaProbe.SubAgents[i].ID))
		if mods, ok := modelsByAgent[aid]; ok && len(mods) > 0 {
			orcaProbe.SubAgents[i].AvailableModels = append([]string(nil), mods...)
			if orcaProbe.SubAgents[i].DefaultModel == "" {
				orcaProbe.SubAgents[i].DefaultModel = mods[0]
			}
		}
	}
	preferredAgent := ""
	if ov != nil {
		preferredAgent = strings.ToLower(strings.TrimSpace(ov.DefaultSubAgent))
	}
	if preferredAgent == "" {
		for _, a := range orcaProbe.SubAgents {
			if a.Default && strings.TrimSpace(a.ID) != "" {
				preferredAgent = strings.ToLower(strings.TrimSpace(a.ID))
				break
			}
		}
	}
	if preferredAgent == "" && len(orcaProbe.SubAgents) > 0 {
		preferredAgent = strings.ToLower(strings.TrimSpace(orcaProbe.SubAgents[0].ID))
	}
	if preferredAgent != "" {
		for _, a := range orcaProbe.SubAgents {
			if strings.EqualFold(strings.TrimSpace(a.ID), preferredAgent) && len(a.AvailableModels) > 0 {
				orcaProbe.AvailableModels = append([]string(nil), a.AvailableModels...)
				return
			}
		}
		if mods, ok := modelsByAgent[preferredAgent]; ok && len(mods) > 0 {
			orcaProbe.AvailableModels = append([]string(nil), mods...)
		}
	}
}

func (p *Prober) populateT3SubAgents(ctx context.Context, t3Probe *domain.StationProbe, stations []domain.StationProbe, ov *domain.StationOverride) {
	if t3Probe == nil {
		return
	}
	userDir := ""
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cand := filepath.Join(home, ".t3", "userdata")
		if info, err := os.Stat(cand); err == nil && info.IsDir() {
			userDir = cand
		}
	}
	p.populateT3SubAgentsFromDir(ctx, t3Probe, userDir, stations, ov)
}

func (p *Prober) populateT3SubAgentsFromDir(ctx context.Context, t3Probe *domain.StationProbe, userDir string, stations []domain.StationProbe, ov *domain.StationOverride) {
	if t3Probe == nil {
		return
	}
	dbPath := ""
	if userDir != "" {
		cand := filepath.Join(userDir, "statev2.sqlite")
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			dbPath = cand
		}
	}
	opts := discoverT3SubAgents(ctx, userDir, dbPath, stations, ov, p.cachedCodexModels)
	t3Probe.SubAgents = opts

	preferred := ""
	if ov != nil {
		preferred = strings.ToLower(strings.TrimSpace(ov.DefaultSubAgent))
	}
	if preferred == "" {
		for _, a := range opts {
			if a.Default && strings.TrimSpace(a.ID) != "" {
				preferred = strings.ToLower(strings.TrimSpace(a.ID))
				break
			}
		}
	}
	if preferred == "" && len(opts) > 0 {
		preferred = strings.ToLower(strings.TrimSpace(opts[0].ID))
	}
	if preferred != "" {
		for _, a := range opts {
			if strings.EqualFold(strings.TrimSpace(a.ID), preferred) && len(a.AvailableModels) > 0 {
				t3Probe.AvailableModels = append([]string(nil), a.AvailableModels...)
				return
			}
		}
	}
}

func mergeUniqueStrings(lists ...[]string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, list := range lists {
		for _, raw := range list {
			s := strings.TrimSpace(raw)
			if s == "" || seen[s] {
				continue
			}
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func friendlyT3AgentName(id, driver, displayName string) string {
	if dn := strings.TrimSpace(displayName); dn != "" {
		return dn
	}
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "claudeagent", "claude":
		return "Claude Code"
	case "antigravity", "agy":
		return "Antigravity"
	case "codex":
		return "Codex"
	case "cursor":
		return "Cursor"
	}
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "claudeagent":
		return id + " (Claude Code)"
	case "antigravity":
		return id + " (Antigravity)"
	case "codex":
		return id + " (Codex)"
	}
	return id
}

func discoverT3SubAgents(ctx context.Context, userDir, dbPath string, stations []domain.StationProbe, ov *domain.StationOverride, codexModelsFn func() []string) []domain.SubAgentOption {
	type instCfg struct {
		Driver       string
		DisplayName  string
		Enabled      *bool
		CustomModels []string
	}
	var (
		defaultInstID   string
		defaultModel    string
		instances       = map[string]instCfg{}
		instanceOrder   []string
		manifestModels  = map[string][]string{}
		manifestDefault = map[string]string{}
		dbModelsByInst  = map[string][]string{}
	)

	if userDir != "" {
		// 1. Read ~/.t3/userdata/settings.json for defaultModelSelection and providerInstances
		if raw, err := os.ReadFile(filepath.Join(userDir, "settings.json")); err == nil && len(raw) > 0 {
			var sObj struct {
				DefaultModelSelection struct {
					InstanceID string `json:"instanceId"`
					Model      string `json:"model"`
				} `json:"defaultModelSelection"`
				ProviderInstances map[string]struct {
					Driver      string `json:"driver"`
					DisplayName string `json:"displayName"`
					Enabled     *bool  `json:"enabled"`
					Config      struct {
						CustomModels []struct {
							Slug string `json:"slug"`
						} `json:"customModels"`
					} `json:"config"`
				} `json:"providerInstances"`
			}
			if json.Unmarshal(raw, &sObj) == nil {
				defaultInstID = strings.TrimSpace(sObj.DefaultModelSelection.InstanceID)
				defaultModel = strings.TrimSpace(sObj.DefaultModelSelection.Model)
				for pid, pcfg := range sObj.ProviderInstances {
					id := strings.TrimSpace(pid)
					if id == "" {
						continue
					}
					var cmods []string
					for _, cm := range pcfg.Config.CustomModels {
						if sl := strings.TrimSpace(cm.Slug); sl != "" {
							cmods = append(cmods, sl)
						}
					}
					instances[id] = instCfg{
						Driver:       strings.TrimSpace(pcfg.Driver),
						DisplayName:  strings.TrimSpace(pcfg.DisplayName),
						Enabled:      pcfg.Enabled,
						CustomModels: cmods,
					}
					instanceOrder = append(instanceOrder, id)
				}
				sort.Strings(instanceOrder)
			}
		}

		// 2. Read ~/.t3/userdata/model-manifest.json for built-in driver model catalogs and default chat models
		if raw, err := os.ReadFile(filepath.Join(userDir, "model-manifest.json")); err == nil && len(raw) > 0 {
			var mObj struct {
				Manifest struct {
					CurrentModels map[string][]string `json:"currentModels"`
					Providers     map[string]struct {
						Defaults map[string]string `json:"defaults"`
						Models   json.RawMessage   `json:"models"`
					} `json:"providers"`
				} `json:"manifest"`
			}
			if json.Unmarshal(raw, &mObj) == nil {
				for drv, mods := range mObj.Manifest.CurrentModels {
					manifestModels[drv] = mergeUniqueStrings(manifestModels[drv], mods)
				}
				for drv, pcfg := range mObj.Manifest.Providers {
					if defChat := strings.TrimSpace(pcfg.Defaults["chat"]); defChat != "" {
						manifestDefault[drv] = defChat
					}
					if len(pcfg.Models) > 0 {
						var arr []struct {
							Slug string `json:"slug"`
							ID   string `json:"id"`
						}
						if json.Unmarshal(pcfg.Models, &arr) == nil {
							var slugs []string
							for _, item := range arr {
								if s := strings.TrimSpace(item.Slug); s != "" {
									slugs = append(slugs, s)
								} else if s := strings.TrimSpace(item.ID); s != "" {
									slugs = append(slugs, s)
								}
							}
							manifestModels[drv] = mergeUniqueStrings(manifestModels[drv], slugs)
						}
					}
				}
			}
		}
	}

	// 3. Read recent (instanceId, model) usage from statev2.sqlite so real active models appear first
	if dbPath != "" {
		uriPath := filepath.ToSlash(dbPath)
		if !strings.HasPrefix(uriPath, "/") {
			uriPath = "/" + uriPath
		}
		u := &url.URL{Scheme: "file", Path: uriPath}
		q := url.Values{}
		q.Set("mode", "ro")
		q.Add("_pragma", "busy_timeout(1500)")
		u.RawQuery = q.Encode()
		if db, err := sql.Open("sqlite", u.String()); err == nil {
			qCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			if rows, err := db.QueryContext(qCtx, `SELECT payload_json FROM orchestration_v2_projection_threads WHERE payload_json IS NOT NULL ORDER BY updated_at DESC LIMIT 120`); err == nil {
				for rows.Next() {
					var pj string
					if rows.Scan(&pj) != nil || pj == "" {
						continue
					}
					var obj map[string]any
					if json.Unmarshal([]byte(pj), &obj) != nil {
						continue
					}
					inst, _ := obj["providerInstanceId"].(string)
					mod, _ := obj["model"].(string)
					if sel, ok := obj["modelSelection"].(map[string]any); ok {
						if v, ok := sel["instanceId"].(string); ok && strings.TrimSpace(v) != "" {
							inst = v
						}
						if v, ok := sel["model"].(string); ok && strings.TrimSpace(v) != "" {
							mod = v
						}
					}
					inst = strings.TrimSpace(inst)
					mod = strings.TrimSpace(mod)
					if inst != "" && mod != "" {
						dbModelsByInst[inst] = mergeUniqueStrings(dbModelsByInst[inst], []string{mod})
					}
				}
				rows.Close()
			}
			cancel()
			_ = db.Close()
		}
	}

	// Station fallback models by driver
	fallbackByDriver := map[string][]string{
		"claudeAgent": {"claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5"},
		"antigravity": append([]string(nil), defaultAgyModels...),
	}
	for _, s := range stations {
		switch s.ID {
		case domain.StationAgy:
			if len(s.AvailableModels) > 0 {
				fallbackByDriver["antigravity"] = append([]string(nil), s.AvailableModels...)
			}
		case domain.StationCodex:
			if len(s.AvailableModels) > 0 {
				fallbackByDriver["codex"] = append([]string(nil), s.AvailableModels...)
			}
		}
	}
	if len(fallbackByDriver["codex"]) == 0 {
		if codexModelsFn != nil {
			fallbackByDriver["codex"] = codexModelsFn()
		} else {
			fallbackByDriver["codex"] = discoverCodexModels()
		}
	}

	overrideSubAgent := ""
	if ov != nil {
		overrideSubAgent = strings.TrimSpace(ov.DefaultSubAgent)
	}

	seen := map[string]bool{}
	var out []domain.SubAgentOption
	addOption := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		key := strings.ToLower(id)
		if seen[key] {
			return
		}
		cfg, hasCfg := instances[id]
		isDefault := defaultInstID != "" && strings.EqualFold(id, defaultInstID)
		isOverridden := overrideSubAgent != "" && strings.EqualFold(id, overrideSubAgent)
		// Skip explicitly disabled provider instances unless selected as default or manually overridden
		if hasCfg && cfg.Enabled != nil && !*cfg.Enabled && !isDefault && !isOverridden {
			return
		}
		seen[key] = true
		drv := cfg.Driver
		if drv == "" {
			switch key {
			case "claudeagent", "claude":
				drv = "claudeAgent"
			case "antigravity", "agy":
				drv = "antigravity"
			case "codex":
				drv = "codex"
			}
		}
		var defModList []string
		if isDefault && defaultModel != "" {
			defModList = []string{defaultModel}
		}
		var manDefList []string
		if dm := manifestDefault[drv]; dm != "" {
			manDefList = []string{dm}
		}
		models := mergeUniqueStrings(
			defModList,
			cfg.CustomModels,
			dbModelsByInst[id],
			manDefList,
			manifestModels[drv],
			fallbackByDriver[drv],
		)
		defMod := ""
		if isDefault && defaultModel != "" {
			defMod = defaultModel
		} else if len(cfg.CustomModels) > 0 {
			defMod = cfg.CustomModels[0]
		} else if dm := manifestDefault[drv]; dm != "" {
			defMod = dm
		} else if len(models) > 0 {
			defMod = models[0]
		}
		out = append(out, domain.SubAgentOption{
			ID:              id,
			Name:            friendlyT3AgentName(id, drv, cfg.DisplayName),
			Driver:          drv,
			Default:         isDefault,
			DefaultModel:    defMod,
			AvailableModels: models,
		})
	}

	// Deterministic ordering: T3 default instance first -> core built-in agents -> remaining enabled custom instances
	if defaultInstID != "" {
		addOption(defaultInstID)
	}
	for _, coreID := range []string{"claudeAgent", "antigravity", "codex"} {
		addOption(coreID)
	}
	for _, pid := range instanceOrder {
		addOption(pid)
	}
	var dbInstKeys []string
	for k := range dbModelsByInst {
		dbInstKeys = append(dbInstKeys, k)
	}
	sort.Strings(dbInstKeys)
	for _, pid := range dbInstKeys {
		addOption(pid)
	}
	if overrideSubAgent != "" {
		addOption(overrideSubAgent)
	}
	return out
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
		// Prefer direct native binaries BEFORE generic npm .cmd shims on Windows, and check standard macOS/Linux paths.
		var claudeCandidates []string
		home, _ := os.UserHomeDir()
		if runtime.GOOS == "windows" {
			claudeCandidates = append(claudeCandidates, "claude.exe")
			if home != "" {
				claudeCandidates = append(claudeCandidates, filepath.Join(home, ".local", "bin", "claude.exe"))
			}
			if appData := os.Getenv("APPDATA"); appData != "" {
				claudeCandidates = append(claudeCandidates, filepath.Join(appData, "npm", "node_modules", "@anthropic-ai", "claude-code", "bin", "claude.exe"))
			}
			claudeCandidates = append(claudeCandidates, "claude", "claude.cmd")
		} else {
			claudeCandidates = append(claudeCandidates, "claude")
			if home != "" {
				claudeCandidates = append(claudeCandidates,
					filepath.Join(home, ".local", "bin", "claude"),
					filepath.Join(home, ".npm-global", "bin", "claude"),
					filepath.Join(home, ".volta", "bin", "claude"),
				)
			}
			claudeCandidates = append(claudeCandidates, "/opt/homebrew/bin/claude", "/usr/local/bin/claude")
		}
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
		var candidates []string
		orcaHint := "安装或启动 Orca Desktop 并确保 orca 在 PATH 中"
		if runtime.GOOS == "windows" {
			candidates = append(candidates, "orca.exe", "orca")
			if local := os.Getenv("LOCALAPPDATA"); local != "" {
				candidates = append(candidates, filepath.Join(local, "Programs", "orca", "resources", "bin", "orca.exe"))
			}
			orcaHint = "安装或启动 Orca Desktop 并确保 orca.exe 在 PATH 中"
		} else {
			candidates = append(candidates, "orca")
			if home, _ := os.UserHomeDir(); home != "" {
				candidates = append(candidates,
					filepath.Join(home, ".local", "bin", "orca"),
					filepath.Join(home, "Applications", "Orca.app", "Contents", "Resources", "bin", "orca"),
				)
			}
			candidates = append(candidates,
				"/Applications/Orca.app/Contents/Resources/bin/orca",
				"/opt/homebrew/bin/orca",
				"/usr/local/bin/orca",
			)
		}
		// Run `orca status --json` and `orca agent installed --json` directly in Wave 1 and read AppVersion from status;
		// only fall back to `orca --version` when status does not report AppVersion!
		res := base
		detected := resolveExecutable(candidates)
		res.DetectedPath = detected
		effective := detected
		if ov != nil && strings.TrimSpace(ov.CustomPath) != "" {
			effective = strings.TrimSpace(ov.CustomPath)
			res.Overridden = true
		}
		res.EffectivePath = effective
		if effective == "" {
			res.Ready = false
			res.Reason = "未检测到可执行文件"
			res.FixHint = orcaHint
			return res
		}
		if _, statErr := os.Stat(effective); statErr != nil {
			if _, lookErr := exec.LookPath(effective); lookErr != nil {
				res.Ready = false
				res.Reason = fmt.Sprintf("路径不可访问：%s", effective)
				res.FixHint = "请检查手工覆写路径或恢复自动识别"
				return res
			}
		}

		var (
			stOut     string
			stErr     error
			agentsOut string
			agentsErr error
			orcaWG    sync.WaitGroup
		)
		orcaWG.Add(2)
		go func() {
			defer orcaWG.Done()
			stCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			stOut, stErr = runHiddenStdout(stCtx, res.EffectivePath, "status", "--json")
		}()
		go func() {
			defer orcaWG.Done()
			agCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			agentsOut, agentsErr = runHiddenStdout(agCtx, res.EffectivePath, "agent", "installed", "--json")
		}()
		orcaWG.Wait()

		agentsOut = strings.TrimPrefix(strings.TrimSpace(agentsOut), "\xef\xbb\xbf")
		stOut = strings.TrimPrefix(strings.TrimSpace(stOut), "\xef\xbb\xbf")
		if agentsErr == nil && agentsOut != "" {
			var agResp struct {
				OK     bool `json:"ok"`
				Result struct {
					Agents []struct {
						ID      string `json:"id"`
						Name    string `json:"name"`
						Default bool   `json:"default"`
					} `json:"agents"`
				} `json:"result"`
			}
			if json.Unmarshal([]byte(agentsOut), &agResp) == nil && len(agResp.Result.Agents) > 0 {
				seen := make(map[string]bool, len(agResp.Result.Agents))
				for _, a := range agResp.Result.Agents {
					aid := strings.TrimSpace(a.ID)
					if aid == "" {
						continue
					}
					key := strings.ToLower(aid)
					if seen[key] {
						continue
					}
					seen[key] = true
					name := strings.TrimSpace(a.Name)
					if name == "" {
						name = aid
					}
					res.SubAgents = append(res.SubAgents, domain.SubAgentOption{
						ID:      aid,
						Name:    name,
						Default: a.Default,
					})
				}
			}
		}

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
		statusOK := stErr == nil && json.Unmarshal([]byte(stOut), &stResp) == nil &&
			(stResp.OK || stResp.Result.Runtime.AppVersion != "" || stResp.Result.App.Running || stResp.Result.Runtime.Reachable)
		if statusOK {
			if stResp.Result.Runtime.AppVersion != "" {
				res.Version = "v" + strings.TrimPrefix(stResp.Result.Runtime.AppVersion, "v")
			}
			res.Ready = true
		}
		if res.Version == "" {
			// Fallback to `orca --version` only when status --json did not return AppVersion.
			var vOut string
			var vErr error
			var timedOut bool
			for attempt := 0; attempt < 2; attempt++ {
				vCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
				vOut, vErr = runHiddenCmd(vCtx, res.EffectivePath, "--version")
				timedOut = vCtx.Err() == context.DeadlineExceeded
				cancel()
				if vErr == nil {
					break
				}
				if attempt == 0 && (timedOut || strings.TrimSpace(vOut) == "") {
					time.Sleep(150 * time.Millisecond)
					continue
				}
				break
			}
			if vErr == nil {
				if m := semverRe.FindString(vOut); m != "" {
					res.Version = "v" + m
				} else {
					res.Version = strings.TrimSpace(firstLine(vOut))
				}
				res.Ready = true
			} else if !res.Ready {
				if timedOut {
					res.Reason = "版本探测超时（>12s，可点击「重新检测」重试）"
				} else if detail := firstLine(vOut); detail != "" {
					res.Reason = fmt.Sprintf("版本探测失败：%v（%s）", vErr, detail)
				} else {
					res.Reason = fmt.Sprintf("版本探测失败：%v", vErr)
				}
				res.FixHint = orcaHint
				return res
			}
		}
		if statusOK {
			if stResp.Result.App.Running && stResp.Result.Runtime.Reachable {
				res.CapabilityNote = "Orca 运行时在线 · " + res.CapabilityNote
			} else {
				res.CapabilityNote = "Orca CLI 就绪（派发时自动拉起桌面端）· " + res.CapabilityNote
			}
		} else if res.Ready {
			res.CapabilityNote = "Orca CLI 就绪（派发时自动拉起运行时）· " + res.CapabilityNote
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
		var candidates []string
		agyHint := "安装 Antigravity CLI 并确认 agy 可执行"
		if runtime.GOOS == "windows" {
			candidates = append(candidates, "agy.exe", "agy")
			if local := os.Getenv("LOCALAPPDATA"); local != "" {
				candidates = append(candidates, filepath.Join(local, "agy", "bin", "agy.exe"))
			}
			agyHint = "安装 Antigravity CLI 并确认 agy.exe 可执行"
		} else {
			candidates = append(candidates, "agy")
			if home, _ := os.UserHomeDir(); home != "" {
				candidates = append(candidates,
					filepath.Join(home, ".local", "bin", "agy"),
					filepath.Join(home, ".agy", "bin", "agy"),
					filepath.Join(home, "bin", "agy"),
				)
			}
			candidates = append(candidates, "/opt/homebrew/bin/agy", "/usr/local/bin/agy")
		}
		res := p.probeCLI(ctx, base, ov, candidates, []string{"--version"}, agyHint)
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
		base.AvailableModels = p.cachedCodexModels()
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
		var candidates []string
		if runtime.GOOS == "windows" {
			candidates = append(candidates, "codex.exe", "codex", "codex.cmd")
			if appData := os.Getenv("APPDATA"); appData != "" {
				candidates = append(candidates, filepath.Join(appData, "npm", "codex.cmd"))
			}
		} else {
			candidates = append(candidates, "codex")
			if home, _ := os.UserHomeDir(); home != "" {
				candidates = append(candidates,
					filepath.Join(home, ".local", "bin", "codex"),
					filepath.Join(home, ".npm-global", "bin", "codex"),
					filepath.Join(home, ".volta", "bin", "codex"),
				)
			}
			candidates = append(candidates, "/opt/homebrew/bin/codex", "/usr/local/bin/codex")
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
		var candidates []string
		if runtime.GOOS == "windows" {
			candidates = append(candidates, "dsh.exe", "dsh", "dsh.cmd")
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				candidates = append(candidates,
					filepath.Join(home, ".local", "bin", "dsh.exe"),
					filepath.Join(home, ".cargo", "bin", "dsh.exe"),
				)
			}
			if appData := os.Getenv("APPDATA"); appData != "" {
				candidates = append(candidates, filepath.Join(appData, "npm", "dsh.cmd"))
			}
		} else {
			candidates = append(candidates, "dsh")
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				candidates = append(candidates,
					filepath.Join(home, ".local", "bin", "dsh"),
					filepath.Join(home, ".cargo", "bin", "dsh"),
				)
			}
			candidates = append(candidates, "/opt/homebrew/bin/dsh", "/usr/local/bin/dsh")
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

func (p *Prober) invalidateCodexModelsCache() {
	if p == nil {
		return
	}
	p.codexModelsMu.Lock()
	p.codexModelsCachedAt = time.Time{}
	p.codexModelsCache = nil
	p.codexModelsMu.Unlock()
}

func (p *Prober) cachedCodexModels() []string {
	const ttl = 3 * time.Second
	if p != nil {
		p.codexModelsMu.Lock()
		if !p.codexModelsCachedAt.IsZero() && time.Since(p.codexModelsCachedAt) < ttl && len(p.codexModelsCache) > 0 {
			cp := append([]string(nil), p.codexModelsCache...)
			p.codexModelsMu.Unlock()
			return cp
		}
		p.codexModelsMu.Unlock()
	}
	models := discoverCodexModels()
	if p != nil {
		p.codexModelsMu.Lock()
		p.codexModelsCache = append([]string(nil), models...)
		p.codexModelsCachedAt = time.Now()
		p.codexModelsMu.Unlock()
	}
	return models
}

// compareNumericVersionStrings compares two version-bearing strings (such as MSIX package names
// or Cursor version directory names) using numeric-segment order so "1.10.0" > "1.9.9" and
// "2026.10.1" > "2026.9.1".
func compareNumericVersionStrings(a, b string) int {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		da := a[ia] >= '0' && a[ia] <= '9'
		db := b[ib] >= '0' && b[ib] <= '9'
		if da && db {
			ja := ia
			for ja < len(a) && a[ja] >= '0' && a[ja] <= '9' {
				ja++
			}
			jb := ib
			for jb < len(b) && b[jb] >= '0' && b[jb] <= '9' {
				jb++
			}
			na := strings.TrimLeft(a[ia:ja], "0")
			nb := strings.TrimLeft(b[ib:jb], "0")
			if len(na) != len(nb) {
				if len(na) > len(nb) {
					return 1
				}
				return -1
			}
			if na != nb {
				if na > nb {
					return 1
				}
				return -1
			}
			ia, ib = ja, jb
			continue
		}
		if a[ia] != b[ib] {
			if a[ia] > b[ib] {
				return 1
			}
			return -1
		}
		ia++
		ib++
	}
	if ia < len(a) {
		return 1
	}
	if ib < len(b) {
		return -1
	}
	return 0
}

func sortVersionsDesc(items []string) {
	sort.Slice(items, func(i, j int) bool {
		return compareNumericVersionStrings(items[i], items[j]) > 0
	})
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
	fixHint := "安装官方 Cursor CLI（curl https://cursor.com/install -fsS | bash）并执行 cursor-agent login"
	if runtime.GOOS == "windows" {
		fixHint = "安装官方 Cursor CLI（Windows: irm 'https://cursor.com/install?win32=true' | iex）并执行 cursor-agent login"
	}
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
		nodeName := "node"
		if runtime.GOOS == "windows" {
			nodeName = "node.exe"
		}
		nodeExe := filepath.Join(filepath.Dir(effective), nodeName)
		if !sysutil.IsExecutableFile(nodeExe) {
			nodeExe = resolveExecutable([]string{"node.exe", "node"})
		}
		if nodeExe == "" {
			base.Ready = false
			base.Reason = "未找到配套 Node.js 运行 Cursor CLI"
			base.FixHint = fixHint
			return base
		}
		var env []string
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			env = append(os.Environ(), "NODE_COMPILE_CACHE="+filepath.Join(local, "cursor-compile-cache"))
		}
		rawOut, cErr := sysutil.RunHiddenCombinedOutput(vCtx, nodeExe, []string{effective, "--version"}, "", env)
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
	var cliCandidates []string
	if runtime.GOOS == "windows" {
		cliCandidates = append(cliCandidates, "t3.cmd", "t3.exe", "t3")
		if home != "" {
			cliCandidates = append(cliCandidates,
				filepath.Join(home, ".t3", "bin", "t3.cmd"),
				filepath.Join(home, ".t3", "bin", "t3.exe"),
			)
		}
	} else {
		cliCandidates = append(cliCandidates, "t3")
		if home != "" {
			cliCandidates = append(cliCandidates,
				filepath.Join(home, ".t3", "bin", "t3"),
				filepath.Join(home, ".local", "bin", "t3"),
			)
		}
		cliCandidates = append(cliCandidates, "/opt/homebrew/bin/t3", "/usr/local/bin/t3")
	}
	cliPath := resolveExecutable(cliCandidates)

	exePath := ""
	if runtime.GOOS == "windows" {
		if local != "" {
			cand := filepath.Join(local, "Programs", "t3code", "T3 Code (Nightly).exe")
			if _, err := os.Stat(cand); err == nil {
				exePath = cand
			}
		}
	} else if runtime.GOOS == "darwin" {
		macApps := []string{
			"/Applications/T3 Code.app/Contents/MacOS/T3 Code",
			"/Applications/T3 Code (Nightly).app/Contents/MacOS/T3 Code (Nightly)",
		}
		if home != "" {
			macApps = append(macApps,
				filepath.Join(home, "Applications", "T3 Code.app", "Contents", "MacOS", "T3 Code"),
				filepath.Join(home, "Applications", "T3 Code (Nightly).app", "Contents", "MacOS", "T3 Code (Nightly)"),
			)
		}
		for _, cand := range macApps {
			if sysutil.IsExecutableFile(cand) {
				exePath = cand
				break
			}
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
		if runtime.GOOS == "windows" {
			base.Reason = "未检测到 T3 Code CLI（t3.cmd）或本地安装目录"
			base.FixHint = "请安装并打开一次 T3 Code 桌面端以生成 ~/.t3/bin/t3.cmd，或在设置中指定路径"
		} else {
			base.Reason = "未检测到 T3 Code CLI（t3）或本地安装目录"
			base.FixHint = "请安装并打开一次 T3 Code 桌面端以生成 ~/.t3/bin/t3，或在设置中指定路径"
		}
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
			asarCands := []string{
				filepath.Join(filepath.Dir(exePath), "resources", "server.asar"),
				filepath.Join(filepath.Dir(filepath.Dir(exePath)), "Resources", "server.asar"),
			}
			for _, asarPath := range asarCands {
				if info, sErr := os.Stat(asarPath); sErr == nil && !info.IsDir() {
					serverBin = filepath.Join(asarPath, "apps", "server", "dist", "bin.mjs")
					break
				}
			}
		}
		if (exePath != "" && serverBin != "") || cliPath != "" {
			vCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			var out string
			var err error
			if exePath != "" && serverBin != "" {
				// Prefer invoking the bundled Electron binary with ELECTRON_RUN_AS_NODE=1 directly instead of
				// spawning cmd.exe via t3.cmd on Windows startup (faster & eliminates batch wrapper overhead).
				env := append(os.Environ(), "ELECTRON_RUN_AS_NODE=1", "T3CODE_DESKTOP_CLI_LAUNCHER=1")
				var raw []byte
				raw, err = sysutil.RunHiddenCombinedOutput(vCtx, exePath, []string{serverBin, "--version"}, "", env)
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
	}
	return base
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
	didaURL := strings.TrimSpace(cfg.DidaEndpoint)
	yxURL := strings.TrimSpace(cfg.YunxiaoEndpoint)
	if yxURL == "" && strings.TrimSpace(cfg.YunxiaoToken) != "" {
		yxURL = domain.OfficialYunxiaoMCPEndpoint
	}
	// Skip re-parsing local ~/.gemini/config/mcp_config.json and ~/.claude.json when both endpoints are already configured.
	if didaURL == "" || yxURL == "" {
		detectedDidaURL, detectedYunxiaoURL := DiscoverLocalMCPEndpoints()
		if didaURL == "" {
			didaURL = detectedDidaURL
		}
		if yxURL == "" {
			yxURL = detectedYunxiaoURL
		}
	}
	yxLow := strings.ToLower(yxURL)
	yxIsOfficial := strings.HasPrefix(yxLow, "https://openapi-rdc.aliyuncs.com/ai/mcp") ||
		(strings.Contains(yxLow, ".devops.aliyuncs.com/ai/mcp") && strings.HasPrefix(yxLow, "https://"))

	sources := make([]domain.SourceStatus, 3)
	var jobs []domain.DingTalkJobHealth
	var wg sync.WaitGroup
	wg.Add(3)

	// 1. Yunxiao via official hosted MCP (PAT) or custom/local MCP gateway (skipped cleanly when disabled or unconfigured)
	go func() {
		defer wg.Done()
		yx := domain.SourceStatus{ID: "yunxiao", Name: "云效工作项", Endpoint: yxURL}
		if !cfg.EffectiveFeatures().YunxiaoSource {
			yx.Unconfigured = true
			yx.Detail = "当前模式已关闭云效同步"
		} else if yxURL == "" {
			yx.Unconfigured = true
			yx.Detail = "未接入（可选，可在「设置 → 云效」打开浏览器获取个人访问令牌粘贴直连）"
		} else if yxIsOfficial && strings.TrimSpace(cfg.YunxiaoToken) == "" {
			yx.Unconfigured = true
			yx.Detail = "尚未填写个人访问令牌，可在「设置 → 云效」一键打开浏览器获取后粘贴"
		} else {
			yxExtraHdr := ""
			if tok := strings.TrimSpace(cfg.YunxiaoToken); tok != "" {
				yxExtraHdr = "X-Yunxiao-Token: " + tok
			}
			if err := p.pingMCP(ctx, yxURL, cfg.YunxiaoToken, yxExtraHdr); err != nil {
				errLow := strings.ToLower(err.Error())
				if strings.Contains(errLow, "401") || strings.Contains(errLow, "403") || strings.Contains(errLow, "unauthorized") || strings.Contains(errLow, "forbidden") {
					yx.Reason = "云效个人访问令牌无效或已过期，请在「设置 → 云效」重新获取并粘贴令牌"
				} else {
					yx.Reason = fmt.Sprintf("云效连接未就绪：%v", err)
				}
				yx.LastError = err.Error()
			} else {
				yx.Ready = true
				if yxIsOfficial {
					yx.Detail = "云效官方 MCP 连通正常（个人访问令牌直连）"
				} else {
					yx.Detail = "云效 MCP 网关连通正常"
				}
			}
		}
		sources[0] = yx
	}()

	// 2. Dida365
	go func() {
		defer wg.Done()
		dida := domain.SourceStatus{ID: "dida365", Name: "滴答清单", Endpoint: didaURL}
		if !cfg.EffectiveFeatures().Dida365 {
			dida.Unconfigured = true
			dida.Detail = "当前模式已关闭滴答清单同步（可选插件）"
		} else if didaURL == "" {
			dida.Unconfigured = true
			dida.Detail = "未接入（可选，可在「设置 → 滴答清单」按需开启）"
		} else if strings.TrimSpace(cfg.DidaToken) == "" && strings.TrimSpace(cfg.DidaMCPHeaders) == "" && strings.HasPrefix(didaURL, "https://mcp.dida365.com") {
			dida.Ready = false
			dida.Unconfigured = true
			dida.Detail = "未接入（可选，可在「设置 → 滴答清单」一键浏览器授权或填入令牌）"
		} else if err := p.pingMCP(ctx, didaURL, cfg.DidaToken, cfg.DidaMCPHeaders); err != nil {
			errLow := strings.ToLower(err.Error())
			if strings.Contains(errLow, "429") || strings.Contains(errLow, "rate_limit") || strings.Contains(errLow, "rate limit") || strings.Contains(errLow, "too many requests") {
				dida.RateLimited = true
				dida.Reason = "滴答清单触发接口限流冷却中（令牌正常，无需重新授权，请稍后自动恢复）"
			} else if strings.Contains(errLow, "401") || strings.Contains(errLow, "403") || strings.Contains(errLow, "unauthorized") || strings.Contains(errLow, "token") {
				dida.Reason = "滴答授权令牌已失效或过期，请重新点击「浏览器一键授权登录滴答清单」"
			} else {
				dida.Reason = fmt.Sprintf("滴答清单连接未就绪：%v", err)
			}
			dida.LastError = err.Error()
		} else {
			dida.Ready = true
			dida.Detail = "滴答清单 MCP 连通正常"
		}
		sources[1] = dida
	}()

	// 3. DingTalk pipeline health (native StarHelm dws listener | legacy T3 Code | optional direct MCP)
	go func() {
		defer wg.Done()
		dt := domain.SourceStatus{ID: "dingtalk_t3", Name: "钉钉消息直收"}
		if cfg.DingTalkMode == "" || cfg.DingTalkMode == "native_dws" {
			customPath := strings.TrimSpace(cfg.DWSPath)
			dwsBin := ""
			if customPath != "" {
				if sysutil.IsExecutableFile(customPath) {
					dwsBin = customPath
				}
			} else {
				dwsBin = sysutil.FindDWSBinary("")
			}
			if dwsBin == "" {
				dt.Ready = false
				if customPath != "" {
					dt.Reason = "配置的 dws 路径无效或文件不存在：" + customPath
				} else {
					dt.Unconfigured = true
					dt.Detail = "未接入（可选，如需直收钉钉消息可在「设置 → 钉钉」一键安装）"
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
		sources[2] = dt
	}()

	wg.Wait()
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
		_ = resp.Body.Close()
	}()
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	trimmed := strings.TrimSpace(string(bodyBytes))
	if resp.StatusCode >= 400 {
		if trimmed != "" && len(trimmed) <= 180 {
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, trimmed)
		}
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	// Some MCP servers return HTTP 200 with a JSON-RPC error payload (e.g. -32001 Unauthorized),
	// either as plain JSON or wrapped inside an SSE (text/event-stream) event.
	payload := trimmed
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(contentType, "text/event-stream") || (!strings.HasPrefix(payload, "{") && strings.Contains(payload, "data:")) {
		if ssePayload := extractFirstSSEData(string(bodyBytes)); ssePayload != "" {
			payload = ssePayload
		}
	}
	if strings.HasPrefix(payload, "{") {
		var rpcErrCheck struct {
			Error *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(payload), &rpcErrCheck) == nil && rpcErrCheck.Error != nil {
			return fmt.Errorf("RPC %d: %s", rpcErrCheck.Error.Code, rpcErrCheck.Error.Message)
		}
	}
	return nil
}

// extractFirstSSEData extracts and joins consecutive `data:` lines from the first
// Server-Sent Events (SSE) event carrying data, stripping a single optional leading space after `data:`.
func extractFirstSSEData(raw string) string {
	normalized := strings.ReplaceAll(strings.TrimPrefix(raw, "\uFEFF"), "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	var dataLines []string
	for _, line := range lines {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			if len(dataLines) > 0 {
				break
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			val := line[len("data:"):]
			if strings.HasPrefix(val, " ") {
				val = val[1:]
			}
			dataLines = append(dataLines, val)
		}
	}
	return strings.TrimSpace(strings.Join(dataLines, "\n"))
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
			if sv, ok := servers["yunxiao"].(map[string]any); ok {
				if u, ok := sv["url"].(string); ok && strings.TrimSpace(u) != "" {
					yunxiaoURL = strings.TrimSpace(u)
				}
			}
		}
		if yunxiaoURL == "" {
			if sv, ok := servers["magpie"].(map[string]any); ok {
				if u, ok := sv["url"].(string); ok && strings.TrimSpace(u) != "" {
					yunxiaoURL = strings.TrimSpace(u)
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
		low := strings.ToLower(c)
		if runtime.GOOS != "windows" && (strings.HasSuffix(low, ".exe") || strings.HasSuffix(low, ".cmd") || strings.HasSuffix(low, ".bat")) {
			continue
		}
		if filepath.IsAbs(c) {
			if sysutil.IsExecutableFile(c) {
				return c
			}
			continue
		}
		if p, err := exec.LookPath(c); err == nil && p != "" {
			return p
		}
	}
	return ""
}

func runHiddenCmd(ctx context.Context, name string, args ...string) (string, error) {
	out, errOut, err := sysutil.RunHiddenProcess(ctx, name, args, "", nil, "")
	if len(errOut) > 0 {
		combined := make([]byte, 0, len(out)+len(errOut))
		combined = append(combined, out...)
		combined = append(combined, errOut...)
		return string(combined), err
	}
	return string(out), err
}

func runHiddenStdout(ctx context.Context, name string, args ...string) (string, error) {
	out, _, err := sysutil.RunHiddenProcess(ctx, name, args, "", nil, "")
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
