package scheduler

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
)

type wave32OverlapMockAdapter struct {
	id string

	inFlight        atomic.Int32
	peakConcurrency atomic.Int32
	fetchCalls      atomic.Int32

	mu          sync.Mutex
	tasks       []domain.Task
	enteredCh   chan struct{}
	releaseCh   chan struct{}
	enterOnce   sync.Once
	fetchDelay  time.Duration
	blockFirst  bool
	commentHook func(ctx context.Context)
	splitHook   func(ctx context.Context)
}

func (a *wave32OverlapMockAdapter) ID() string   { return a.id }
func (a *wave32OverlapMockAdapter) Name() string { return a.id }

func (a *wave32OverlapMockAdapter) FetchOpen(ctx context.Context, _ domain.AppSettings) (sources.FetchResult, error) {
	cur := a.inFlight.Add(1)
	for {
		prev := a.peakConcurrency.Load()
		if cur <= prev || a.peakConcurrency.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer a.inFlight.Add(-1)

	callNum := a.fetchCalls.Add(1)

	a.mu.Lock()
	block := a.blockFirst && callNum == 1
	entered := a.enteredCh
	release := a.releaseCh
	delay := a.fetchDelay
	tasks := append([]domain.Task(nil), a.tasks...)
	a.mu.Unlock()

	if block {
		if entered != nil {
			a.enterOnce.Do(func() { close(entered) })
		}
		if release != nil {
			select {
			case <-release:
			case <-ctx.Done():
				return sources.FetchResult{}, ctx.Err()
			}
		}
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return sources.FetchResult{}, ctx.Err()
		}
	}
	return sources.FetchResult{Tasks: tasks, Complete: true}, nil
}

func (a *wave32OverlapMockAdapter) Writeback(_ context.Context, _ domain.AppSettings, _ domain.Task, _ string) (string, error) {
	return "", nil
}

func (a *wave32OverlapMockAdapter) CreateRemoteTask(_ context.Context, _ domain.AppSettings, t domain.Task) (domain.Task, error) {
	return t, nil
}

func (a *wave32OverlapMockAdapter) UpdateRemoteTask(_ context.Context, _ domain.AppSettings, _ domain.Task) error {
	return nil
}

func (a *wave32OverlapMockAdapter) FetchComments(ctx context.Context, _ domain.AppSettings, _ domain.Task) ([]domain.TaskComment, error) {
	a.mu.Lock()
	hook := a.commentHook
	a.mu.Unlock()
	if hook != nil {
		hook(ctx)
	}
	return nil, nil
}

func (a *wave32OverlapMockAdapter) FetchSplitContext(_ context.Context, _ domain.AppSettings, _ domain.Task) sources.YunxiaoSplitContext {
	return sources.YunxiaoSplitContext{}
}

func (a *wave32OverlapMockAdapter) CreateLinkedSubWorkItem(_ context.Context, _ domain.AppSettings, _ domain.Task, _ sources.CreateLinkedWorkItemRequest) (sources.CreateLinkedWorkItemResult, error) {
	return sources.CreateLinkedWorkItemResult{}, nil
}

func (a *wave32OverlapMockAdapter) LinkWorkItemDependency(_ context.Context, _ domain.AppSettings, _, _, _ string) error {
	return nil
}

func (a *wave32OverlapMockAdapter) RefreshSplitChildrenStatuses(ctx context.Context, _ domain.AppSettings, _ string, _ []domain.SplitChildRecord) map[string]sources.SplitChildStatusUpdate {
	a.mu.Lock()
	hook := a.splitHook
	a.mu.Unlock()
	if hook != nil {
		hook(ctx)
	}
	return nil
}

