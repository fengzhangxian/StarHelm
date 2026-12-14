package sources

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestCrossDeviceDingTalkDuplicateDetection(t *testing.T) {
	// 1. Exact same DingTalk anchor (5 seconds apart across two PCs)
	a1 := domain.Task{
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "6b1f8b24e4b0a7c51575a12c",
		SourceRequester: "Protea",
		SourceChannel:   "Protea",
		DingTalkAnchor:  "dingtalk:cidYb+dJRC351d7YQBIL+5qkvpx9RLIQtdtTaP7dDtKNlE=:msgHgiu6+VaLe2sim4EODpoeQ==",
		Title:           "安排推荐引擎优化专题会",
		Description:     "钉钉 · Protea\nProtea · 12-14 14:22\n\n要做\n确定推荐引擎兜底、第三方和自建优化专题会的时间与参与人并回复 Protea\n\n原话\n推荐引擎兜底、第三方和自建优化，看啥时候开专题会哈\n\ndingtalk:cidYb+dJRC351d7YQBIL+5qkvpx9RLIQtdtTaP7dDtKNlE=:msgHgiu6+VaLe2sim4EODpoeQ==",
	}
	b1 := domain.Task{
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "6b1f8b29e4b060b7e8bfd83f",
		SourceRequester: "Protea",
		SourceChannel:   "Protea",
		DingTalkAnchor:  "dingtalk:cidYb+dJRC351d7YQBIL+5qkvpx9RLIQtdtTaP7dDtKNlE=:msgHgiu6+VaLe2sim4EODpoeQ==",
		Title:           "确定推荐引擎优化专题会时间",
		Description:     "钉钉 · Protea\nProtea · 12-14 14:22\n\n要做\n与 Protea 商定推荐引擎兜底、第三方与自建优化专题会的时间并组织开会\n\n原话\n推荐引擎兜底、第三方和自建优化，看啥时候开专题会哈\n\ndingtalk:cidYb+dJRC351d7YQBIL+5qkvpx9RLIQtdtTaP7dDtKNlE=:msgHgiu6+VaLe2sim4EODpoeQ==",
	}
	if ok, reason := IsCrossDeviceDingTalkDuplicate(a1, b1); !ok || reason != "exact_anchor" {
		t.Fatalf("expected exact_anchor duplicate, got ok=%v reason=%q", ok, reason)
	}
	if !CrossDeviceCanonicalExternalIDLess(a1.ExternalID, b1.ExternalID) {
		t.Fatalf("expected earlier ObjectID %s < %s", a1.ExternalID, b1.ExternalID)
	}

	// 2. Burst duplicates (different msgIds 8-12s apart in the same DM conversation)
	burstPairs := [][2]domain.Task{
		{
			{
				Source: domain.SourceDingTalkDida, ExternalID: "6b1f90bae4b060b7e8c15711",
				SourceRequester: "Owen", SourceChannel: "Owen",
				DingTalkAnchor: "dingtalk:cidOwen1=:msgA1==",
				Title:          "配置线上数据库48小时定期清理",
				Description:    "钉钉 · Owen\nOwen · 12-14 14:45\n\n要做\n给线上两个数据库配置48小时定期清理策略，并对接伦凯完成数据归档",
			},
			{
				Source: domain.SourceDingTalkDida, ExternalID: "6b1f90c3e4b0a7c5157664f0",
				SourceRequester: "Owen", SourceChannel: "Owen",
				DingTalkAnchor: "dingtalk:cidOwen1=:msgA2==",
				Title:          "跟进线上数据库定期清理与归档",
				Description:    "钉钉 · Owen\nOwen · 12-14 14:46\n\n要做\n确认截图涉及的两个线上库的数据量，落实 48 小时定期清理策略并与伦凯对齐数据归档分工",
			},
		},
		{
			{
				Source: domain.SourceDingTalkDida, ExternalID: "6b1f8dd9e4b0d0b7c2e878ea",
				SourceRequester: "杨伦凯", SourceChannel: "单聊",
				DingTalkAnchor: "dingtalk:cidYLK1=:msgB1==",
				Title:          "查找并回复 IOT 资源需求模板",
				Description:    "钉钉 · 单聊\n杨伦凯 · 12-14 14:33\n\n要做\n确认手上是否还留有之前填过的 IOT 资源需求模板，找到后发给杨伦凯",
			},
			{
				Source: domain.SourceDingTalkDida, ExternalID: "6b1f8de5e4b099adc53dcc90",
				SourceRequester: "杨伦凯", SourceChannel: "杨伦凯",
				DingTalkAnchor: "dingtalk:cidYLK1=:msgB2==",
				Title:          "查找并提供IOT资源需求模板",
				Description:    "钉钉 · 杨伦凯\n杨伦凯 · 12-14 14:33\n\n要做\n确认手上是否留存IOT资源需求模板（Excel格式），找到后发给杨伦凯",
			},
		},
		{
			{
				Source: domain.SourceDingTalkDida, ExternalID: "6b1f54cae4b0cd44cdc02686",
				SourceRequester: "杨伦凯", SourceChannel: "单聊",
				DingTalkAnchor: "dingtalk:cidYLK1=:msgC1==",
				Title:          "提前研发发布平台需求评审时间",
				Description:    "钉钉 · 单聊\n杨伦凯 · 12-14 10:30\n\n要做\n把今天17:00的研发发布平台需求评审改到更早时间",
			},
			{
				Source: domain.SourceDingTalkDida, ExternalID: "6b1f54d6e4b0a7c5156fefb9",
				SourceRequester: "杨伦凯", SourceChannel: "单聊",
				DingTalkAnchor: "dingtalk:cidYLK1=:msgC2==",
				Title:          "确认研发发布平台评审时间调整",
				Description:    "钉钉 · 单聊\n杨伦凯 · 12-14 10:30\n\n要做\n回复杨伦凯，确认评审是改到上午11点还是下午提前",
			},
		},
		{
			{
				Source: domain.SourceDingTalkDida, ExternalID: "6b1f4099e4b060b7e8ac48f3",
				SourceRequester: "Protea", SourceChannel: "Protea",
				DingTalkAnchor: "dingtalk:cidProtea1=:msgD1==",
				Title:          "处理：Protea 发来远程桌面截图，追问是否已能登入该",
				Description:    "钉钉 · Protea\nProtea · 12-14 09:04\n\n原话\n[图片消息](mediaId=$abc)",
			},
			{
				Source: domain.SourceDingTalkDida, ExternalID: "6b1f40a1e4b0cd44cdbcf086",
				SourceRequester: "Protea", SourceChannel: "Protea",
				DingTalkAnchor: "dingtalk:cidProtea1=:msgD2==",
				Title:          "确认能否登录该远程桌面",
				Description:    "钉钉 · Protea\nProtea · 12-14 09:04\n\n要做\n尝试登录 Protea 发来的远程桌面并告知是否成功",
			},
		},
	}
	for idx, pair := range burstPairs {
		if ok, reason := IsCrossDeviceDingTalkDuplicate(pair[0], pair[1]); !ok || reason != "burst_dup" {
			t.Fatalf("pair %d (%s vs %s): expected burst_dup, got ok=%v reason=%q", idx, pair[0].Title, pair[1].Title, ok, reason)
		}
	}

	// 3. Unrelated tasks in the exact same DM within 0-20s must NEVER be treated as duplicates!
	unrelatedPairs := [][2]domain.Task{
		{
			{
				Source: domain.SourceDingTalkDida, ExternalID: "6b1f4048e4b0d0b7c2df6507",
				SourceRequester: "Protea", SourceChannel: "Protea",
				DingTalkAnchor: "dingtalk:cidProtea1=:msgU1==",
				Title:          "排查作品预览接口成功率0的问题",
				Description:    "钉钉 · Protea\nProtea · 12-14 09:02\n\n要做\n排查作品预览接口成功率为0的原因",
			},
			{
				Source: domain.SourceDingTalkDida, ExternalID: "6b1f4048e4b0cd44cdbce167",
				SourceRequester: "Protea", SourceChannel: "Protea",
				DingTalkAnchor: "dingtalk:cidProtea1=:msgU2==",
				Title:          "处理：Protea 又发来一张老服务器调用相关截图",
				Description:    "钉钉 · Protea\nProtea · 12-14 09:02\n\n要做\n排查老服务器仍有调用的情况",
			},
		},
		{
			{
				Source: domain.SourceDingTalkDida, ExternalID: "6b1f8681e4b0d0b7c2e77d0b",
				SourceRequester: "Protea", SourceChannel: "Protea",
				DingTalkAnchor: "dingtalk:cidProtea1=:msgU3==",
				Title:          "评估测试压测并发量级是否合理",
				Description:    "钉钉 · Protea\nProtea · 12-14 14:02\n\n要做\n评估压测并发量级是否合理并回复",
			},
			{
				Source: domain.SourceDingTalkDida, ExternalID: "6b1f8695e4b099adc53cb8f6",
				SourceRequester: "Protea", SourceChannel: "Protea",
				DingTalkAnchor: "dingtalk:cidProtea1=:msgU4==",
				Title:          "确认本次发版是否还有其他改动一起上线",
				Description:    "钉钉 · Protea\nProtea · 12-14 14:03\n\n要做\n确认本次发版是否还有其他改动一起上线",
			},
		},
	}
	for idx, pair := range unrelatedPairs {
		if ok, reason := IsCrossDeviceDingTalkDuplicate(pair[0], pair[1]); ok {
			t.Fatalf("unrelated pair %d (%s vs %s): falsely flagged as duplicate (%q)", idx, pair[0].Title, pair[1].Title, reason)
		}
	}
}

