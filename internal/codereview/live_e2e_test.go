package codereview

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

// TestLiveYunxiaoCodeReviewDryRunE2E verifies the real Yunxiao Codeup MCP parsing,
// PatchSet resolution, unified diff annotation, and real AI review generation in
// strictly read-only `local_only` mode (NEVER writes comments or PASS to real Yunxiao).
// Run with: STARHELM_LIVE_CR_E2E=1 go test -v -count=1 -timeout 4m -run TestLiveYunxiaoCodeReviewDryRunE2E ./internal/codereview/...
func TestLiveYunxiaoCodeReviewDryRunE2E(t *testing.T) {
	if os.Getenv("STARHELM_LIVE_CR_E2E") != "1" {
		t.Skip("set STARHELM_LIVE_CR_E2E=1 to run live Yunxiao dry-run E2E")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	// Load real Yunxiao & repo settings READ-ONLY from local StarHelm DB (never mutate real DB).
	liveDB := filepath.Join(os.Getenv("LOCALAPPDATA"), "StarHelm", "Data", "starhelm.sqlite")
	roDB, err := sql.Open("sqlite", "file:"+filepath.ToSlash(liveDB)+"?mode=ro")
	if err != nil {
		t.Fatalf("open live db ro: %v", err)
	}
	defer roDB.Close()
	var cfgRaw string
	if err := roDB.QueryRow(`SELECT value_json FROM kv_settings WHERE key='app_settings'`).Scan(&cfgRaw); err != nil {
		t.Fatalf("read app_settings: %v", err)
	}
	var liveCfg domain.AppSettings
	if err := json.Unmarshal([]byte(cfgRaw), &liveCfg); err != nil {
		t.Fatalf("unmarshal app_settings: %v", err)
	}

	// Open an isolated temporary StarHelm store so live DB is untouched.
	tmpStore, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("tmp store.Open: %v", err)
	}
	defer tmpStore.Close()

	crCfg := domain.DefaultCodeReviewConfig()
	crCfg.WritebackMode = domain.CRWritebackLocalOnly // STRICTLY READ-ONLY DRY RUN!
	crCfg.AutoPollEnabled = false
	crCfg.MaxConcurrency = 2
	crCfg.Station = "agy"
	liveCfg.CodeReview = &crCfg
	f := liveCfg.EffectiveFeatures()
	f.CodeReview = true
	liveCfg.Features = &f
	if err := tmpStore.SaveSettings(ctx, liveCfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	cu := NewYunxiaoCodeupClient()
	ident, err := cu.ResolveIdentity(ctx, liveCfg)
	if err != nil {
		t.Fatalf("ResolveIdentity: %v", err)
	}
	t.Logf("Resolved Yunxiao Identity: org=%s user=%s (%s)", ident.OrgID, ident.UserID, ident.UserName)

	repos, err := cu.ListRepositories(ctx, liveCfg, ident.OrgID, "bffoona")
	if err != nil {
		t.Fatalf("ListRepositories(bffoona): %v", err)
	}
	t.Logf("Found %d repos matching 'bffoona'", len(repos))
	if len(repos) == 0 {
		t.Fatalf("expected at least 1 bffoona repo")
	}
	for i, r := range repos {
		if i < 3 {
			t.Logf("  repo[%d]: id=%s name=%s path=%s", i, r.ID, r.Name, r.PathWithNS)
		}
	}

	openMRs, err := cu.ListAssignedOpenMRs(ctx, liveCfg, ident.OrgID, ident.UserID, nil)
	if err != nil {
		t.Logf("ListAssignedOpenMRs warning: %v", err)
	} else {
		t.Logf("Open MRs assigned to me: %d", len(openMRs))
		for i, mr := range openMRs {
			if i < 5 {
				t.Logf("  assigned[%d]: %s #%s (%s -> %s) author=%s title=%q", i, mr.RepoName, mr.LocalID, mr.SourceBranch, mr.TargetBranch, mr.AuthorName, mr.Title)
			}
		}
	}

	// Probe stations so RunUnifiedHelperAI uses a real ready station.
	pr := probe.New()
	stations := pr.ProbeStations(ctx, liveCfg.StationOverrides)

	mgr := NewManager(Options{
		Store:  tmpStore,
		Codeup: cu,
		StationsFn: func() []domain.StationProbe {
			return stations
		},
		RunAIFn: func(rctx context.Context, rcfg domain.AppSettings, rst []domain.StationProbe, ropts sources.HelperAIOptions) (string, string, error) {
			t0 := time.Now()
			t.Logf("RunAIFn START: station=%q allowTools=%v workDir=%q promptChars=%d timeout=%s", ropts.PreferredEngine, ropts.AllowReadOnlyTools, ropts.WorkDir, len(ropts.UserPrompt), ropts.Timeout)
			raw, eng, rerr := sources.RunUnifiedHelperAI(rctx, rcfg, rst, ropts)
			t.Logf("RunAIFn END: elapsed=%s engine=%q outChars=%d err=%v", time.Since(t0).Round(time.Millisecond), eng, len(raw), rerr)
			return raw, eng, rerr
		},
	})
	defer mgr.Close()

	// Trigger a real dry-run review on `bffoona #245` (or fallback to first open assigned MR).
	targetInput := "bffoona #245"
	item, err := mgr.TriggerManualReview(ctx, targetInput, "", "")
	if err != nil && len(openMRs) > 0 {
		t.Logf("bffoona #245 unavailable (%v), falling back to %s #%s", err, openMRs[0].RepoName, openMRs[0].LocalID)
		item, err = mgr.TriggerManualReview(ctx, "", openMRs[0].RepoID, openMRs[0].LocalID)
	}
	if err != nil {
		t.Fatalf("TriggerManualReview failed: %v", err)
	}
	t.Logf("Triggered live dry-run review id=%s displayTitle=%q repo=%s #%s state=%s", item.ID, item.DisplayTitle, item.RepoName, item.LocalID, item.MRState)

	// Wait for real AI review completion.
	deadline := time.Now().Add(3 * time.Minute)
	var finalItem *domain.CodeReviewItem
	for time.Now().Before(deadline) {
		cur, _ := tmpStore.GetCodeReview(ctx, item.ID)
		if cur != nil && cur.Status != domain.CRStatusQueued && cur.Status != domain.CRStatusReviewing {
			finalItem = cur
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if finalItem == nil {
		t.Fatalf("live review timed out waiting for completion")
	}
	t.Logf("LIVE REVIEW DONE: status=%s verdict=%s engine=%q localRepo=%q dur=%dms files=%d (+%d/-%d) highRisk=%v flags=%v",
		finalItem.Status, finalItem.Verdict, finalItem.Engine, finalItem.InspectedLocalRepo, finalItem.DurationMs,
		finalItem.ChangedFiles, finalItem.AddedLines, finalItem.DeletedLines, finalItem.HighRisk, finalItem.RiskFlags)
	t.Logf("SUMMARY:\n%s", finalItem.Summary)
	for i, f := range finalItem.Findings {
		t.Logf("  FINDING #%d [%s] %s:%d (inlineValid=%v) %s — %s | fix=%s",
			i+1, f.Severity, f.FilePath, f.Line, f.InlineValid, f.Title, f.Detail, f.Suggestion)
	}

	if finalItem.Status == domain.CRStatusFailed {
		t.Fatalf("live review failed: %s", finalItem.ErrorMsg)
	}
	if finalItem.SubmittedOpinion != "" {
		t.Fatalf("SAFETY VIOLATION: local_only mode must never submit to Yunxiao, got opinion=%q", finalItem.SubmittedOpinion)
	}
	if finalItem.Status != domain.CRStatusAwaitingConfirm && finalItem.Status != domain.CRStatusClosed {
		t.Fatalf("expected awaiting_confirm (or closed if merged MR), got %s", finalItem.Status)
	}
}
