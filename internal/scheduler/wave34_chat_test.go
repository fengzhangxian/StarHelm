package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestWave34SendChatMessageUnsticksQueuedSessionWhenIdle(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	var mu sync.Mutex
	turnCount := 0
	var seenUserPrompts []string
	holdTurn1 := make(chan struct{})
	turn1Entered := make(chan struct{})
	var holdOnce sync.Once
	holdNowTurn := make(chan struct{})
	nowTurnEntered := make(chan struct{})
	var holdNowOnce sync.Once

	mockSSE := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		lastUser := ""
		for _, m := range body.Messages {
			if m.Role == "user" {
				lastUser = m.Content
			}
		}

		mu.Lock()
		turnCount++
		cur := turnCount
		seenUserPrompts = append(seenUserPrompts, lastUser)
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		if cur == 1 {
			holdOnce.Do(func() { close(turn1Entered) })
			select {
			case <-holdTurn1:
			case <-r.Context().Done():
				return
			}
		}
		if strings.Contains(lastUser, "NOW_URGENT") {
			holdNowOnce.Do(func() { close(nowTurnEntered) })
			select {
			case <-holdNowTurn:
			case <-r.Context().Done():
				return
			}
		}

		payload, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{{"delta": map[string]any{"content": fmt.Sprintf("reply-%d", cur)}}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer mockSSE.Close()

	ctx := context.Background()
	cfg, _ := st.LoadSettings(ctx)
	cfg.CloudAIProtocol = "openai"
	cfg.CloudAIBaseURL = mockSSE.URL + "/v1"
	cfg.CloudAIAPIKey = "sk-wave34-queue"
	cfg.CloudAIModel = "gpt-4o-mini"
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})

	// Seed an idle session (chatActive empty, simulating post-StopChatTurn or app restart)
	// that already has a persisted queued message [M1].
	sess, err := sched.CreateChatSession(ctx, "idle-queued", "", domain.StationCloudAI, nil)
	if err != nil {
		t.Fatalf("CreateChatSession: %v", err)
	}
	sess.QueuedMessages = []domain.ChatQueuedMessage{
		{
			ID:        "cqm_m1",
			Content:   "M1-first-queued",
			Refs:      []domain.ChatReference{{Kind: "task", ID: "tsk_1", Label: "Task 1"}},
			CreatedAt: time.Now().UTC().Add(-time.Minute),
		},
	}
	if err := st.SaveChatSession(ctx, sess); err != nil {
		t.Fatalf("SaveChatSession: %v", err)
	}

	// Send M2 with QueueMode="queue" while session is idle -> must unstick by executing M1 immediately
	// and keeping M2 behind it in QueuedMessages!
	res, err := sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
		SessionID: sess.ID,
		Content:   "M2-second-queued",
		QueueMode: "queue",
		StationID: domain.StationCloudAI,
	})
	if err != nil {
		t.Fatalf("SendChatMessage M2: %v", err)
	}
	if res["queued"] == true {
		t.Fatalf("expected idle session with queued M1 NOT to return queued=true, got %+v", res)
	}
	startedMsg, ok := res["userMessage"].(domain.ChatMessage)
	if !ok || startedMsg.Content != "M1-first-queued" {
		t.Fatalf("expected M1-first-queued to start executing immediately, got %+v", res["userMessage"])
	}
	if len(startedMsg.Refs) != 1 || startedMsg.Refs[0].ID != "tsk_1" {
		t.Fatalf("expected M1 refs preserved when popped, got %+v", startedMsg.Refs)
	}
	startedSess, ok := res["session"].(domain.ChatSession)
	if !ok || !startedSess.Running {
		t.Fatalf("expected returned session Running=true, got %+v", res["session"])
	}
	if len(startedSess.QueuedMessages) != 1 || startedSess.QueuedMessages[0].Content != "M2-second-queued" {
		t.Fatalf("expected M2 kept in QueuedMessages behind M1, got %+v", startedSess.QueuedMessages)
	}

	select {
	case <-turn1Entered:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for M1 turn to start executing")
	}

	// While M1 IS actively running, sending M3 with QueueMode="queue" must still queue normally!
	q3Res, err := sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
		SessionID: sess.ID,
		Content:   "M3-while-running",
		QueueMode: "queue",
		StationID: domain.StationCloudAI,
	})
	if err != nil {
		t.Fatalf("SendChatMessage M3 while running: %v", err)
	}
	if q3Res["queued"] != true {
		t.Fatalf("expected M3 while running to return queued=true, got %+v", q3Res)
	}
	q3Sess := q3Res["session"].(domain.ChatSession)
	if len(q3Sess.QueuedMessages) != 2 ||
		q3Sess.QueuedMessages[0].Content != "M2-second-queued" ||
		q3Sess.QueuedMessages[1].Content != "M3-while-running" {
		t.Fatalf("expected FIFO queue [M2, M3], got %+v", q3Sess.QueuedMessages)
	}

	// Release M1 -> normal auto-drain must finish M1, M2, M3 in strict FIFO order.
	close(holdTurn1)
	deadline := time.Now().Add(6 * time.Second)
	var det *domain.ChatSessionDetail
	for time.Now().Before(deadline) {
		det, _ = sched.GetChatSession(ctx, sess.ID)
		if det != nil && !det.Running && len(det.Session.QueuedMessages) == 0 && len(det.Messages) == 6 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if det == nil || det.Running || len(det.Session.QueuedMessages) != 0 || len(det.Messages) != 6 {
		t.Fatalf("expected 6 messages (M1/M2/M3 turns) and empty queue, got msgs=%d queue=%d running=%v",
			len(det.Messages), len(det.Session.QueuedMessages), det.Running)
	}
	if det.Messages[0].Content != "M1-first-queued" ||
		det.Messages[2].Content != "M2-second-queued" ||
		det.Messages[4].Content != "M3-while-running" {
		t.Fatalf("expected strict FIFO user order [M1, M2, M3], got [%q, %q, %q]",
			det.Messages[0].Content, det.Messages[2].Content, det.Messages[4].Content)
	}

	// Also verify QueueMode="now" on an idle session with persisted QueuedMessages does NOT pop QueuedMessages[0].
	sess2, err := sched.CreateChatSession(ctx, "idle-now-preserves-queue", "", domain.StationCloudAI, nil)
	if err != nil {
		t.Fatalf("CreateChatSession sess2: %v", err)
	}
	sess2.QueuedMessages = []domain.ChatQueuedMessage{
		{
			ID:        "cqm_wait",
			Content:   "WAIT_IN_QUEUE",
			CreatedAt: time.Now().UTC().Add(-time.Minute),
		},
	}
	if err := st.SaveChatSession(ctx, sess2); err != nil {
		t.Fatalf("SaveChatSession sess2: %v", err)
	}

	nowRes, err := sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
		SessionID: sess2.ID,
		Content:   "NOW_URGENT",
		QueueMode: "now",
		StationID: domain.StationCloudAI,
	})
	if err != nil {
		t.Fatalf("SendChatMessage now: %v", err)
	}
	if nowRes["queued"] == true {
		t.Fatalf("expected queueMode=now not to queue, got %+v", nowRes)
	}
	nowUser := nowRes["userMessage"].(domain.ChatMessage)
	if nowUser.Content != "NOW_URGENT" {
		t.Fatalf("expected queueMode=now to execute NOW_URGENT directly, got %q", nowUser.Content)
	}
	nowSess := nowRes["session"].(domain.ChatSession)
	if len(nowSess.QueuedMessages) != 1 || nowSess.QueuedMessages[0].Content != "WAIT_IN_QUEUE" {
		t.Fatalf("expected queueMode=now to leave QueuedMessages untouched, got %+v", nowSess.QueuedMessages)
	}

	select {
	case <-nowTurnEntered:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for NOW_URGENT turn to start")
	}
	close(holdNowTurn)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		det, _ = sched.GetChatSession(ctx, sess2.ID)
		if det != nil && !det.Running && len(det.Session.QueuedMessages) == 0 && len(det.Messages) == 4 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if det == nil || len(det.Messages) != 4 || det.Messages[0].Content != "NOW_URGENT" || det.Messages[2].Content != "WAIT_IN_QUEUE" {
		t.Fatalf("expected NOW_URGENT followed by auto-drained WAIT_IN_QUEUE, got %+v", det)
	}
}

