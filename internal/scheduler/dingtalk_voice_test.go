package scheduler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestDingTalkVoiceExclusionPreventsSelfFeedingLoop(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "voice_test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	aiCalls := 0
	mockAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		aiCalls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]string{
					"content": `{"summary":"短句直接","styleGuide":"简短直给，不客套","traits":["短句直给","少客套"],"frequentPhrases":["我看下","麻烦看下"],"avoidPatterns":["过度客套"],"representativeExamples":["我看下这个报错，稍等","已改完推测试了，麻烦看下"]}`,
				},
			}},
		})
	}))
	defer mockAI.Close()

	_, _ = st.UpdateSettings(ctx, func(cfg *domain.AppSettings) error {
		cfg.PolishAgentStation = "api"
		cfg.PolishBaseURL = mockAI.URL
		cfg.PolishAPIKey = "sk-test"
		cfg.PolishModel = "gpt-4o-mini"
		return nil
	})

	s := &Scheduler{store: st, dtVoiceSkipHistoryScan: true}

	// 1. StarHelm sends an AI-polished reply -> must be marked excluded BEFORE DingTalk echoes it back
	starhelmSent := "@李四 您好，该问题已完成定位并部署至测试环境，烦请协助复测确认。"
	s.MarkDingTalkVoiceExcluded(ctx, "", starhelmSent)

	// 2. DingTalk echoes that exact message back (without @mention, slightly different spacing) -> MUST BE IGNORED
	echoed := "您好，该问题已完成定位并部署至测试环境，烦请协助复测确认。"
	if added := s.RecordDingTalkVoiceSample(ctx, domain.DingTalkVoiceSample{
		ID:       "msg_echo_1",
		Text:     echoed,
		ConvType: "group",
		Source:   "stream",
		SentAt:   time.Now().UTC(),
	}); added {
		t.Fatalf("expected StarHelm-sent reply echo to be excluded from voice samples")
	}

	// 3. Genuine human-typed messages in DingTalk MUST be recorded
	humanMsgs := []string{
		"我看下这个报错，稍等",
		"已改完推测试了，麻烦看下",
		"接口字段先兼容老版本，后面再清",
	}
	for i, m := range humanMsgs {
		if added := s.RecordDingTalkVoiceSample(ctx, domain.DingTalkVoiceSample{
			ID:       "msg_human_" + string(rune('1'+i)),
			Text:     m,
			ConvType: "group",
			Source:   "stream",
			SentAt:   time.Now().UTC().Add(-time.Duration(i) * time.Minute),
		}); !added {
			t.Fatalf("expected human message %q to be recorded", m)
		}
	}

	// 4. Retroactive purge: if a message was recorded first and later excluded, it must be purged cleanly
	racedText := "这个接口我刚调通，可以直接联调了"
	_ = s.RecordDingTalkVoiceSample(ctx, domain.DingTalkVoiceSample{
		ID:       "msg_raced",
		Text:     racedText,
		ConvType: "dm",
		Source:   "stream",
		SentAt:   time.Now().UTC(),
	})
	s.MarkDingTalkVoiceExcluded(ctx, "msg_raced", racedText)

	prof := s.GetDingTalkVoiceProfile(ctx)
	if prof.SampleCount != len(humanMsgs) {
		t.Fatalf("expected %d genuine samples after retroactive purge, got %d", len(humanMsgs), prof.SampleCount)
	}

	// 5. Learn profile and verify ZERO excluded text leaked in + exact msgID exclusion + skip unchanged fingerprint
	learned, err := s.LearnDingTalkVoiceProfile(ctx, true)
	if err != nil {
		t.Fatalf("LearnDingTalkVoiceProfile failed: %v", err)
	}
	if !learned.Ready || learned.LearnedSampleCount != len(humanMsgs) || learned.LastSampleFingerprint == "" {
		t.Fatalf("unexpected learned profile: %+v", learned)
	}
	for _, ex := range learned.RepresentativeExamples {
		if strings.Contains(ex, "烦请协助复测确认") || strings.Contains(ex, "刚调通") {
			t.Fatalf("excluded StarHelm reply leaked into learned examples: %q", ex)
		}
	}
	// Non-forced second run with identical samples must skip redundant AI call via LastSampleFingerprint
	callsBefore := aiCalls
	if _, err := s.LearnDingTalkVoiceProfile(ctx, false); err != nil {
		t.Fatalf("second LearnDingTalkVoiceProfile failed: %v", err)
	}
	if aiCalls != callsBefore {
		t.Fatalf("expected unchanged fingerprint to skip AI call (before=%d after=%d)", callsBefore, aiCalls)
	}
	// Exact messageId exclusion must block even if DingTalk slightly altered text
	s.MarkDingTalkVoiceExcluded(ctx, "open_msg_starhelm_99", "原始发送文案")
	if added := s.RecordDingTalkVoiceSample(ctx, domain.DingTalkVoiceSample{
		ID:       "open_msg_starhelm_99",
		Text:     "钉钉略微改写过的回推文本",
		ConvType: "group",
		Source:   "stream",
		SentAt:   time.Now().UTC(),
	}); added {
		t.Fatalf("expected exact openMessageId exclusion to block mutated echo")
	}

	// 6. Clearing voice profile must preserve exclusion ledger so history re-scans never re-learn old StarHelm replies
	if _, err := s.ClearDingTalkVoiceProfile(ctx); err != nil {
		t.Fatalf("ClearDingTalkVoiceProfile failed: %v", err)
	}
	if added := s.RecordDingTalkVoiceSample(ctx, domain.DingTalkVoiceSample{
		ID:       "msg_rescan_old_starhelm",
		Text:     echoed,
		ConvType: "group",
		Source:   "poll",
		SentAt:   time.Now().UTC().Add(-24 * time.Hour),
	}); added {
		t.Fatalf("expected exclusion ledger to survive ClearDingTalkVoiceProfile and still block old StarHelm replies")
	}
}