type fakeCrossDeviceDidaAdapter struct {
	tasks   []domain.Task
	deleted []string
}

func (f *fakeCrossDeviceDidaAdapter) ID() string   { return "dida365" }
func (f *fakeCrossDeviceDidaAdapter) Name() string { return "滴答清单" }
func (f *fakeCrossDeviceDidaAdapter) FetchOpen(_ context.Context, _ domain.AppSettings) (FetchResult, error) {
	cp := append([]domain.Task(nil), f.tasks...)
	return FetchResult{Tasks: cp, Complete: true}, nil
}
func (f *fakeCrossDeviceDidaAdapter) Writeback(_ context.Context, _ domain.AppSettings, _ domain.Task, _ string) (string, error) {
	return "", nil
}
func (f *fakeCrossDeviceDidaAdapter) CreateRemoteTask(_ context.Context, _ domain.AppSettings, t domain.Task) (domain.Task, error) {
	return t, nil
}
func (f *fakeCrossDeviceDidaAdapter) UpdateRemoteTask(_ context.Context, _ domain.AppSettings, _ domain.Task) error {
	return nil
}
func (f *fakeCrossDeviceDidaAdapter) DeleteRemoteTask(_ context.Context, _ domain.AppSettings, t domain.Task) error {
	f.deleted = append(f.deleted, t.ExternalID)
	return nil
}