func TestWave34TruncateUTF8BytesPreservesValidCJK(t *testing.T) {
	const limit48K = 48 * 1024

	// Build >48 KiB strings across pure 3-byte CJK, 4-byte emoji, and mixed ASCII+CJK+emoji offsets.
	cjkUnit := "星舵对话流式输出中文边界校验" // 14 CJK chars = 42 bytes
	cjkLong := strings.Repeat(cjkUnit, (limit48K/len(cjkUnit))+20)
	emojiUnit := "🚀🔥✨🎯" // 4 x 4-byte emoji = 16 bytes
	emojiLong := strings.Repeat(emojiUnit, (limit48K/len(emojiUnit))+20)
	mixedLong := "a" + strings.Repeat("中文🧪测试", 6000)

	cases := []struct {
		name  string
		input string
		limit int
	}{
		{"cjk_exact_48k", cjkLong, limit48K},
		{"cjk_48k_minus_1", cjkLong, limit48K - 1},
		{"cjk_48k_minus_2", cjkLong, limit48K - 2},
		{"cjk_48k_plus_1", cjkLong, limit48K + 1},
		{"cjk_48k_plus_2", cjkLong, limit48K + 2},
		{"cjk_offset1_48k", "x" + cjkLong, limit48K},
		{"cjk_offset2_48k", "xy" + cjkLong, limit48K},
		{"emoji_exact_48k", emojiLong, limit48K},
		{"emoji_48k_minus_1", emojiLong, limit48K - 1},
		{"emoji_48k_minus_2", emojiLong, limit48K - 2},
		{"emoji_48k_minus_3", emojiLong, limit48K - 3},
		{"mixed_48k", mixedLong, limit48K},
		{"mixed_48k_plus_1", mixedLong, limit48K + 1},
		{"zero_limit", cjkLong, 0},
		{"negative_limit", cjkLong, -5},
		{"smaller_than_first_rune_cjk", "你好", 2},
		{"smaller_than_first_rune_emoji", "🚀abc", 3},
		{"exact_first_rune_cjk", "你好", 3},
		{"shorter_than_limit", "你好世界🚀", 100},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := truncateUTF8Bytes(tc.input, tc.limit)
			maxAllowed := tc.limit
			if maxAllowed < 0 {
				maxAllowed = 0
			}
			if len(out) > maxAllowed {
				t.Fatalf("len(out)=%d exceeds limit=%d", len(out), maxAllowed)
			}
			if !utf8.ValidString(out) {
				t.Fatalf("output is not valid UTF-8 (len=%d)", len(out))
			}
			if strings.ContainsRune(out, utf8.RuneError) {
				t.Fatalf("output contains U+FFFD replacement rune")
			}
			if !strings.HasPrefix(tc.input, out) {
				t.Fatalf("output is not a prefix of input")
			}
			if len(out) < len(tc.input) && maxAllowed > 0 {
				_, nextSize := utf8.DecodeRuneInString(tc.input[len(out):])
				if len(out)+nextSize <= maxAllowed {
					t.Fatalf("truncated too early: len=%d, nextRune=%d bytes would still fit in limit=%d",
						len(out), nextSize, maxAllowed)
				}
			}
		})
	}

	// End-to-end verification that executeChatTurn emits valid UTF-8 on chat:stream for >48 KiB CJK replies.
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// Prefix with "x" so byte 48*1024 falls strictly inside a 3-byte Chinese rune!
	over48KCJK := "x" + strings.Repeat("中", 17000) // 1 + 51000 bytes > 49152
	mockSSE := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		payload, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{{"delta": map[string]any{"content": over48KCJK}}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer mockSSE.Close()

	ctx := context.Background()
	cfg, _ := st.LoadSettings(ctx)
	cfg.CloudAIProtocol = "openai"
	cfg.CloudAIBaseURL = mockSSE.URL + "/v1"
	cfg.CloudAIAPIKey = "sk-wave34-utf8"
	cfg.CloudAIModel = "gpt-4o-mini"
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	var evMu sync.Mutex
	var streamed []string
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(ev string, payload any) {
		if ev != "chat:stream" {
			return
		}
		mp, _ := payload.(map[string]any)
		if txt, _ := mp["text"].(string); txt != "" {
			evMu.Lock()
			streamed = append(streamed, txt)
			evMu.Unlock()
		}
	})

	res, err := sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
		Content:   "输出超长中文",
		StationID: domain.StationCloudAI,
	})
	if err != nil {
		t.Fatalf("SendChatMessage: %v", err)
	}
	sess := res["session"].(domain.ChatSession)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		det, _ := sched.GetChatSession(ctx, sess.ID)
		if det != nil && !det.Running && len(det.Messages) == 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	evMu.Lock()
	gotStreamed := append([]string(nil), streamed...)
	evMu.Unlock()
	if len(gotStreamed) == 0 {
		t.Fatalf("expected at least one non-empty chat:stream event")
	}
	var maxStreamLen int
	for i, txt := range gotStreamed {
		if len(txt) > maxStreamLen {
			maxStreamLen = len(txt)
		}
		if !utf8.ValidString(txt) {
			t.Fatalf("stream event %d is invalid UTF-8", i)
		}
		if strings.ContainsRune(txt, utf8.RuneError) {
			t.Fatalf("stream event %d contains U+FFFD", i)
		}
	}
	if maxStreamLen < len(over48KCJK) {
		t.Fatalf("expected full >48 KiB CJK stream without truncation (want >=%d bytes, got %d)", len(over48KCJK), maxStreamLen)
	}
}

