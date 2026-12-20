package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestWave33ListReferencedBlobHashesChatMessageAndSessionCache(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	msgHashUpper := "AABBCCDDEEFF00112233445566778899AABBCCDDEEFF00112233445566778899"
	sessHashUpper := "11223344556677889900AABBCCDDEEFF11223344556677889900AABBCCDDEEFF"
	sessHashAdded := "99887766554433221100ffeeddccbbaa99887766554433221100ffeeddccbbaa"

	sess := domain.ChatSession{
		ID:        "cs_w33_1",
		Title:     "Wave33 Blob Refs",
		CreatedAt: now,
		UpdatedAt: now,
		QueuedMessages: []domain.ChatQueuedMessage{
			{
				ID:        "qm_1",
				Content:   "queued with attachment",
				CreatedAt: now,
				Attachments: []domain.ChatAttachment{
					{
						ID:         "qatt_1",
						Name:       "queued.png",
						BlobSHA256: sessHashUpper,
					},
				},
			},
		},
	}
	if err := st.SaveChatSession(ctx, sess); err != nil {
		t.Fatalf("SaveChatSession: %v", err)
	}

	msg := domain.ChatMessage{
		ID:        "cm_w33_1",
		SessionID: sess.ID,
		Role:      "user",
		Content:   "hello attachment",
		CreatedAt: now,
		Attachments: []domain.ChatAttachment{
			{
				ID:         "matt_1",
				Name:       "msg.png",
				BlobSHA256: msgHashUpper,
			},
		},
	}
	if err := st.SaveChatMessage(ctx, msg); err != nil {
		t.Fatalf("SaveChatMessage: %v", err)
	}

	// 1. Cold chatSessionCache call.
	refs, err := st.ListReferencedBlobHashes(ctx)
	if err != nil {
		t.Fatalf("ListReferencedBlobHashes (cold): %v", err)
	}
	wantMsg := strings.ToLower(msgHashUpper)
	wantSess := strings.ToLower(sessHashUpper)
	if !refs[wantMsg] {
		t.Fatalf("expected chat_messages blob hash %s in refs, got %+v", wantMsg, refs)
	}
	if !refs[wantSess] {
		t.Fatalf("expected chat_sessions queued blob hash %s in refs, got %+v", wantSess, refs)
	}

	// 2. Warm chatSessionCache call must still return both hashes.
	st.chatCacheMu.RLock()
	cacheLoaded := st.chatCache.loaded
	st.chatCacheMu.RUnlock()
	if !cacheLoaded {
		t.Fatalf("expected chatSessionCache to be loaded after ListReferencedBlobHashes")
	}
	refsWarm, err := st.ListReferencedBlobHashes(ctx)
	if err != nil {
		t.Fatalf("ListReferencedBlobHashes (warm): %v", err)
	}
	if !refsWarm[wantMsg] || !refsWarm[wantSess] {
		t.Fatalf("warm cache missing expected hashes: msg=%v sess=%v", refsWarm[wantMsg], refsWarm[wantSess])
	}

	// 3. Updating chat session invalidates cache and exposes newly added queued blob hash.
	sess.QueuedMessages = append(sess.QueuedMessages, domain.ChatQueuedMessage{
		ID:        "qm_2",
		Content:   "second queued attachment",
		CreatedAt: now.Add(time.Second),
		Attachments: []domain.ChatAttachment{
			{
				ID:         "qatt_2",
				Name:       "queued2.png",
				BlobSHA256: "sha256:" + sessHashAdded,
			},
		},
	})
	sess.UpdatedAt = now.Add(time.Second)
	if err := st.SaveChatSession(ctx, sess); err != nil {
		t.Fatalf("SaveChatSession update: %v", err)
	}
	refsAfterUpdate, err := st.ListReferencedBlobHashes(ctx)
	if err != nil {
		t.Fatalf("ListReferencedBlobHashes (after update): %v", err)
	}
	if !refsAfterUpdate[sessHashAdded] {
		t.Fatalf("expected updated chat_sessions blob hash %s in refs, got %+v", sessHashAdded, refsAfterUpdate)
	}
}

func TestWave33ListReferencedBlobHashesFailClosed(t *testing.T) {
	t.Run("canceled_context", func(t *testing.T) {
		st, err := Open(t.TempDir())
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer st.Close()

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()

		refs, err := st.ListReferencedBlobHashes(canceledCtx)
		if err == nil {
			t.Fatalf("expected error on canceled context, got nil (refs=%+v)", refs)
		}
		if refs != nil {
			t.Fatalf("expected nil refs map on error (fail-closed), got %+v", refs)
		}
	})

	t.Run("closed_db", func(t *testing.T) {
		st, err := Open(t.TempDir())
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		_ = st.Close()

		refs, err := st.ListReferencedBlobHashes(context.Background())
		if err == nil {
			t.Fatalf("expected error on closed DB, got nil (refs=%+v)", refs)
		}
		if refs != nil {
			t.Fatalf("expected nil refs map on closed DB (fail-closed), got %+v", refs)
		}
	})

	t.Run("chat_messages_query_failure_fails_closed", func(t *testing.T) {
		ctx := context.Background()
		st, err := Open(t.TempDir())
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer st.Close()

		// Seed a task attachment so Steps 1-3 succeed and would otherwise produce a partial map.
		if _, err := st.db.ExecContext(ctx, `DROP TABLE chat_messages`); err != nil {
			t.Fatalf("DROP TABLE chat_messages: %v", err)
		}

		refs, err := st.ListReferencedBlobHashes(ctx)
		if err == nil {
			t.Fatalf("expected error when chat_messages query fails, got nil (refs=%+v)", refs)
		}
		if refs != nil {
			t.Fatalf("expected nil refs map on chat_messages failure (fail-closed), got %+v", refs)
		}
	})

	t.Run("chat_sessions_cache_load_failure_fails_closed", func(t *testing.T) {
		ctx := context.Background()
		st, err := Open(t.TempDir())
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer st.Close()

		st.invalidateChatSessionsCache()
		if _, err := st.db.ExecContext(ctx, `DROP TABLE chat_sessions`); err != nil {
			t.Fatalf("DROP TABLE chat_sessions: %v", err)
		}

		refs, err := st.ListReferencedBlobHashes(ctx)
		if err == nil {
			t.Fatalf("expected error when chat_sessions cache load fails, got nil (refs=%+v)", refs)
		}
		if refs != nil {
			t.Fatalf("expected nil refs map on chat_sessions failure (fail-closed), got %+v", refs)
		}
	})
}
