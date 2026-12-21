package scheduler

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestWave38BuildDingTalkReplyDedupKeyDistinctTargetsAndPastedImages(t *testing.T) {
	base := domain.DingTalkReplyRequest{
		TaskID:     "task-w38",
		TargetMode: "group",
		Target:     "研发群A",
		TargetID:   "cidA",
		RefMsgID:   "msg-1",
		Content:    "已修复，请验证",
	}

	// 1. Distinct targets with identical text produce distinct dedup keys.
	otherGroup := base
	otherGroup.Target = "研发群B"
	otherGroup.TargetID = "cidB"
	kA := buildDingTalkReplyDedupKey("yunxiao:org-1:YX-38", base)
	kB := buildDingTalkReplyDedupKey("yunxiao:org-1:YX-38", otherGroup)
	if kA == kB {
		t.Fatalf("expected distinct dedup keys for different groups, both got %q", kA)
	}

	dmTarget := base
	dmTarget.TargetMode = "dm"
	dmTarget.Target = "李四"
	dmTarget.TargetID = "uid_lisi"
	kDM := buildDingTalkReplyDedupKey("yunxiao:org-1:YX-38", dmTarget)
	if kDM == kA || kDM == kB {
		t.Fatalf("expected distinct dedup key for DM target, got %q", kDM)
	}

	// Normalized TargetMode/whitespace produces the exact same dedup key.
	sameNormalized := dmTarget
	sameNormalized.TargetMode = "  DM "
	sameNormalized.TargetID = " uid_lisi "
	sameNormalized.Content = "  已修复，请验证  "
	if kNorm := buildDingTalkReplyDedupKey("yunxiao:org-1:YX-38", sameNormalized); kNorm != kDM {
		t.Fatalf("expected normalized duplicate to match key %q, got %q", kDM, kNorm)
	}

	// 2. Two distinct pasted screenshots both named "image.png" produce distinct dedup keys.
	shot1 := base
	shot1.Content = ""
	shot1.Attachments = []domain.DingTalkReplyAttachment{
		{Name: "image.png", DataBase64: "iVBORw0KGgoAAAANSUhEUgAAAAE=", IsImage: true},
	}
	shot2 := base
	shot2.Content = ""
	shot2.Attachments = []domain.DingTalkReplyAttachment{
		{Name: "image.png", DataBase64: "iVBORw0KGgoAAAANSUhEUgAAAAI=", IsImage: true},
	}
	kShot1 := buildDingTalkReplyDedupKey("yunxiao:org-1:YX-38", shot1)
	kShot2 := buildDingTalkReplyDedupKey("yunxiao:org-1:YX-38", shot2)
	if kShot1 == kShot2 {
		t.Fatalf("expected distinct dedup keys for different DataBase64 screenshots named image.png, both got %q", kShot1)
	}

	// 3. Identical target + content + attachment produces identical dedup key.
	shot1Dup := shot1
	shot1Dup.Attachments = []domain.DingTalkReplyAttachment{
		{Name: " image.png ", DataBase64: " iVBORw0KGgoAAAANSUhEUgAAAAE= ", IsImage: true},
	}
	if kShot1Dup := buildDingTalkReplyDedupKey("yunxiao:org-1:YX-38", shot1Dup); kShot1Dup != kShot1 {
		t.Fatalf("expected identical dedup key for identical screenshot, got %q vs %q", kShot1Dup, kShot1)
	}
}

