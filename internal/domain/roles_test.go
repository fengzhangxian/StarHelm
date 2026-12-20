package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRoleProfilesAndFeatures(t *testing.T) {
	dev := FeaturesForRole(RoleDev)
	if !dev.CLIStations || !dev.CodeWorkspace || !dev.TerminalView || !dev.GitWorkbench || !dev.YunxiaoSource || !dev.DevOpsPipeline || !dev.CloudAIStation {
		t.Fatalf("expected RoleDev to enable all capabilities, got %+v", dev)
	}

	ops := FeaturesForRole(RoleOps)
	if !ops.CloudAIStation || ops.CLIStations || ops.CodeWorkspace || ops.TerminalView || ops.GitWorkbench || ops.YunxiaoSource || ops.DevOpsPipeline {
		t.Fatalf("expected RoleOps to enable only CloudAIStation, got %+v", ops)
	}

	pm := FeaturesForRole(RolePM)
	if !pm.CloudAIStation || !pm.YunxiaoSource || pm.CodeWorkspace || pm.GitWorkbench || pm.CLIStations || pm.TerminalView {
		t.Fatalf("unexpected RolePM flags: %+v", pm)
	}

	qa := FeaturesForRole(RoleQA)
	if !qa.CloudAIStation || !qa.YunxiaoSource || qa.CodeWorkspace || qa.GitWorkbench || qa.CLIStations {
		t.Fatalf("unexpected RoleQA flags: %+v", qa)
	}

	for _, r := range []RoleProfile{RoleDev, RoleQA, RolePM, RoleOps} {
		if len(DefaultPromptTemplatesForRole(r)) < 3 {
			t.Fatalf("expected >= 3 starter prompt templates for %s", r)
		}
		if strings.TrimSpace(DefaultCloudAISystemPromptForRole(r)) == "" {
			t.Fatalf("expected non-empty Cloud AI system prompt for %s", r)
		}
	}
}

func TestEffectiveCloudAgentConfigAndLegacyFallback(t *testing.T) {
	cfg := DefaultSettings()
	cfg.RoleProfile = RolePM
	cfg.PolishBaseURL = "https://gateway.example.com/v1"
	cfg.PolishAPIKey = "sk-legacy-key"
	cfg.PolishModel = "gpt-4o-mini"

	ca, ready := cfg.EffectiveCloudAgentConfig()
	if !ready || ca.ToolsEnabled || ca.BaseURL != "https://gateway.example.com/v1" || ca.APIKey != "sk-legacy-key" || ca.Model != "gpt-4o-mini" {
		t.Fatalf("expected legacy Polish fallback to populate Cloud AI cleanly, got ready=%v ca=%+v", ready, ca)
	}
	if !strings.Contains(ca.SystemPrompt, "产品") {
		t.Fatalf("expected PM default system prompt, got %q", ca.SystemPrompt)
	}

	cfg.CloudAIProtocol = "anthropic"
	cfg.CloudAIBaseURL = "https://claude-proxy.example.com"
	cfg.CloudAIAPIKey = "sk-cloud-key"
	cfg.CloudAIModel = "claude-sonnet-4"
	ca2, ready2 := cfg.EffectiveCloudAgentConfig()
	if !ready2 || ca2.Protocol != "anthropic" || ca2.BaseURL != "https://claude-proxy.example.com" || ca2.APIKey != "sk-cloud-key" || ca2.Model != "claude-sonnet-4" {
		t.Fatalf("expected explicit CloudAI fields to take precedence, got ready=%v ca=%+v", ready2, ca2)
	}
}

func TestSanitizedTeamPresetStripsPersonalSecretsAndAppliesCleanly(t *testing.T) {
	src := DefaultSettings()
	src.RoleProfile = RoleDev
	src.DidaToken = "personal-dida-secret"
	src.YunxiaoToken = "personal-yx-secret"
	src.DingTalkToken = "personal-dt-secret"
	src.DingTalkAppSecret = "personal-dt-app-secret"
	src.YunxiaoEndpoint = "http://127.0.0.1:3425/mcp/personal"
	src.YunxiaoOrgID = "org-company-1"
	src.DefaultWorkspace = "D:/personal/code"
	src.Repos = []RepoEntry{{Name: "secret-repo", Path: "D:/personal/code", IsGit: true}}
	src.CloudAIBaseURL = "https://ai.company.example/v1"
	src.CloudAIAPIKey = "team-gateway-key"
	src.CloudAIModel = "deepseek-chat"
	src.DingTalkIgnoreGroups = []string{"闲聊群"}

	// Default export (includeSharedKey=false) MUST NOT leak ANY secret or localhost URL
	presetNoKey := BuildSanitizedTeamPreset(src, "运营协作包", RoleOps, false)
	rawBytes, _ := json.Marshal(presetNoKey)
	rawStr := string(rawBytes)
	for _, forbidden := range []string{"personal-dida-secret", "personal-yx-secret", "personal-dt-secret", "personal-dt-app-secret", "team-gateway-key", "127.0.0.1", "D:/personal/code", "secret-repo"} {
		if strings.Contains(rawStr, forbidden) {
			t.Fatalf("sanitized preset unexpectedly leaked %q:\n%s", forbidden, rawStr)
		}
	}
	if presetNoKey.DefaultRole != RoleOps || presetNoKey.CloudAIBaseURL != "https://ai.company.example/v1" || presetNoKey.YunxiaoOrgID != "org-company-1" {
		t.Fatalf("unexpected preset metadata: %+v", presetNoKey)
	}

	// Opt-in shared gateway key export includes ONLY the shared gateway key (still strips personal tokens)
	presetWithKey := BuildSanitizedTeamPreset(src, "运营协作包", RoleOps, true)
	if !presetWithKey.IncludeSharedAPIKey || presetWithKey.SharedCloudAIAPIKey != "team-gateway-key" {
		t.Fatalf("expected opt-in shared gateway key, got %+v", presetWithKey)
	}

	// Applying preset onto a teammate preserves their personal tokens while switching role & Cloud AI
	mate := DefaultSettings()
	mate.DidaToken = "mate-own-dida-token"
	ApplyTeamPreset(&mate, presetWithKey, "")
	if mate.DidaToken != "mate-own-dida-token" {
		t.Fatalf("ApplyTeamPreset clobbered teammate DidaToken: %q", mate.DidaToken)
	}
	if mate.RoleProfile != RoleOps || mate.EffectiveFeatures().CodeWorkspace || !mate.EffectiveFeatures().CloudAIStation {
		t.Fatalf("unexpected teammate role/features after ApplyTeamPreset: role=%s feats=%+v", mate.RoleProfile, mate.EffectiveFeatures())
	}
	if mate.DefaultWorkspace != "__noncode__" || mate.CloudAIAPIKey != "team-gateway-key" {
		t.Fatalf("expected __noncode__ workspace and shared AI key, got ws=%q key=%q", mate.DefaultWorkspace, mate.CloudAIAPIKey)
	}

	for _, r := range []RoleProfile{RoleOps, RolePM, RoleQA, RoleDev} {
		sample := SampleTaskForRole(r)
		if sample.Status != StatusInbox || sample.Title == "" || sample.Description == "" || len(sample.Tags) == 0 || sample.Tags[0] != "示例任务" {
			t.Fatalf("invalid sample task for %s: %+v", r, sample)
		}
	}
}

