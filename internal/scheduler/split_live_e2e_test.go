package scheduler

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/store"
)

// TestLiveSplitAllSixStationsEndToEnd exercises real end-to-end SplitTaskProposalWithOptions calls
// across all 6 locally installed StarHelm stations (Claude Code, Codex, Antigravity, Orca, T3 Code, Cursor),
// including read-only code inspection (explicit repo + AI auto-detect) and multi-turn follow-up refinement.
// Gated by STARHELM_LIVE_SPLIT_E2E=1 so normal `go test` remains fast and offline.
func TestLiveSplitAllSixStationsEndToEnd(t *testing.T) {
	if os.Getenv("STARHELM_LIVE_SPLIT_E2E") != "1" {
		t.Skip("set STARHELM_LIVE_SPLIT_E2E=1 to run live 6-station E2E verification")
	}

	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	cfg := domain.DefaultSettings()
	cfg.Repos = []domain.RepoEntry{
		{Name: "starhelm", Path: `D:\mywork\starhelm`},
		{Name: "net-router", Path: `D:\mywork\net-router`},
	}
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	stations := probe.New().ProbeStations(ctx, cfg.StationOverrides)
	readyMap := map[domain.StationID]bool{}
	for _, sp := range stations {
		if sp.Ready {
			readyMap[sp.ID] = true
			t.Logf("READY station=%s name=%s models=%d subAgents=%d", sp.ID, sp.Name, len(sp.AvailableModels), len(sp.SubAgents))
		}
	}

	parent := domain.Task{
		ID:            "tsk_live_split_e2e",
		Source:        domain.SourceYunxiao,
		ExternalID:    "WTFP-E2E",
		SourceProject: "StarHelm",
		Title:         "AI 智能拆单支持多仓库只读查证与多轮追问调整",
		Description:   "在 starhelm 仓库的 internal/scheduler/intelligence.go 中，拆单需要支持用户多选代码仓或 AI 自动识别，并且支持基于上一轮结果的追问调整。仅后端和前端界面改动，不涉及 APP。",
		Status:        domain.StatusInbox,
	}
	if err := st.SaveTask(ctx, parent); err != nil {
		t.Fatal(err)
	}

	sched := New(st, nil, nil, nil, nil, nil)
	sched.stations = stations

	assertRealAI := func(t *testing.T, label string, prop domain.SubtaskSplitProposal, wantEngineSubstr string) {
		t.Helper()
		if strings.Contains(prop.Engine, "规则") || !strings.Contains(prop.Engine, wantEngineSubstr) {
			t.Fatalf("[%s] expected real AI engine containing %q, got engine=%q warnings=%+v", label, wantEngineSubstr, prop.Engine, prop.Warnings)
		}
		if !prop.CodeInspected {
			t.Fatalf("[%s] expected CodeInspected=true", label)
		}
		if len(prop.Items) == 0 {
			t.Fatalf("[%s] expected non-empty items", label)
		}
		t.Logf("[%s] PASS engine=%q inspected=%v items=%d rationale=%q", label, prop.Engine, prop.InspectedRepos, len(prop.Items), prop.Rationale)
	}

	// 1. Orca (Antigravity + gemini-4-neon-high + AI 自动识别) — exact screenshot scenario!
	t.Run("Orca_Antigravity_AutoDetect", func(t *testing.T) {
		if !readyMap[domain.StationOrca] || !readyMap[domain.StationAgy] {
			t.Skip("orca or agy not ready")
		}
		t0 := time.Now()
		prop, err := sched.SplitTaskProposalWithOptions(ctx, parent.ID, domain.SplitProposalOptions{
			UseAI:           true,
			Mode:            "requirement",
			InspectCode:     true,
			CodeInspectMode: "auto",
			Station:         "orca",
			SubAgent:        "antigravity",
			Model:           "gemini-4-neon-high",
		})
		if err != nil {
			t.Fatalf("Orca(Antigravity) error after %v: %v", time.Since(t0), err)
		}
		t.Logf("Orca(Antigravity) elapsed=%v", time.Since(t0).Round(time.Millisecond))
		assertRealAI(t, "Orca(Antigravity)", prop, "Orca (Antigravity)")
	})

	// 1b. Exact user screenshot real task (首页社区设置的活动标签下也需接入刷新推荐) with full 20+ real repos + Orca default sub-agent!
	t.Run("Real28RepoTask_OrcaDefault_AutoDetect", func(t *testing.T) {
		if !readyMap[domain.StationOrca] || !readyMap[domain.StationAgy] {
			t.Skip("orca or agy not ready")
		}
		if _, stErr := os.Stat(`D:\赢他科技\bffoona`); stErr != nil {
			t.Skip("real workspace D:\\赢他科技\\bffoona not present on host")
		}
		realRepos := []domain.RepoEntry{
			{Name: "apigw", Path: `D:\赢他科技\apigw`},
			{Name: "app-website-admin", Path: `D:\赢他科技\app-website-admin`},
			{Name: "appmng", Path: `D:\赢他科技\appmng`},
			{Name: "bffasl", Path: `D:\赢他科技\bffasl`},
			{Name: "bffchbed", Path: `D:\赢他科技\bffchbed`},
			{Name: "bffcrsmas", Path: `D:\赢他科技\bffcrsmas`},
			{Name: "bffnuqq", Path: `D:\赢他科技\bffnuqq`},
			{Name: "bffoona", Path: `D:\赢他科技\bffoona`},
			{Name: "bffwand", Path: `D:\赢他科技\bffwand`},
			{Name: "cif", Path: `D:\赢他科技\cif`},
			{Name: "commons", Path: `D:\赢他科技\commons`},
			{Name: "community", Path: `D:\赢他科技\community`},
			{Name: "decorbeauty", Path: `D:\赢他科技\decorbeauty`},
			{Name: "oona", Path: `D:\赢他科技\oona`},
			{Name: "oona-web", Path: `D:\赢他科技\oona-web`},
			{Name: "push_center", Path: `D:\赢他科技\push_center`},
			{Name: "赢他科技", Path: `D:\赢他科技`},
			{Name: "starhelm", Path: `D:\mywork\starhelm`},
			{Name: "net-router", Path: `D:\mywork\net-router`},
		}
		realCfg := cfg
		realCfg.Repos = realRepos
		if err := st.SaveSettings(ctx, realCfg); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.SaveSettings(ctx, cfg) }()

		realTask := domain.Task{
			ID:            "tsk_real_activity_tab",
			Source:        domain.SourceYunxiao,
			ExternalID:    "WTFP-ACT",
			SourceProject: "APP & Darwin",
			Title:         "首页社区设置的活动标签下也需接入刷新推荐",
			Description:   "当前：活动标签下的内容刷新后没有更新推荐，帖子仍保持固定位置\n期待：活动标签下的内容可做刷新推荐",
			Status:        domain.StatusInbox,
		}
		if err := st.SaveTask(ctx, realTask); err != nil {
			t.Fatal(err)
		}

		t0 := time.Now()
		prop, err := sched.SplitTaskProposalWithOptions(ctx, realTask.ID, domain.SplitProposalOptions{
			UseAI:           true,
			Mode:            "requirement",
			InspectCode:     true,
			CodeInspectMode: "auto",
			Station:         "orca",
			SubAgent:        "", // 跟随默认 (Antigravity) — exact screenshot setup!
			Model:           "gemini-4-neon-high",
		})
		if err != nil {
			t.Fatalf("Real28RepoTask error after %v: %v", time.Since(t0), err)
		}
		t.Logf("Real28RepoTask elapsed=%v engine=%q inspected=%v items=%d warnings=%v rationale=%q",
			time.Since(t0).Round(time.Millisecond), prop.Engine, prop.InspectedRepos, len(prop.Items), prop.Warnings, prop.Rationale)
		for idx, it := range prop.Items {
			t.Logf("  item #%d [%s/%s] %s | rationale=%s", idx+1, it.RoleLabel, it.OwnerScope, it.Title, it.Rationale)
		}
		assertRealAI(t, "Real28RepoTask_OrcaDefault", prop, "Orca (Antigravity)")
	})

	// 2. Direct Antigravity (gemini-4-neon-high + explicit repo)
	t.Run("Antigravity_Direct", func(t *testing.T) {
		if !readyMap[domain.StationAgy] {
			t.Skip("agy not ready")
		}
		t0 := time.Now()
		prop, err := sched.SplitTaskProposalWithOptions(ctx, parent.ID, domain.SplitProposalOptions{
			UseAI:           true,
			Mode:            "requirement",
			InspectCode:     true,
			CodeInspectMode: "repos",
			RepoPaths:       []string{`D:\mywork\starhelm`},
			Station:         "agy",
			Model:           "gemini-4-neon-high",
		})
		if err != nil {
			t.Fatalf("Antigravity error after %v: %v", time.Since(t0), err)
		}
		t.Logf("Antigravity elapsed=%v", time.Since(t0).Round(time.Millisecond))
		assertRealAI(t, "Antigravity", prop, "Antigravity")
	})

	// 3. Claude Code (Round 1 multi-repo + Round 2 multi-turn follow-up refinement)
	t.Run("Claude_MultiRepo_And_FollowUp", func(t *testing.T) {
		if !readyMap[domain.StationClaude] {
			t.Skip("claude not ready")
		}
		t0 := time.Now()
		prop1, err := sched.SplitTaskProposalWithOptions(ctx, parent.ID, domain.SplitProposalOptions{
			UseAI:           true,
			Mode:            "requirement",
			InspectCode:     true,
			CodeInspectMode: "repos",
			RepoPaths:       []string{`D:\mywork\starhelm`, `D:\mywork\net-router`},
			Station:         "claude",
		})
		if err != nil {
			t.Fatalf("Claude Round 1 error: %v", err)
		}
		t.Logf("Claude Round 1 elapsed=%v", time.Since(t0).Round(time.Millisecond))
		assertRealAI(t, "Claude R1", prop1, "Claude Code")

		// Round 2 follow-up refinement based on Round 1 output
		t1 := time.Now()
		prop2, err := sched.SplitTaskProposalWithOptions(ctx, parent.ID, domain.SplitProposalOptions{
			UseAI:           true,
			Mode:            "requirement",
			InspectCode:     false,
			Station:         "claude",
			ExtraPrompt:     "请基于上一轮结果合并为 1 条我本人负责的后端任务，并在标题开头加上 [P0]",
			DraftItems:      prop1.Items,
			DraftRationale:  prop1.Rationale,
			RevisionHistory: []domain.SplitRevisionTurn{{Round: 1, Prompt: "初始拆单", Rationale: prop1.Rationale}},
		})
		if err != nil {
			t.Fatalf("Claude Round 2 error: %v", err)
		}
		t.Logf("Claude Round 2 elapsed=%v engine=%q items=%d title0=%q", time.Since(t1).Round(time.Millisecond), prop2.Engine, len(prop2.Items), prop2.Items[0].Title)
		if !strings.Contains(prop2.Engine, "Claude Code") || len(prop2.Items) != 1 || !strings.Contains(prop2.Items[0].Title, "P0") {
			t.Fatalf("expected Round 2 follow-up to merge to 1 [P0] item, got engine=%q items=%+v", prop2.Engine, prop2.Items)
		}
	})

	// 4. Codex (read-only code inspection without approval failure or WindowsApps Error 5)
	t.Run("Codex_ReadOnly_CodeInspect", func(t *testing.T) {
		if !readyMap[domain.StationCodex] {
			t.Skip("codex not ready")
		}
		t0 := time.Now()
		prop, err := sched.SplitTaskProposalWithOptions(ctx, parent.ID, domain.SplitProposalOptions{
			UseAI:           true,
			Mode:            "requirement",
			InspectCode:     true,
			CodeInspectMode: "repos",
			RepoPaths:       []string{`D:\mywork\starhelm`},
			Station:         "codex",
		})
		if err != nil {
			t.Fatalf("Codex error after %v: %v", time.Since(t0), err)
		}
		t.Logf("Codex elapsed=%v", time.Since(t0).Round(time.Millisecond))
		assertRealAI(t, "Codex", prop, "Codex")
		if strings.Contains(prop.Rationale, "访问被拒") || strings.Contains(prop.Rationale, "审批") {
			t.Fatalf("Codex rationale still reports sandbox/approval failure: %q", prop.Rationale)
		}
	})

	// 5. T3 Code (custom sub-agent "magpie" resolved via Driver=claudeAgent)
	t.Run("T3Code_MagpieSubAgent", func(t *testing.T) {
		if !readyMap[domain.StationT3Code] || !readyMap[domain.StationClaude] {
			t.Skip("t3code or claude not ready")
		}
		t0 := time.Now()
		prop, err := sched.SplitTaskProposalWithOptions(ctx, parent.ID, domain.SplitProposalOptions{
			UseAI:           true,
			Mode:            "requirement",
			InspectCode:     true,
			CodeInspectMode: "repos",
			RepoPaths:       []string{`D:\mywork\starhelm`},
			Station:         "t3code",
			SubAgent:        "magpie",
		})
		if err != nil {
			t.Fatalf("T3Code(magpie) error after %v: %v", time.Since(t0), err)
		}
		t.Logf("T3Code(magpie) elapsed=%v", time.Since(t0).Round(time.Millisecond))
		assertRealAI(t, "T3Code(magpie)", prop, "T3 Code (Claude Code)")
	})

	// 6. Cursor — either succeeds if logged in, or surfaces real actionable auth error (never opaque "exit status 1")
	t.Run("Cursor_ErrorTransparencyOrSuccess", func(t *testing.T) {
		if !readyMap[domain.StationCursor] {
			t.Skip("cursor not ready")
		}
		t0 := time.Now()
		prop, err := sched.SplitTaskProposalWithOptions(ctx, parent.ID, domain.SplitProposalOptions{
			UseAI:           true,
			Mode:            "requirement",
			InspectCode:     true,
			CodeInspectMode: "repos",
			RepoPaths:       []string{`D:\mywork\starhelm`},
			Station:         "cursor",
		})
		if err != nil {
			t.Fatalf("Cursor error: %v", err)
		}
		t.Logf("Cursor elapsed=%v engine=%q warnings=%+v", time.Since(t0).Round(time.Millisecond), prop.Engine, prop.Warnings)
		if !strings.Contains(prop.Engine, "Cursor") {
			// If Cursor is not logged in, verify warning contains real error reason, not bare "exit status 1"
			joined := strings.Join(prop.Warnings, " | ")
			if strings.Contains(joined, "exit status 1") && !strings.Contains(strings.ToLower(joined), "auth") && !strings.Contains(strings.ToLower(joined), "login") {
				t.Fatalf("Cursor fallback warning should surface real error instead of opaque exit status 1, got: %q", joined)
			}
		}
	})
}
