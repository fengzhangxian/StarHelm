package scheduler

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestLinkedContextLifecycleAndFeedToAgent(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "starhelm.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	sched := New(st, nil, sources.NewSyncer(st), nil, nil, nil)
	now := time.Now().UTC()
	yxTask := domain.Task{
		ID:          "yx_2041",
		Source:      domain.SourceYunxiao,
		SourceLabel: "WTFP-2041",
		Title:       "OONA 相似款连刷特征同步超时修复",
		Description: "检查 similarity_feature_sync 接口耗时",
		Status:      domain.StatusInbox,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := st.SaveTask(ctx, yxTask); err != nil {
		t.Fatalf("save yxTask: %v", err)
	}

	// 1. Cross-source DingTalk message mentioning WTFP-2041 auto-correlates as confirmed + highlights banner
	w := &dingTalkWorker{sched: sched}
	absorbed := w.correlateDingTalkEventToOtherTasks(ctx, domain.AppSettings{}, sources.DingTalkEventMeta{
		CID:      "cid_prod_grp",
		ConvName: "OONA 产品群",
		MsgID:    "msg_991",
		Sender:   "产品同学",
		Text:     "WTFP-2041 确认了，超时阈值先改成 3s",
	}, nil, now, true)
	if !absorbed {
		t.Fatalf("expected explicit WTFP-2041 message to be absorbed by cross-source correlation")
	}
	got, err := st.GetTask(ctx, yxTask.ID)
	if err != nil || got == nil {
		t.Fatalf("GetTask: %v", err)
	}
	if len(got.LinkedContexts) != 1 || got.LinkedContexts[0].State != "confirmed" || !got.SourceChanged {
		t.Fatalf("expected 1 confirmed linkedContext and SourceChanged=true, got %+v", got)
	}
	lcID := got.LinkedContexts[0].ID

	// 2. FeedLinkedContextToAgent on inbox task saves into ExtraNotes, stamps FedToAgentAt, and clears banner
	mode, fedCount, updated, err := sched.FeedLinkedContextToAgent(ctx, yxTask.ID, lcID)
	if err != nil || mode != "saved_to_notes" || fedCount != 1 {
		t.Fatalf("FeedLinkedContextToAgent: mode=%s fed=%d err=%v", mode, fedCount, err)
	}
	if !strings.Contains(updated.ExtraNotes, "超时阈值先改成 3s") || updated.LinkedContexts[0].FedToAgentAt == nil || updated.SourceChanged {
		t.Fatalf("unexpected task state after feeding: notes=%q fedAt=%v srcChanged=%v",
			updated.ExtraNotes, updated.LinkedContexts[0].FedToAgentAt, updated.SourceChanged)
	}

	// 3. Manual link + dismiss/unlink flow
	_, linked, err := sched.LinkContextToTask(ctx, yxTask.ID, domain.LinkedContext{
		Kind:      "yunxiao",
		SourceRef: "WTFP-2099",
		Title:     "关联下游验证单",
		Summary:   "确认回归测试",
	})
	if err != nil || linked.State != "confirmed" {
		t.Fatalf("LinkContextToTask failed: %+v err=%v", linked, err)
	}
	afterUnlink, err := sched.ResolveLinkedContext(ctx, yxTask.ID, linked.ID, "unlink")
	if err != nil {
		t.Fatalf("ResolveLinkedContext unlink failed: %v", err)
	}
	foundDismissed := false
	for _, lc := range afterUnlink.LinkedContexts {
		if lc.ID == linked.ID && lc.State == "dismissed" {
			foundDismissed = true
		}
	}
	if !foundDismissed {
		t.Fatalf("expected unlinked context to be marked dismissed, got %+v", afterUnlink.LinkedContexts)
	}
}