func TestSyncerReconcilesCrossDeviceDingTalkDuplicates(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	anchor := "dingtalk:cidProtea99=:msgSame123=="
	winnerRemote := domain.Task{
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "6b1f8b24e4b0a7c51575a12c",
		SourceProjectID: "proj1",
		SourceRequester: "Protea",
		SourceChannel:   "Protea",
		DingTalkAnchor:  anchor,
		Title:           "安排推荐引擎优化专题会",
		Description:     "钉钉 · Protea\n原话\n看啥时候开专题会哈\n" + anchor,
		Status:          domain.StatusInbox,
	}
	loserRemote := domain.Task{
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "6b1f8b29e4b060b7e8bfd83f",
		SourceProjectID: "proj1",
		SourceRequester: "Protea",
		SourceChannel:   "Protea",
		DingTalkAnchor:  anchor,
		Title:           "确定推荐引擎优化专题会时间",
		Description:     "钉钉 · Protea\n原话\n看啥时候开专题会哈\n" + anchor,
		Status:          domain.StatusInbox,
	}

	// Pre-populate local DB with BOTH duplicate rows (exact scenario observed in live DB!)
	localWinner := winnerRemote
	localWinner.ID = "tsk_2e57003f"
	localWinner.CreatedAt = time.Now().UTC()
	localLoser := loserRemote
	localLoser.ID = "dt_02c31475"
	localLoser.DingTalkConvType = "dm"
	localLoser.DingTalkSenderID = "sender_protea"
	localLoser.CreatedAt = time.Now().UTC()
	if err := st.SaveTask(ctx, localWinner); err != nil {
		t.Fatalf("SaveTask winner: %v", err)
	}
	if err := st.SaveTask(ctx, localLoser); err != nil {
		t.Fatalf("SaveTask loser: %v", err)
	}

	adapter := &fakeCrossDeviceDidaAdapter{tasks: []domain.Task{winnerRemote, loserRemote}}
	syncer := NewSyncer(st, adapter)
	cfg := domain.DefaultSettings()
	cfg.DidaToken = "tok"
	cfg.DidaTwoWaySync = true

	_, _, mutated, ok := syncer.SyncByIDWithChanges(ctx, cfg, "dida365")
	if !ok {
		t.Fatalf("expected SyncByIDWithChanges ok=true")
	}
	if mutated == 0 {
		t.Fatalf("expected mutated > 0 after duplicate reconciliation")
	}
	all, _ := st.ListTasksLight(ctx)
	if len(all) != 1 {
		t.Fatalf("expected exactly 1 surviving task after dedup, got %d: %+v", len(all), all)
	}
	if all[0].ExternalID != winnerRemote.ExternalID {
		t.Fatalf("expected deterministic winner %s, got %s", winnerRemote.ExternalID, all[0].ExternalID)
	}
	if all[0].DingTalkConvType != "dm" || all[0].DingTalkSenderID != "sender_protea" {
		t.Fatalf("expected rich local metadata merged into winner, got convType=%q senderId=%q", all[0].DingTalkConvType, all[0].DingTalkSenderID)
	}
	if len(adapter.deleted) != 1 || adapter.deleted[0] != loserRemote.ExternalID {
		t.Fatalf("expected remote delete ONLY for loser %s, got %v", loserRemote.ExternalID, adapter.deleted)
	}
}