func TestWave38SendDingTalkReplyDedupBehavior(t *testing.T) {
	ctx := context.Background()
	sched, st, _ := newMultiHostTestScheduler(t, nil)

	var sendCalls atomic.Int32
	sched.sendDingTalkReplyFn = func(_ context.Context, _ domain.AppSettings, req domain.DingTalkReplyRequest, _ func(string) error) (domain.DingTalkReplyResult, error) {
		n := sendCalls.Add(1)
		return domain.DingTalkReplyResult{
			Sent:            true,
			Method:          "dws_group",
			Target:          req.Target,
			Message:         "已发送",
			MessageID:       "msg-out",
			SentAttachments: len(req.Attachments),
		}, func() error { _ = n; return nil }()
	}

	now := time.Now().UTC()
	task := domain.Task{
		ID:          "dt-w38-task",
		SyncKey:     "yunxiao:org-1:YX-380",
		Source:      domain.SourceYunxiao,
		SourceOrgID: "org-1",
		ExternalID:  "YX-380",
		Title:       "Wave-38 钉钉去重验证",
		Status:      domain.StatusReview,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	// 1. Identical text sent to two different targets within 2 min delivers BOTH.
	reqGroupA := domain.DingTalkReplyRequest{
		TaskID:     task.ID,
		TargetMode: "group",
		Target:     "研发群A",
		TargetID:   "cidA",
		RefMsgID:   "msg-in-1",
		Content:    "问题已修复，请复测",
	}
	res1, err := sched.SendDingTalkReply(ctx, reqGroupA, nil)
	if err != nil || !res1.Sent || res1.Method == "idempotent_skip" || sendCalls.Load() != 1 {
		t.Fatalf("expected first send to group A, got res=%+v err=%v calls=%d", res1, err, sendCalls.Load())
	}

	reqGroupB := reqGroupA
	reqGroupB.Target = "研发群B"
	reqGroupB.TargetID = "cidB"
	res2, err := sched.SendDingTalkReply(ctx, reqGroupB, nil)
	if err != nil || !res2.Sent || res2.Method == "idempotent_skip" || sendCalls.Load() != 2 {
		t.Fatalf("expected identical text to distinct group B to also send, got res=%+v err=%v calls=%d", res2, err, sendCalls.Load())
	}

	// 2. Two different pasted screenshots both named "image.png" within 2 min deliver BOTH.
	reqShot1 := domain.DingTalkReplyRequest{
		TaskID:     task.ID,
		TargetMode: "group",
		Target:     "研发群A",
		TargetID:   "cidA",
		RefMsgID:   "msg-in-1",
		Attachments: []domain.DingTalkReplyAttachment{
			{Name: "image.png", DataBase64: "iVBORw0KGgoAAAANSUhEUgAAAAE=", IsImage: true},
		},
	}
	res3, err := sched.SendDingTalkReply(ctx, reqShot1, nil)
	if err != nil || !res3.Sent || res3.Method == "idempotent_skip" || sendCalls.Load() != 3 {
		t.Fatalf("expected first pasted screenshot to send, got res=%+v err=%v calls=%d", res3, err, sendCalls.Load())
	}

	reqShot2 := reqShot1
	reqShot2.Attachments = []domain.DingTalkReplyAttachment{
		{Name: "image.png", DataBase64: "iVBORw0KGgoAAAANSUhEUgAAAAI=", IsImage: true},
	}
	res4, err := sched.SendDingTalkReply(ctx, reqShot2, nil)
	if err != nil || !res4.Sent || res4.Method == "idempotent_skip" || sendCalls.Load() != 4 {
		t.Fatalf("expected second distinct pasted screenshot named image.png to send, got res=%+v err=%v calls=%d", res4, err, sendCalls.Load())
	}

	// 3. Genuine duplicate retries (identical target + content / identical target + attachment) deduplicate cleanly.
	resDupText, err := sched.SendDingTalkReply(ctx, reqGroupA, nil)
	if err != nil || !resDupText.Sent || resDupText.Method != "idempotent_skip" || sendCalls.Load() != 4 {
		t.Fatalf("expected duplicate text send to deduplicate, got res=%+v err=%v calls=%d", resDupText, err, sendCalls.Load())
	}

	resDupShot, err := sched.SendDingTalkReply(ctx, reqShot1, nil)
	if err != nil || !resDupShot.Sent || resDupShot.Method != "idempotent_skip" || sendCalls.Load() != 4 {
		t.Fatalf("expected duplicate pasted screenshot send to deduplicate, got res=%+v err=%v calls=%d", resDupShot, err, sendCalls.Load())
	}
}
