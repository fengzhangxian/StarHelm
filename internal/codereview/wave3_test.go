package codereview

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestCodeReviewReconciliationRoundRobinNoStarvation(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	_, _ = st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		f := cur.EffectiveFeatures()
		f.CodeReview = true
		cur.Features = &f
		cr := domain.DefaultCodeReviewConfig()
		cur.CodeReview = &cr
		return nil
	})

	now := time.Now().UTC()
	details := make(map[string]CodeupMR, 12)
	for i := 1; i <= 12; i++ {
		lid := fmt.Sprintf("%d", 100+i)
		id := fmt.Sprintf("cr_%02d", i)
		item := domain.CodeReviewItem{
			ID:        id,
			OrgID:     "org1",
			RepoID:    "r1",
			RepoName:  "svc",
			LocalID:   lid,
			Title:     "MR " + lid,
			MRState:   "opened",
			Status:    domain.CRStatusAwaitingConfirm,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := st.UpsertCodeReview(ctx, item); err != nil {
			t.Fatalf("UpsertCodeReview %s: %v", id, err)
		}
		// First 8 stay opened on server (simulating permanent open MRs), while #9-#12 are merged!
		state := "opened"
		if i >= 9 {
			state = "merged"
		}
		details["r1#"+lid] = CodeupMR{
			OrgID: "org1", RepoID: "r1", RepoName: "svc", LocalID: lid,
			Title: "MR " + lid, State: state, UpdatedAt: now,
		}
	}

	mc := &mockCodeupClient{
		identity:  CodeupIdentity{OrgID: "org1", UserID: "u_me", UserName: "Me"},
		openMRs:   nil, // none in open assigned list -> all 12 eligible for reconciliation
		mrDetails: details,
	}
	mgr := NewManager(Options{
		Store:  st,
		Codeup: mc,
		RunAIFn: func(_ context.Context, _ domain.AppSettings, _ []domain.StationProbe, _ sources.HelperAIOptions) (string, string, error) {
			return `{"verdict":"pass","summary":"ok","findings":[]}`, "Mock", nil
		},
	})
	defer mgr.Close()

	// Poll 1: reconciles #1..#8 (all still opened)
	if _, err := mgr.SyncNow(ctx, true); err != nil {
		t.Fatalf("SyncNow #1: %v", err)
	}
	// Poll 2: round-robin cursor advances to #9..#12 -> MUST reconcile and close all 4 merged MRs!
	if _, err := mgr.SyncNow(ctx, true); err != nil {
		t.Fatalf("SyncNow #2: %v", err)
	}

	closedCount := 0
	for i := 9; i <= 12; i++ {
		it, err := st.GetCodeReview(ctx, fmt.Sprintf("cr_%02d", i))
		if err != nil || it == nil {
			t.Fatalf("GetCodeReview cr_%02d failed: %v", i, err)
		}
		if it.Status == domain.CRStatusClosed && it.MRState == "merged" {
			closedCount++
		}
	}
	if closedCount != 4 {
		t.Fatalf("expected all 4 MRs (#9-#12) reconciled via round-robin cursor without starvation, got %d", closedCount)
	}
}

func TestYunxiaoCodeupClientIdentityCacheAndParallelComments(t *testing.T) {
	var userCalls, commentCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if req.Method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": "2024-11-05"}})
			return
		}
		if req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var payload any
		switch {
		case strings.HasSuffix(req.Params.Name, "get_current_user"):
			userCalls.Add(1)
			payload = map[string]any{"id": "u_42", "name": "Tester", "organizationId": "org_1"}
		case strings.HasSuffix(req.Params.Name, "list_change_request_comments"):
			commentCalls.Add(1)
			time.Sleep(35 * time.Millisecond)
			ct := fmt.Sprint(req.Params.Arguments["commentType"])
			st := fmt.Sprint(req.Params.Arguments["state"])
			payload = []map[string]any{
				{"comment_biz_id": ct + "_" + st, "content": "note " + ct + " " + st, "state": st},
			}
		default:
			payload = map[string]any{}
		}
		b, _ := json.Marshal(payload)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": string(b)}}},
		})
	}))
	defer srv.Close()

	cli := NewYunxiaoCodeupClient()
	cfg := domain.AppSettings{
		YunxiaoEndpoint: srv.URL,
		YunxiaoToken:    "secret-token",
		YunxiaoOrgID:    "org_1",
	}

	// 1. Identity cache: 2nd ResolveIdentity hits 10m cache with 0 RPCs
	id1, err := cli.ResolveIdentity(context.Background(), cfg)
	if err != nil || id1.UserID != "u_42" {
		t.Fatalf("ResolveIdentity #1 failed: %+v err=%v", id1, err)
	}
	id2, err := cli.ResolveIdentity(context.Background(), cfg)
	if err != nil || id2 != id1 {
		t.Fatalf("ResolveIdentity #2 failed: %+v err=%v", id2, err)
	}
	if userCalls.Load() != 1 {
		t.Fatalf("expected 1 RPC for cached ResolveIdentity, got %d", userCalls.Load())
	}

	// 2. Parallel ListComments: 4x 35ms calls must complete in parallel (<115ms vs >=140ms serial)
	start := time.Now()
	cmts, err := cli.ListComments(context.Background(), cfg, "org_1", "r1", "10")
	elapsed := time.Since(start)
	if err != nil || len(cmts) != 4 {
		t.Fatalf("ListComments failed: len=%d err=%v", len(cmts), err)
	}
	if commentCalls.Load() != 4 {
		t.Fatalf("expected 4 comment RPCs, got %d", commentCalls.Load())
	}
	if elapsed >= 130*time.Millisecond {
		t.Fatalf("expected parallel ListComments (<130ms for 4x35ms RPCs), took %v", elapsed)
	}
}