func TestRoleDefaultStreamView(t *testing.T) {
	// NormalizeStreamViewMode
	cases := map[string]string{
		"":        "auto",
		"  ":      "auto",
		"auto":    "auto",
		"AUTO":    "auto",
		"unknown": "auto",
		"term":    "term",
		" TERM ":  "term",
		"steps":   "steps",
		"Steps":   "steps",
		"raw":     "raw",
		" RAW ":   "raw",
	}
	for in, want := range cases {
		if got := NormalizeStreamViewMode(in); got != want {
			t.Fatalf("NormalizeStreamViewMode(%q) = %q, want %q", in, got, want)
		}
	}

	// DefaultStreamViewForRole
	if got := DefaultStreamViewForRole(RoleDev); got != "term" {
		t.Fatalf("DefaultStreamViewForRole(RoleDev) = %q, want term", got)
	}
	for _, r := range []RoleProfile{RoleQA, RolePM, RoleOps} {
		if got := DefaultStreamViewForRole(r); got != "steps" {
			t.Fatalf("DefaultStreamViewForRole(%s) = %q, want steps", r, got)
		}
	}
	if got := DefaultStreamViewForRole(RoleCustom); got != "term" {
		t.Fatalf("DefaultStreamViewForRole(RoleCustom) = %q, want term", got)
	}

	// EffectiveDefaultStreamView in auto mode follows role/features
	devCfg := DefaultSettings()
	devCfg.RoleProfile = RoleDev
	if got := devCfg.EffectiveDefaultStreamView(); got != "term" {
		t.Fatalf("auto RoleDev EffectiveDefaultStreamView = %q, want term", got)
	}
	for _, r := range []RoleProfile{RolePM, RoleQA, RoleOps} {
		c := DefaultSettings()
		c.RoleProfile = r
		c.DefaultStreamView = "auto"
		if got := c.EffectiveDefaultStreamView(); got != "steps" {
			t.Fatalf("auto %s EffectiveDefaultStreamView = %q, want steps", r, got)
		}
	}

	// Forced overrides win over role profile
	devCfg.DefaultStreamView = "steps"
	if got := devCfg.EffectiveDefaultStreamView(); got != "steps" {
		t.Fatalf("forced steps on RoleDev = %q, want steps", got)
	}

	pmCfg := DefaultSettings()
	pmCfg.RoleProfile = RolePM
	pmCfg.DefaultStreamView = "term"
	if got := pmCfg.EffectiveDefaultStreamView(); got != "term" {
		t.Fatalf("forced term on RolePM = %q, want term", got)
	}

	pmCfg.DefaultStreamView = "raw"
	if got := pmCfg.EffectiveDefaultStreamView(); got != "raw" {
		t.Fatalf("forced raw on RolePM = %q, want raw", got)
	}

	// TeamPreset preserves DefaultStreamView across export & apply
	src := DefaultSettings()
	src.RoleProfile = RoleDev
	src.DefaultStreamView = "steps"
	preset := BuildSanitizedTeamPreset(src, "默认对话流预设", RoleDev, false)
	if preset.DefaultStreamView != "steps" {
		t.Fatalf("expected preset DefaultStreamView=steps, got %q", preset.DefaultStreamView)
	}

	mate := DefaultSettings()
	mate.RoleProfile = RoleDev
	ApplyTeamPreset(&mate, preset, "")
	if mate.DefaultStreamView != "steps" || mate.EffectiveDefaultStreamView() != "steps" {
		t.Fatalf("ApplyTeamPreset did not preserve DefaultStreamView: raw=%q eff=%q", mate.DefaultStreamView, mate.EffectiveDefaultStreamView())
	}
}