func TestSyncerRebindsUnsyncedLocalDingTalkTaskInsteadOfDuplicating(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	anchor := "dingtalk:cidProtea99=:msgRebind1=="
	localUnsynced := domain.Task{
		ID:               "dt_local1",
		Source:           domain.SourceDingTalkDida,
		ExternalID:       anchor, // Not mirrored to Dida yet
		DingTalkAnchor:   anchor,
		DingTalkConvType: "dm",
		SourceRequester:  "Protea",
		SourceChannel:    "Protea",
		Title:            "确定专题会时间",
		Description:      "钉钉 · Protea\n" + anchor,
		Status:           domain.StatusInbox,
		CreatedAt:        time.Now().UTC(),
	}
	if err := st.SaveTask(ctx, localUnsynced); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	remotePeer := domain.Task{
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "6b1f8b24e4b0a7c51575a12c",
		SourceProjectID: "proj1",
		SourceRequester: "Protea",
		SourceChannel:   "Protea",
		DingTalkAnchor:  anchor,
		Title:           "安排专题会",
		Description:     "钉钉 · Protea\n" + anchor,
		Status:          domain.StatusInbox,
	}
	adapter := &fakeCrossDeviceDidaAdapter{tasks: []domain.Task{remotePeer}}
	syncer := NewSyncer(st, adapter)
	cfg := domain.DefaultSettings()
	cfg.DidaToken = "tok"

	_, added, _, _ := syncer.SyncByIDWithChanges(ctx, cfg, "dida365")
	if len(added) != 0 {
		t.Fatalf("expected 0 newly added duplicate rows when rebinding local dt_ task, got %d", len(added))
	}
	all, _ := st.ListTasksLight(ctx)
	if len(all) != 1 || all[0].ID != "dt_local1" || all[0].ExternalID != remotePeer.ExternalID {
		t.Fatalf("expected dt_local1 rebound to %s, got %+v", remotePeer.ExternalID, all)
	}
}