func TestWave34RegenerateAndEditPreserveLongSessionMessageCount(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	var mu sync.Mutex
	turnCount := 0
	mockSSE := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		turnCount++
		cur := turnCount
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		payload, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{{"delta": map[string]any{"content": fmt.Sprintf("long-session-reply-%d", cur)}}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer mockSSE.Close()

	ctx := context.Background()
	cfg, _ := st.LoadSettings(ctx)
	cfg.CloudAIProtocol = "openai"
	cfg.CloudAIBaseURL = mockSSE.URL + "/v1"
	cfg.CloudAIAPIKey = "sk-wave34-long"
	cfg.CloudAIModel = "gpt-4o-mini"
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	sess, err := sched.CreateChatSession(ctx, "long-session-210", "", domain.StationCloudAI, nil)
	if err != nil {
		t.Fatalf("CreateChatSession: %v", err)
	}

	// Seed 210 messages (105 user/assistant pairs) so ListChatMessages(..., 200) only loads the latest 200.
	const totalMessages = 210
	baseTime := time.Now().UTC().Add(-time.Hour)
	var lastUserID, lastAssistantID string
	for i := 0; i < totalMessages; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		id := fmt.Sprintf("cmsg_seed_%03d", i+1)
		if role == "user" {
			lastUserID = id
		} else {
			lastAssistantID = id
		}
		if err := st.SaveChatMessage(ctx, domain.ChatMessage{
			ID:        id,
			SessionID: sess.ID,
			Role:      role,
			Content:   fmt.Sprintf("seed-%s-%03d", role, i+1),
			CreatedAt: baseTime.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatalf("SaveChatMessage %d: %v", i, err)
		}
	}
	sess.MessageCount = totalMessages
	if err := st.SaveChatSession(ctx, sess); err != nil {
		t.Fatalf("SaveChatSession: %v", err)
	}

	// 1. Regenerate the tail assistant message -> immediate MessageCount must be 209 (>= 209, NOT <= 200).
	regenRes, err := sched.RegenerateChatMessage(ctx, sess.ID, lastAssistantID)
	if err != nil {
		t.Fatalf("RegenerateChatMessage: %v", err)
	}
	regenSess := regenRes["session"].(domain.ChatSession)
	if regenSess.MessageCount != totalMessages-1 {
		t.Fatalf("RegenerateChatMessage collapsed MessageCount: got %d, want %d", regenSess.MessageCount, totalMessages-1)
	}

	deadline := time.Now().Add(5 * time.Second)
	var det *domain.ChatSessionDetail
	for time.Now().Before(deadline) {
		det, _ = sched.GetChatSession(ctx, sess.ID)
		if det != nil && !det.Running && len(det.Messages) > 0 && strings.Contains(det.Messages[len(det.Messages)-1].Content, "long-session-reply-1") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if det == nil || det.Running || det.Session.MessageCount != totalMessages {
		t.Fatalf("expected MessageCount=%d after regenerate completes, got %+v", totalMessages, det)
	}

	// 2. Edit & resend the tail user message -> deletes 1 tail assistant reply, so immediate MessageCount must be 209 (>= 209, NOT <= 200).
	editRes, err := sched.EditAndResendChatMessage(ctx, sess.ID, lastUserID, "updated-tail-question")
	if err != nil {
		t.Fatalf("EditAndResendChatMessage: %v", err)
	}
	editSess := editRes["session"].(domain.ChatSession)
	if editSess.MessageCount != totalMessages-1 {
		t.Fatalf("EditAndResendChatMessage collapsed MessageCount: got %d, want %d", editSess.MessageCount, totalMessages-1)
	}

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		det, _ = sched.GetChatSession(ctx, sess.ID)
		if det != nil && !det.Running && len(det.Messages) > 0 && strings.Contains(det.Messages[len(det.Messages)-1].Content, "long-session-reply-2") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if det == nil || det.Running || det.Session.MessageCount != totalMessages {
		t.Fatalf("expected MessageCount=%d after edit-and-resend completes, got %+v", totalMessages, det)
	}
	if det.Messages[len(det.Messages)-2].Content != "updated-tail-question" {
		t.Fatalf("expected edited user content persisted, got %q", det.Messages[len(det.Messages)-2].Content)
	}
}
