package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestWave26ChatStopTurnLeaseSafety(t *testing.T) {
	t.Run("TurnBTakeoverBeforeTurnAExits_DoesNotStealLease", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		defer st.Close()

		var reqCount atomic.Int32
		turnAEntered := make(chan struct{})
		turnBEntered := make(chan struct{})
		turnBRelease := make(chan struct{})
		releaseMock := make(chan struct{})

		mockSSE := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := reqCount.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)

			emitChunk := func(txt string) {
				payload, _ := json.Marshal(map[string]any{
					"choices": []map[string]any{{"delta": map[string]any{"content": txt}}},
				})
				_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
				if flusher != nil {
					flusher.Flush()
				}
			}

			if n == 1 {
				emitChunk("TurnA-partial")
				close(turnAEntered)
				select {
				case <-r.Context().Done():
				case <-releaseMock:
				}
				return
			}

			emitChunk("TurnB-reply")
			close(turnBEntered)
			select {
			case <-turnBRelease:
			case <-r.Context().Done():
				return
			case <-releaseMock:
				return
			}
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}))
		defer mockSSE.Close()
		defer close(releaseMock)

		ctx := context.Background()
		cfg, _ := st.LoadSettings(ctx)
		cfg.CloudAIProtocol = "openai"
		cfg.CloudAIBaseURL = mockSSE.URL + "/v1"
		cfg.CloudAIAPIKey = "sk-wave26-test"
		cfg.CloudAIModel = "gpt-4o-mini"
		if err := st.SaveSettings(ctx, cfg); err != nil {
			t.Fatalf("SaveSettings: %v", err)
		}

		sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
		sess, err := sched.CreateChatSession(ctx, "lease-race", string(domain.StationCloudAI), "", nil)
		if err != nil {
			t.Fatalf("CreateChatSession: %v", err)
		}
		msgA := domain.ChatMessage{
			ID:        "cmsg_turnA",
			SessionID: sess.ID,
			Role:      "user",
			Content:   "第一轮提问",
			CreatedAt: time.Now().UTC(),
		}
		if err := st.SaveChatMessage(ctx, msgA); err != nil {
			t.Fatalf("SaveChatMessage: %v", err)
		}

		var turnAReleased atomic.Int32
		ctxA, ctxCancelA := context.WithCancel(context.Background())
		cancelInvoked := make(chan struct{})
		allowTurnAExit := make(chan struct{})
		var cancelOnce sync.Once
		runStateA := &chatRunState{
			requestID: "req-turnA",
			cancel: func() {
				cancelOnce.Do(func() {
					close(cancelInvoked)
					go func() {
						<-allowTurnAExit
						ctxCancelA()
					}()
				})
			},
			releaseLease: func() { turnAReleased.Add(1) },
			startedAt:    time.Now(),
		}
		sched.chatActive.Store(sess.ID, runStateA)

		turnADone := make(chan struct{})
		go func() {
			defer close(turnADone)
			sched.executeChatTurn(ctxA, runStateA, sess, msgA)
		}()

		select {
		case <-turnAEntered:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for Turn A to start")
		}

		// Stop Turn A; its cancel hook holds Turn A in-flight until Turn B takes over chatActive.
		if !sched.StopChatTurn(sess.ID) {
			t.Fatalf("expected StopChatTurn to return true for active Turn A")
		}
		select {
		case <-cancelInvoked:
		case <-time.After(2 * time.Second):
			t.Fatalf("expected StopChatTurn to invoke Turn A cancel")
		}

		// Turn B immediately starts and swaps into chatActive before Turn A's goroutine exits.
		if _, err := sched.SendChatMessage(ctx, domain.SendChatMessageRequest{
			SessionID: sess.ID,
			Content:   "第二轮紧跟提问",
			StationID: domain.StationCloudAI,
		}); err != nil {
			t.Fatalf("SendChatMessage Turn B: %v", err)
		}
		select {
		case <-turnBEntered:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for Turn B to start")
		}

		curBefore, ok := sched.chatActive.Load(sess.ID)
		if !ok || curBefore == runStateA {
			t.Fatalf("expected Turn B active in chatActive before Turn A exits, got ok=%v same=%v", ok, curBefore == runStateA)
		}

		// Now let cancelled Turn A unwind and run its deferred cleanup.
		close(allowTurnAExit)
		select {
		case <-turnADone:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for Turn A goroutine to exit")
		}

		if got := turnAReleased.Load(); got != 0 {
			t.Fatalf("Turn A deferred cleanup must NOT release lease while Turn B is active; got %d release(s)", got)
		}
		curAfter, ok := sched.chatActive.Load(sess.ID)
		if !ok || curAfter != curBefore {
			t.Fatalf("expected Turn B to remain active in chatActive after Turn A exit")
		}

		// Let Turn B finish cleanly.
		close(turnBRelease)
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if _, stillRunning := sched.chatActive.Load(sess.ID); !stillRunning {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if _, stillRunning := sched.chatActive.Load(sess.ID); stillRunning {
			t.Fatalf("expected Turn B to complete and leave chatActive empty")
		}
	})

	t.Run("StopWithoutTurnB_ReleasesLeaseCleanly", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		defer st.Close()

		turnAEntered := make(chan struct{})
		releaseMock := make(chan struct{})
		mockSSE := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			payload, _ := json.Marshal(map[string]any{
				"choices": []map[string]any{{"delta": map[string]any{"content": "partial"}}},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
			if flusher != nil {
				flusher.Flush()
			}
			close(turnAEntered)
			select {
			case <-r.Context().Done():
			case <-releaseMock:
			}
		}))
		defer mockSSE.Close()
		defer close(releaseMock)

		ctx := context.Background()
		cfg, _ := st.LoadSettings(ctx)
		cfg.CloudAIProtocol = "openai"
		cfg.CloudAIBaseURL = mockSSE.URL + "/v1"
		cfg.CloudAIAPIKey = "sk-wave26-test"
		cfg.CloudAIModel = "gpt-4o-mini"
		if err := st.SaveSettings(ctx, cfg); err != nil {
			t.Fatalf("SaveSettings: %v", err)
		}

		sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
		sess, err := sched.CreateChatSession(ctx, "lease-clean-release", string(domain.StationCloudAI), "", nil)
		if err != nil {
			t.Fatalf("CreateChatSession: %v", err)
		}
		msgA := domain.ChatMessage{
			ID:        "cmsg_solo",
			SessionID: sess.ID,
			Role:      "user",
			Content:   "单轮提问",
			CreatedAt: time.Now().UTC(),
		}
		if err := st.SaveChatMessage(ctx, msgA); err != nil {
			t.Fatalf("SaveChatMessage: %v", err)
		}

		var turnAReleased atomic.Int32
		ctxA, ctxCancelA := context.WithCancel(context.Background())
		runStateA := &chatRunState{
			requestID:    "req-solo",
			cancel:       ctxCancelA,
			releaseLease: func() { turnAReleased.Add(1) },
			startedAt:    time.Now(),
		}
		sched.chatActive.Store(sess.ID, runStateA)

		turnADone := make(chan struct{})
		go func() {
			defer close(turnADone)
			sched.executeChatTurn(ctxA, runStateA, sess, msgA)
		}()

		select {
		case <-turnAEntered:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for Turn A to start")
		}

		if !sched.StopChatTurn(sess.ID) {
			t.Fatalf("expected StopChatTurn to return true")
		}
		select {
		case <-turnADone:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for Turn A to exit")
		}

		if got := turnAReleased.Load(); got != 1 {
			t.Fatalf("expected Turn A lease released exactly once when no Turn B exists, got %d", got)
		}
	})

	t.Run("DeleteChatSessionWithActiveTurn_NoSelfDeadlock", func(t *testing.T) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		defer st.Close()

		turnAEntered := make(chan struct{})
		releaseMock := make(chan struct{})
		mockSSE := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			payload, _ := json.Marshal(map[string]any{
				"choices": []map[string]any{{"delta": map[string]any{"content": "partial"}}},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
			if flusher != nil {
				flusher.Flush()
			}
			close(turnAEntered)
			select {
			case <-r.Context().Done():
			case <-releaseMock:
			}
		}))
		defer mockSSE.Close()
		defer close(releaseMock)

		ctx := context.Background()
		cfg, _ := st.LoadSettings(ctx)
		cfg.CloudAIProtocol = "openai"
		cfg.CloudAIBaseURL = mockSSE.URL + "/v1"
		cfg.CloudAIAPIKey = "sk-wave26-test"
		cfg.CloudAIModel = "gpt-4o-mini"
		if err := st.SaveSettings(ctx, cfg); err != nil {
			t.Fatalf("SaveSettings: %v", err)
		}

		sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
		sess, err := sched.CreateChatSession(ctx, "delete-active", string(domain.StationCloudAI), "", nil)
		if err != nil {
			t.Fatalf("CreateChatSession: %v", err)
		}
		msgA := domain.ChatMessage{
			ID:        "cmsg_del",
			SessionID: sess.ID,
			Role:      "user",
			Content:   "删除中提问",
			CreatedAt: time.Now().UTC(),
		}
		if err := st.SaveChatMessage(ctx, msgA); err != nil {
			t.Fatalf("SaveChatMessage: %v", err)
		}

		var turnAReleased atomic.Int32
		ctxA, ctxCancelA := context.WithCancel(context.Background())
		runStateA := &chatRunState{
			requestID:    "req-del",
			cancel:       ctxCancelA,
			releaseLease: func() { turnAReleased.Add(1) },
			startedAt:    time.Now(),
		}
		sched.chatActive.Store(sess.ID, runStateA)

		turnADone := make(chan struct{})
		go func() {
			defer close(turnADone)
			sched.executeChatTurn(ctxA, runStateA, sess, msgA)
		}()

		select {
		case <-turnAEntered:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for Turn A to start")
		}

		delErrCh := make(chan error, 1)
		go func() {
			delErrCh <- sched.DeleteChatSession(ctx, sess.ID)
		}()

		select {
		case err := <-delErrCh:
			if err != nil {
				t.Fatalf("DeleteChatSession failed: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("DeleteChatSession deadlocked while stopping active chat turn")
		}

		select {
		case <-turnADone:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for cancelled turn to finish after DeleteChatSession")
		}
		if got := turnAReleased.Load(); got != 1 {
			t.Fatalf("expected lease released once after DeleteChatSession, got %d", got)
		}
	})
}