func TestWave32SyncSourcesAndSyncSourceByIDNoOverlap(t *testing.T) {
	t.Run("SyncSourceByID_in_flight_blocks_overlap_with_SyncSources", func(t *testing.T) {
		ctx := context.Background()
		dida := &wave32OverlapMockAdapter{
			id:         "dida365",
			blockFirst: true,
			enteredCh:  make(chan struct{}),
			releaseCh:  make(chan struct{}),
		}
		yx := &wave32OverlapMockAdapter{id: "yunxiao"}
		sched, st, _ := newMultiHostTestScheduler(t, nil, dida, yx)

		cfg := domain.DefaultSettings()
		cfg.Features = &domain.FeatureFlags{Dida365: true, YunxiaoSource: true}
		if err := st.SaveSettings(ctx, cfg); err != nil {
			t.Fatalf("SaveSettings: %v", err)
		}

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			sched.SyncSourceByID(ctx, "dida365")
		}()

		select {
		case <-dida.enteredCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for SyncSourceByID to enter FetchOpen")
		}

		// Launch manual SyncSources while SyncSourceByID holds dida365.
		wg.Add(1)
		go func() {
			defer wg.Done()
			sched.SyncSources(ctx)
		}()

		// Give SyncSources time to reach dida365; peak concurrency must stay 1.
		time.Sleep(50 * time.Millisecond)
		if got := dida.peakConcurrency.Load(); got != 1 {
			t.Fatalf("expected dida365 peakConcurrency=1 while SyncSourceByID in flight, got %d", got)
		}

		close(dida.releaseCh)
		wg.Wait()

		if got := dida.peakConcurrency.Load(); got != 1 {
			t.Fatalf("expected dida365 peakConcurrency=1 after both complete, got %d", got)
		}
		if got := dida.fetchCalls.Load(); got != 2 {
			t.Fatalf("expected both SyncSourceByID and manual SyncSources to run sequentially (fetchCalls=2), got %d", got)
		}
	})

	t.Run("SyncSources_in_flight_skips_concurrent_SyncSourceByID", func(t *testing.T) {
		ctx := context.Background()
		dida := &wave32OverlapMockAdapter{
			id:         "dida365",
			blockFirst: true,
			enteredCh:  make(chan struct{}),
			releaseCh:  make(chan struct{}),
		}
		sched, st, _ := newMultiHostTestScheduler(t, nil, dida)

		cfg := domain.DefaultSettings()
		cfg.Features = &domain.FeatureFlags{Dida365: true}
		if err := st.SaveSettings(ctx, cfg); err != nil {
			t.Fatalf("SaveSettings: %v", err)
		}

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			sched.SyncSources(ctx)
		}()

		select {
		case <-dida.enteredCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for SyncSources to enter FetchOpen")
		}

		// Concurrent SyncSourceByID calls must return immediately without overlapping.
		var bgWG sync.WaitGroup
		for i := 0; i < 4; i++ {
			bgWG.Add(1)
			go func() {
				defer bgWG.Done()
				sched.SyncSourceByID(ctx, "dida365")
			}()
		}
		bgDone := make(chan struct{})
		go func() {
			bgWG.Wait()
			close(bgDone)
		}()

		select {
		case <-bgDone:
		case <-time.After(2 * time.Second):
			t.Fatal("expected concurrent SyncSourceByID calls to skip without blocking")
		}

		close(dida.releaseCh)
		wg.Wait()

		if got := dida.peakConcurrency.Load(); got != 1 {
			t.Fatalf("expected dida365 peakConcurrency=1, got %d", got)
		}
		if got := dida.fetchCalls.Load(); got != 1 {
			t.Fatalf("expected exactly 1 FetchOpen from SyncSources, got %d", got)
		}
	})

	t.Run("Syncer_direct_SyncAllWithNew_and_SyncByIDWithChanges_no_overlap", func(t *testing.T) {
		ctx := context.Background()
		dida := &wave32OverlapMockAdapter{
			id:         "dida365",
			blockFirst: true,
			enteredCh:  make(chan struct{}),
			releaseCh:  make(chan struct{}),
		}
		sched, st, _ := newMultiHostTestScheduler(t, nil, dida)
		cfg := domain.DefaultSettings()
		cfg.Features = &domain.FeatureFlags{Dida365: true}
		_ = st.SaveSettings(ctx, cfg)

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = sched.syncer.SyncAllWithNew(ctx, cfg)
		}()

		select {
		case <-dida.enteredCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for SyncAllWithNew to enter FetchOpen")
		}

		_, _, _, ok := sched.syncer.SyncByIDWithChanges(ctx, cfg, "dida365")
		if ok {
			t.Fatal("expected direct SyncByIDWithChanges to skip (ok=false) while SyncAllWithNew holds adapter slot")
		}

		close(dida.releaseCh)
		wg.Wait()

		if got := dida.peakConcurrency.Load(); got != 1 {
			t.Fatalf("expected direct Syncer peakConcurrency=1, got %d", got)
		}
	})
}