type countingPatchSetClient struct {
	*mockCodeupClient
	psCalls atomic.Int32
}

func (c *countingPatchSetClient) ListPatchSets(ctx context.Context, cfg domain.AppSettings, orgID, repoID, localID string) ([]CodeupPatchSet, error) {
	c.psCalls.Add(1)
	return c.mockCodeupClient.ListPatchSets(ctx, cfg, orgID, repoID, localID)
}

func TestSyncNowSkipsPatchSetsForUnchangedMRsOnAutoPoll(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	_, _ = st.UpdateSettings(ctx, func(cur *domain.AppSettings) error {
		f := cur.EffectiveFeatures()
		f.CodeReview = true
		cur.Features = &f
		cr := domain.DefaultCodeReviewConfig()
		cur.CodeReview = &cr
		return nil
	})

	now := time.Now().UTC().Truncate(time.Second)
	mr := CodeupMR{
		OrgID: "org1", RepoID: "r1", RepoName: "svc", LocalID: "77",
		Title: "Optimize query", AuthorID: "u_dev", AuthorName: "Dev",
		SourceBranch: "feat/q", TargetBranch: "main", State: "opened", UpdatedAt: now,
	}
	base := &mockCodeupClient{
		identity: CodeupIdentity{OrgID: "org1", UserID: "u_me", UserName: "Me"},
		openMRs:  []CodeupMR{mr},
		mrDetails: map[string]CodeupMR{"r1#77": mr},
		patchSets: map[string][]CodeupPatchSet{
			"r1#77": {
				{BizID: "ps_t", VersionNo: 1, RefType: "MERGE_TARGET", CommitID: "base"},
				{BizID: "ps_s1", VersionNo: 2, RefType: "MERGE_SOURCE", CommitID: "head1"},
			},
		},
		diffs: map[string][]CodeupDiffFile{"r1": {{NewPath: "a.go", Diff: "@@ -1,1 +1,2 @@\n+x"}}},
	}
	cc := &countingPatchSetClient{mockCodeupClient: base}
	mgr := NewManager(Options{
		Store:  st,
		Codeup: cc,
		RunAIFn: func(_ context.Context, _ domain.AppSettings, _ []domain.StationProbe, _ sources.HelperAIOptions) (string, string, error) {
			return `{"verdict":"pass","summary":"ok","findings":[]}`, "Mock", nil
		},
	})
	defer mgr.Close()

	// 1. Initial sync fetches PatchSets once (wait briefly for initial queued review worker if any).
	if _, err := mgr.SyncNow(ctx, false); err != nil {
		t.Fatalf("SyncNow #1: %v", err)
	}
	if got := cc.psCalls.Load(); got < 1 {
		t.Fatalf("expected >=1 ListPatchSets call on initial sync, got %d", got)
	}
	// Mark item awaiting_confirm so background worker settles cleanly before measuring poll #2 & #3.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		items, _ := st.ListCodeReviews(ctx, 10)
		if len(items) > 0 && items[0].Status == domain.CRStatusAwaitingConfirm {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	beforePoll2 := cc.psCalls.Load()

	// 2. Immediate non-manual auto-poll with unchanged UpdatedAt SKIPS ListPatchSets!
	if _, err := mgr.SyncNow(ctx, false); err != nil {
		t.Fatalf("SyncNow #2: %v", err)
	}
	if got := cc.psCalls.Load(); got != beforePoll2 {
		t.Fatalf("expected 0 extra ListPatchSets calls on unchanged auto-poll, before=%d after=%d", beforePoll2, got)
	}

	// 3. Manual refresh still calls ListPatchSets (for immediate incremental push detection).
	if _, err := mgr.SyncNow(ctx, true); err != nil {
		t.Fatalf("SyncNow #3: %v", err)
	}
	if got := cc.psCalls.Load(); got != beforePoll2+1 {
		t.Fatalf("expected manual SyncNow to call ListPatchSets (+1), before=%d after=%d", beforePoll2, got)
	}
}

func BenchmarkCodeReviewListCommentsParallel(b *testing.B) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if req.Method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": "2024-11-05"}})
			return
		}
		if req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		ct := fmt.Sprint(req.Params.Arguments["commentType"])
		st := fmt.Sprint(req.Params.Arguments["state"])
		raw, _ := json.Marshal([]map[string]any{{"comment_biz_id": ct + "_" + st, "content": "c"}})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": string(raw)}}},
		})
	}))
	defer srv.Close()

	cli := NewYunxiaoCodeupClient()
	cfg := domain.AppSettings{YunxiaoEndpoint: srv.URL, YunxiaoToken: "tok", YunxiaoOrgID: "org1"}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = cli.ListComments(ctx, cfg, "org1", "r1", "10")
	}
}
