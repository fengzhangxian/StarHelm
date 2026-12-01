package sources

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"starhelm/internal/domain"
)

func TestUnifiedHelperAIPolishAndTriageWithCustomAgents(t *testing.T) {
	polishSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"收到，这个问题我今天下午 5 点前修复并同步大家。"}}]}`)
	}))
	defer polishSrv.Close()

	triageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"content":[{"type":"text","text":"{\"action\":\"create\",\"title\":\"排查登录超时\",\"priority\":3,\"reason\":\"明确指派排查\"}"}]}`)
	}))
	defer triageSrv.Close()

	cfg := domain.DefaultSettings()
	cfg.CustomAgents = []domain.CustomAgentConfig{
		{
			ID:       "fast_polish",
			Name:     "快润色助手",
			Protocol: "openai",
			BaseURL:  polishSrv.URL + "/v1",
			APIKey:   "k1",
			Model:    "deepseek-chat",
			Enabled:  true,
		},
		{
			ID:       "anth_triage",
			Name:     "研判 Claude",
			Protocol: "anthropic",
			BaseURL:  triageSrv.URL,
			APIKey:   "k2",
			Model:    "claude-sonnet-4-6",
			Enabled:  true,
		},
	}
	cfg.DingTalkAgentStation = "custom:anth_triage"

	// 1. Reply polish with per-request engine override targeting OpenAI custom agent
	res, err := PolishDingTalkReply(context.Background(), cfg, nil, domain.PolishReplyRequest{
		Draft:  "下午修好",
		Style:  "professional",
		Engine: "custom:fast_polish",
	}, nil)
	if err != nil {
		t.Fatalf("PolishDingTalkReply failed: %v", err)
	}
	if res.Fallback || !strings.Contains(res.Reply, "今天下午 5 点前") || !strings.Contains(res.Engine, "快润色助手") {
		t.Fatalf("unexpected polish result: %+v", res)
	}

	// 2. DingTalk triage routed to Anthropic custom agent via DingTalkAgentStation
	dec, engine, err := TriageDingTalkWithAgent(context.Background(), cfg, nil, DingTalkTriageInput{
		EventKind: "at-me",
		Meta: DingTalkEventMeta{
			Sender:   "张三",
			ConvName: "研发群",
			Text:     "麻烦排查下登录超时问题",
		},
	})
	if err != nil {
		t.Fatalf("TriageDingTalkWithAgent failed: %v", err)
	}
	if dec.Action != "create" || dec.Title != "排查登录超时" || !strings.Contains(engine, "研判 Claude") {
		t.Fatalf("unexpected triage decision: dec=%+v engine=%q", dec, engine)
	}
}