func TestWave32SyncSourcesMergeStatusByIDPreservesFresher(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	staleAt := now.Add(-5 * time.Minute)
	fresherAt := now.Add(5 * time.Minute)

	dida := &wave32OverlapMockAdapter{
		id: "dida365",
		tasks: []domain.Task{
			{Source: domain.SourceDida, ExternalID: "d-1", Title: "Dida 1", Status: domain.StatusInbox},
			{Source: domain.SourceDida, ExternalID: "d-2", Title: "Dida 2", Status: domain.StatusInbox},
		},
	}
	yx := &wave32OverlapMockAdapter{
		id: "yunxiao",
		tasks: []domain.Task{
			{Source: domain.SourceYunxiao, ExternalID: "y-1", Title: "YX 1", Status: domain.StatusInbox},
		},
	}
	sched, st, _ := newMultiHostTestScheduler(t, nil, dida, yx)

	cfg := domain.DefaultSettings()
	cfg.Features = &domain.FeatureFlags{Dida365: true, YunxiaoSource: true}
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	// Pre-populate sourceStatus with:
	// - stale dida365 (should be overwritten by SyncSources)
	// - fresher yunxiao (should be preserved by merge-by-ID)
	// - independent custom adapter (must NOT be dropped by wholesale slice replacement)
	sched.mu.Lock()
	sched.sourceStatus = []domain.SourceStatus{
		{ID: "dida365", Name: "dida365", Ready: true, ItemCount: 1, LastSuccessAt: &staleAt, Detail: "stale-dida"},
		{ID: "yunxiao", Name: "yunxiao", Ready: true, ItemCount: 99, LastSuccessAt: &fresherAt, Detail: "fresher-yx"},
		{ID: "custom_other", Name: "Custom", Ready: true, ItemCount: 7, Detail: "keep-me"},
	}
	sched.mu.Unlock()

	got := sched.SyncSources(ctx)
	byID := make(map[string]domain.SourceStatus, len(got))
	for _, s := range got {
		byID[s.ID] = s
	}

	if d, ok := byID["dida365"]; !ok || d.ItemCount != 2 || d.Detail == "stale-dida" {
		t.Fatalf("expected dida365 to be updated to 2 items, got %+v", d)
	}
	if y, ok := byID["yunxiao"]; !ok || y.ItemCount != 99 || y.Detail != "fresher-yx" {
		t.Fatalf("expected fresher yunxiao status to be preserved, got %+v", y)
	}
	if other, ok := byID["custom_other"]; !ok || other.ItemCount != 7 || other.Detail != "keep-me" {
		t.Fatalf("expected unrelated adapter custom_other to be preserved, got %+v", other)
	}
	if _, ok := byID["dingtalk_t3"]; !ok {
		t.Fatalf("expected dingtalk_t3 to be merged into sourceStatus, got %+v", got)
	}

	// Verify disabling an adapter (LastSuccessAt == nil, Unconfigured == true) still replaces a previously healthy status.
	mergedDisabled := mergeSourceStatusesByID(
		[]domain.SourceStatus{{ID: "yunxiao", Ready: true, ItemCount: 99, LastSuccessAt: &fresherAt}},
		[]domain.SourceStatus{{ID: "yunxiao", Unconfigured: true, Detail: "disabled"}},
	)
	if len(mergedDisabled) != 1 || !mergedDisabled[0].Unconfigured || mergedDisabled[0].Ready {
		t.Fatalf("expected Unconfigured status to replace previously healthy status, got %+v", mergedDisabled)
	}
}

