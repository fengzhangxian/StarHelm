package sources

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestCleanDingTalkVoiceSampleText(t *testing.T) {
	cases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{"@张三 我看下日志，马上修", "我看下日志，马上修", true},
		{"@张三 @李四 麻烦看下这个单子", "麻烦看下这个单子", true},
		{"@张三，看下测试环境", "看下测试环境", true},
		{"<@DbwUser1> <@all> 已部署测试环境", "已部署测试环境", true},
		{"已发测试环境，麻烦复测下", "已发测试环境，麻烦复测下", true},
		{"[图片]", "", false},
		{"[图片消息](mediaId=abc123)", "", false},
		{"[需求文档.pdf](fileId=f999)", "", false},
		{"https://example.com/abc", "", false},
		{"【完成】12-16 10:00 依据：已关闭", "", false},
		{"【星舵自动化：日报】已完成", "", false},
		{"```go\nfmt.Println(1)\n```", "", false},
		{"111", "", false},
		{"好", "", false},
		{"我看下", "我看下", true},
	}
	for _, tc := range cases {
		got, ok := CleanDingTalkVoiceSampleText(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Errorf("CleanDingTalkVoiceSampleText(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

func TestVoiceSampleExclusionKeyMatchesAcrossMentionsAndWhitespace(t *testing.T) {
	sent := "<@DbwUser1> @张三 @李四 这个问题我刚修完，\n已发测试环境，麻烦复测下"
	echoed := "@张三，这个问题我刚修完，   已发测试环境，麻烦复测下"
	k1 := VoiceSampleExclusionKey(sent)
	k2 := VoiceSampleExclusionKey(echoed)
	if k1 == "" || k1 != k2 {
		t.Fatalf("expected identical exclusion keys, got k1=%q k2=%q", k1, k2)
	}
}

func TestParseDistilledVoiceProfileJSONHandlesLeadingBraces(t *testing.T) {
	raw := "提示：以下按 {summary} 格式输出：\n```json\n{\"summary\":\"干脆利落\",\"styleGuide\":\"短句直给\",\"traits\":[\"短句\"]}\n```\n说明：{done}"
	got, err := parseDistilledVoiceProfileJSON(raw)
	if err != nil || got.Summary != "干脆利落" || got.StyleGuide != "短句直给" {
		t.Fatalf("parseDistilledVoiceProfileJSON failed: got=%+v err=%v", got, err)
	}
}

func TestBuildLocalVoiceProfileRequiresMinThreeSamples(t *testing.T) {
	now := time.Now().UTC()
	p := BuildLocalDingTalkVoiceProfile([]domain.DingTalkVoiceSample{
		{ID: "1", Text: "我看下日志", SentAt: now},
		{ID: "2", Text: "已发测试环境", SentAt: now},
	})
	if p.Ready {
		t.Fatalf("expected profile with <3 samples to stay not ready, got %+v", p)
	}
}

func TestDistillDingTalkVoiceProfileAndPolishMyVoiceMock(t *testing.T) {
	var seenPrompts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		userMsg := ""
		for _, m := range body.Messages {
			if m.Role == "user" {
				userMsg = m.Content
			}
		}
		seenPrompts = append(seenPrompts, userMsg)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(userMsg, "沟通风格画像") && strings.Contains(userMsg, "本人近期真实钉钉发言样本") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]string{
						"content": `{"summary":"干脆直接、结论先行，很少客套。","styleGuide":"用短句直给结论和当前动作，句尾少用句号，协作时偶尔用「麻烦看下」「我看下」。","traits":["短句直给","结论先行","少客套"],"frequentPhrases":["我看下","已发测试","麻烦复测下"],"avoidPatterns":["过度客套","官方客服腔"],"representativeExamples":["我看下日志，马上修","已发测试环境，麻烦复测下"]}`,
					},
				}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]string{
					"content": "这个问题已修好发测试了，麻烦复测下",
				},
			}},
		})
	}))
	defer srv.Close()

	cfg := domain.DefaultSettings()
	cfg.PolishBaseURL = srv.URL
	cfg.PolishAPIKey = "sk-test"
	cfg.PolishModel = "gpt-4o-mini"

	now := time.Now().UTC()
	samples := []domain.DingTalkVoiceSample{
		{ID: "m1", Text: "我看下日志，马上修", ConvType: "group", SentAt: now},
		{ID: "m2", Text: "已发测试环境，麻烦复测下", ConvType: "group", SentAt: now.Add(-time.Hour)},
		{ID: "m3", Text: "这个字段我兼容掉了，前端不用改", ConvType: "dm", SentAt: now.Add(-2 * time.Hour)},
		{ID: "m4", Text: "晚点我合完代码同步你", ConvType: "dm", SentAt: now.Add(-3 * time.Hour)},
	}

	prof, err := DistillDingTalkVoiceProfile(context.Background(), cfg, samples, nil)
	if err != nil {
		t.Fatalf("DistillDingTalkVoiceProfile failed: %v", err)
	}
	if !prof.Ready || len(prof.Traits) == 0 || len(prof.RepresentativeExamples) == 0 {
		t.Fatalf("unexpected distilled profile: %+v", prof)
	}

	res, err := PolishDingTalkReply(context.Background(), cfg, &domain.Task{
		Title:   "修复登录超时",
		Summary: "已修复 token 刷新竞态并部署测试环境",
	}, domain.PolishReplyRequest{
		Draft:        "登录超时修好了，已经发测试环境了",
		Style:        "my_voice",
		VoiceProfile: &prof,
	}, nil)
	if err != nil {
		t.Fatalf("PolishDingTalkReply(my_voice) failed: %v", err)
	}
	if res.StyleLabel != "我的口吻" || res.Fallback || !strings.Contains(res.Reply, "复测下") {
		t.Fatalf("unexpected polish result: %+v", res)
	}
	if len(seenPrompts) < 2 || !strings.Contains(seenPrompts[1], "我的真实钉钉沟通风格画像") || !strings.Contains(seenPrompts[1], "我看下日志，马上修") {
		t.Fatalf("expected my_voice prompt to inject distilled voice profile and real examples, got: %q", seenPrompts[len(seenPrompts)-1])
	}
}