func TestWave32SyncSourcesDetachedPostSyncContext(t *testing.T) {
	ctx := context.Background()

	commentDone := make(chan error, 1)
	splitDone := make(chan error, 1)
	commentHasDeadline := atomic.Bool{}
	splitHasDeadline := atomic.Bool{}

	yx := &wave32OverlapMockAdapter{
		id: "yunxiao",
		tasks: []domain.Task{
			{
				Source:      domain.SourceYunxiao,
				SourceOrgID: "org-1",
				ExternalID:  "YX-501",
				Title:       "Detached post-sync test",
				Status:      domain.StatusInbox,
			},
		},
		commentHook: func(c context.Context) {
			// Wait past the caller's immediate cancel() to ensure postCtx remains live.
			time.Sleep(40 * time.Millisecond)
			if dl, ok := c.Deadline(); ok && time.Until(dl) > 0 && time.Until(dl) <= 46*time.Second {
				commentHasDeadline.Store(true)
			}
			select {
			case commentDone <- c.Err():
			default:
			}
		},
		splitHook: func(c context.Context) {
			time.Sleep(40 * time.Millisecond)
			if dl, ok := c.Deadline(); ok && time.Until(dl) > 0 && time.Until(dl) <= 46*time.Second {
				splitHasDeadline.Store(true)
			}
			select {
			case splitDone <- c.Err():
			default:
			}
		},
	}
	sched, st, _ := newMultiHostTestScheduler(t, nil, yx)

	bgCtx, bgCancel := context.WithCancel(context.Background())
	defer bgCancel()
	sched.mu.Lock()
	sched.bgCtx = bgCtx
	sched.mu.Unlock()

	cfg := domain.DefaultSettings()
	cfg.Features = &domain.FeatureFlags{Dida365: false, YunxiaoSource: true}
	cfg.YunxiaoToken = "fake-token"
	cfg.YunxiaoOrgID = "org-1"
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	now := time.Now().UTC()
	if err := st.SaveTask(ctx, domain.Task{
		ID:          "yx-detached-1",
		Source:      domain.SourceYunxiao,
		SourceOrgID: "org-1",
		ExternalID:  "YX-501",
		Title:       "Detached post-sync test",
		Status:      domain.StatusInbox,
		SplitChildren: []domain.SplitChildRecord{
			{ID: "ch-1", Title: "Subtask 1", YunxiaoID: "YX-502", YunxiaoOrgID: "org-1"},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// Simulate service.go's `case "syncSources"`: request-scoped ctx canceled immediately on return.
	reqCtx, reqCancel := context.WithTimeout(context.Background(), 45*time.Second)
	_ = sched.SyncSources(reqCtx)
	reqCancel()

	select {
	case err := <-commentDone:
		if err != nil {
			t.Fatalf("expected detached comment refresh ctx to remain live after reqCancel, got err=%v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for post-sync checkYunxiaoComments to run")
	}
	select {
	case err := <-splitDone:
		if err != nil {
			t.Fatalf("expected detached split refresh ctx to remain live after reqCancel, got err=%v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for post-sync RefreshTrackedSplitParents to run")
	}

	if !commentHasDeadline.Load() {
		t.Fatal("expected checkYunxiaoComments detached context to carry a bounded <=45s deadline")
	}
	if !splitHasDeadline.Load() {
		t.Fatal("expected RefreshTrackedSplitParents detached context to carry a bounded <=45s deadline")
	}

	// Verify detachedPostSyncContext honors bgCtx cancellation and falls back to Background when bgCtx == nil.
	pCtx, pCancel := sched.detachedPostSyncContext(45 * time.Second)
	defer pCancel()
	bgCancel()
	if pCtx.Err() == nil {
		t.Fatal("expected detachedPostSyncContext to cancel when scheduler bgCtx is canceled")
	}

	sched.mu.Lock()
	sched.bgCtx = nil
	sched.mu.Unlock()
	fallbackCtx, fallbackCancel := sched.detachedPostSyncContext(45 * time.Second)
	defer fallbackCancel()
	if fallbackCtx.Err() != nil {
		t.Fatalf("expected detachedPostSyncContext fallback to be live when bgCtx==nil, got %v", fallbackCtx.Err())
	}
	if _, ok := fallbackCtx.Deadline(); !ok {
		t.Fatal("expected detachedPostSyncContext fallback to have a deadline")
	}
}
