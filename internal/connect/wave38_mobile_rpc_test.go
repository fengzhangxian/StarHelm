package connect

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestWave38MobileSendDingTalkReplyAttachmentSecurity(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()

	var rpcCalls int
	var lastAction string
	var lastReq domain.DingTalkReplyRequest
	mgr := NewManager(Options{
		Store: st,
		RPCFn: func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
			rpcCalls++
			lastAction = action
			lastReq = domain.DingTalkReplyRequest{}
			_ = json.Unmarshal(raw, &lastReq)
			return map[string]any{"ok": true}, nil
		},
	})

	validPNG := base64.StdEncoding.EncodeToString([]byte("fake-png-bytes"))

	t.Run("rejects non-empty local path", func(t *testing.T) {
		rpcCalls = 0
		payload, _ := json.Marshal(domain.DingTalkReplyRequest{
			TaskID:     "t1",
			TargetMode: "group",
			Target:     "研发群",
			Content:    "test",
			Attachments: []domain.DingTalkReplyAttachment{
				{
					Name:       "secret.png",
					Path:       `C:\Users\admin\.ssh\id_rsa`,
					MimeType:   "image/png",
					DataBase64: validPNG,
				},
			},
		})
		resp := mgr.executeMobileRPC(ctx, "dev-pub", connectproto.MobileRPCRequest{
			Action:  "mobile.sendDingTalkReply",
			Payload: payload,
		})
		if resp.OK {
			t.Fatalf("expected non-empty path to be rejected")
		}
		if resp.Code != "invalid_attachment" {
			t.Fatalf("expected code invalid_attachment, got %q (err=%s)", resp.Code, resp.Error)
		}
		if rpcCalls != 0 {
			t.Fatalf("expected desktop RPC not to be called, got %d calls", rpcCalls)
		}
	})

	t.Run("rejects more than 5 attachments", func(t *testing.T) {
		rpcCalls = 0
		atts := make([]domain.DingTalkReplyAttachment, 6)
		for i := range atts {
			atts[i] = domain.DingTalkReplyAttachment{
				Name:       "img.png",
				MimeType:   "image/png",
				DataBase64: validPNG,
			}
		}
		payload, _ := json.Marshal(domain.DingTalkReplyRequest{
			TaskID:      "t1",
			TargetMode:  "group",
			Target:      "研发群",
			Content:     "too many",
			Attachments: atts,
		})
		resp := mgr.executeMobileRPC(ctx, "dev-pub", connectproto.MobileRPCRequest{
			Action:  "mobile.sendDingTalkReply",
			Payload: payload,
		})
		if resp.OK {
			t.Fatalf("expected >5 attachments to be rejected")
		}
		if resp.Code != "invalid_attachment" {
			t.Fatalf("expected code invalid_attachment, got %q (err=%s)", resp.Code, resp.Error)
		}
		if rpcCalls != 0 {
			t.Fatalf("expected desktop RPC not to be called, got %d calls", rpcCalls)
		}
	})

	t.Run("rejects empty base64", func(t *testing.T) {
		rpcCalls = 0
		payload, _ := json.Marshal(domain.DingTalkReplyRequest{
			TaskID:     "t1",
			TargetMode: "group",
			Target:     "研发群",
			Content:    "empty",
			Attachments: []domain.DingTalkReplyAttachment{
				{
					Name:       "empty.png",
					MimeType:   "image/png",
					DataBase64: "   ",
				},
			},
		})
		resp := mgr.executeMobileRPC(ctx, "dev-pub", connectproto.MobileRPCRequest{
			Action:  "mobile.sendDingTalkReply",
			Payload: payload,
		})
		if resp.OK {
			t.Fatalf("expected empty dataBase64 to be rejected")
		}
		if resp.Code != "invalid_attachment" {
			t.Fatalf("expected code invalid_attachment, got %q (err=%s)", resp.Code, resp.Error)
		}
		if rpcCalls != 0 {
			t.Fatalf("expected desktop RPC not to be called, got %d calls", rpcCalls)
		}
	})

	t.Run("rejects non-image MIME", func(t *testing.T) {
		rpcCalls = 0
		payload, _ := json.Marshal(domain.DingTalkReplyRequest{
			TaskID:     "t1",
			TargetMode: "group",
			Target:     "研发群",
			Content:    "pdf",
			Attachments: []domain.DingTalkReplyAttachment{
				{
					Name:       "doc.pdf",
					MimeType:   "application/pdf",
					DataBase64: validPNG,
				},
			},
		})
		resp := mgr.executeMobileRPC(ctx, "dev-pub", connectproto.MobileRPCRequest{
			Action:  "mobile.sendDingTalkReply",
			Payload: payload,
		})
		if resp.OK {
			t.Fatalf("expected non-image MIME to be rejected")
		}
		if resp.Code != "invalid_mime" {
			t.Fatalf("expected code invalid_mime, got %q (err=%s)", resp.Code, resp.Error)
		}
		if rpcCalls != 0 {
			t.Fatalf("expected desktop RPC not to be called, got %d calls", rpcCalls)
		}
	})

	t.Run("rejects oversized base64", func(t *testing.T) {
		rpcCalls = 0
		oversized := strings.Repeat("A", maxMobileImageBytes*4/3+1025)
		payload, _ := json.Marshal(domain.DingTalkReplyRequest{
			TaskID:     "t1",
			TargetMode: "group",
			Target:     "研发群",
			Content:    "huge",
			Attachments: []domain.DingTalkReplyAttachment{
				{
					Name:       "huge.png",
					MimeType:   "image/png",
					DataBase64: oversized,
				},
			},
		})
		resp := mgr.executeMobileRPC(ctx, "dev-pub", connectproto.MobileRPCRequest{
			Action:  "mobile.sendDingTalkReply",
			Payload: payload,
		})
		if resp.OK {
			t.Fatalf("expected oversized base64 to be rejected")
		}
		if resp.Code != "payload_too_large" {
			t.Fatalf("expected code payload_too_large, got %q (err=%s)", resp.Code, resp.Error)
		}
		if rpcCalls != 0 {
			t.Fatalf("expected desktop RPC not to be called, got %d calls", rpcCalls)
		}
	})

	t.Run("accepts valid base64 image/png", func(t *testing.T) {
		rpcCalls = 0
		payload, _ := json.Marshal(domain.DingTalkReplyRequest{
			TaskID:     "t1",
			TargetMode: "group",
			Target:     "研发群",
			Content:    "已处理",
			Attachments: []domain.DingTalkReplyAttachment{
				{
					Name:       "proof.png",
					MimeType:   "IMAGE/PNG",
					DataBase64: validPNG,
					IsImage:    true,
				},
			},
		})
		resp := mgr.executeMobileRPC(ctx, "dev-pub", connectproto.MobileRPCRequest{
			Action:  "mobile.sendDingTalkReply",
			Payload: payload,
		})
		if !resp.OK {
			t.Fatalf("expected valid image/png attachment to succeed, got code=%s err=%s", resp.Code, resp.Error)
		}
		if rpcCalls != 1 || lastAction != "sendDingTalkReply" {
			t.Fatalf("expected 1 sendDingTalkReply call, got calls=%d action=%q", rpcCalls, lastAction)
		}
		if !lastReq.NoDesktopFallback {
			t.Fatalf("expected NoDesktopFallback=true")
		}
		if len(lastReq.Attachments) != 1 || lastReq.Attachments[0].DataBase64 != validPNG {
			t.Fatalf("expected attachment preserved, got %#v", lastReq.Attachments)
		}
	})
}

func TestWave38MobileRPCForeignTaskIDSyncKeyRewrite(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	if err := st.SaveTask(ctx, domain.Task{
		ID:         "local-task-w38",
		SyncKey:    "yunxiao:proj:w38-99",
		Source:     domain.SourceYunxiao,
		ExternalID: "w38-99",
		Title:      "Wave38 SyncKey Rewrite Task",
		Status:     domain.StatusReview,
		CreatedAt:  now,
		UpdatedAt:  now,
	}); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	var gotAction string
	var gotPayload map[string]any
	mgr := NewManager(Options{
		Store: st,
		RPCFn: func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
			gotAction = action
			gotPayload = nil
			_ = json.Unmarshal(raw, &gotPayload)
			return map[string]any{"ok": true}, nil
		},
	})

	cases := []struct {
		mobileAction  string
		desktopAction string
		payload       string
		checkFallback bool
	}{
		{
			mobileAction:  "mobile.fetchTaskMeta",
			desktopAction: "fetchTaskMeta",
			payload:       `{"taskId":"foreign-host-task-1","syncKey":"yunxiao:proj:w38-99"}`,
		},
		{
			mobileAction:  "mobile.getDingTalkReplyContext",
			desktopAction: "getDingTalkReplyContext",
			payload:       `{"taskId":"foreign-host-task-2","syncKey":"yunxiao:proj:w38-99"}`,
		},
		{
			mobileAction:  "mobile.polishDingTalkReply",
			desktopAction: "polishDingTalkReply",
			payload:       `{"taskId":"foreign-host-task-3","syncKey":"yunxiao:proj:w38-99","draft":"已修复"}`,
		},
		{
			mobileAction:  "mobile.sendDingTalkReply",
			desktopAction: "sendDingTalkReply",
			payload:       `{"taskId":"foreign-host-task-4","syncKey":"yunxiao:proj:w38-99","targetMode":"group","target":"研发群","content":"已完成"}`,
			checkFallback: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.mobileAction, func(t *testing.T) {
			gotAction = ""
			gotPayload = nil
			resp := mgr.executeMobileRPC(ctx, "dev-pub", connectproto.MobileRPCRequest{
				Action:  tc.mobileAction,
				Payload: json.RawMessage(tc.payload),
			})
			if !resp.OK {
				t.Fatalf("%s failed: code=%s err=%s", tc.mobileAction, resp.Code, resp.Error)
			}
			if gotAction != tc.desktopAction {
				t.Fatalf("expected desktop action %q, got %q", tc.desktopAction, gotAction)
			}
			if gotPayload["taskId"] != "local-task-w38" {
				t.Fatalf("expected taskId rewritten to local-task-w38, got %#v", gotPayload["taskId"])
			}
			if tc.checkFallback {
				if fb, _ := gotPayload["noDesktopFallback"].(bool); !fb {
					t.Fatalf("expected noDesktopFallback=true on sendDingTalkReply")
				}
			}
		})
	}
}

func TestMobileLeanCodeReviewListProjection(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()

	sampleItem := domain.CodeReviewItem{
		ID:          "cr-lean-1",
		RepoName:    "bffoona",
		LocalID:     "390",
		Title:       "release(1.4.0)",
		Description: strings.Repeat("D", 4096),
		ChangeBrief: strings.Repeat("B", 4096),
		DiffPreview: strings.Repeat("X", 8192),
		Summary:     strings.Repeat("摘", 350),
		Status:      domain.CRStatusAwaitingConfirm,
		Files: []domain.CodeReviewDiffFileStat{
			{Path: "src/main.go", Added: 10, DeletedLn: 2},
		},
		History: []domain.CodeReviewRoundRecord{
			{Round: 1, Summary: "round 1", ChangeBrief: "brief 1"},
		},
		Findings: []domain.CodeReviewFinding{
			{
				ID:         "f1",
				Severity:   "blocker",
				FilePath:   "src/main.go",
				Line:       42,
				Title:      "空指针风险",
				Detail:     strings.Repeat("详", 500),
				Suggestion: "加判空",
				Included:   true,
				Published:  false,
				IsDraft:    false,
			},
		},
	}

	mgr := NewManager(Options{
		Store: st,
		RPCFn: func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
			return map[string]any{
				"items": []domain.CodeReviewItem{sampleItem},
				"item":  sampleItem,
			}, nil
		},
	})

	// 1. Without lean flag (legacy mobile clients): full payload preserved.
	legacyResp := mgr.executeMobileRPC(ctx, "dev-pub", connectproto.MobileRPCRequest{
		Action:  "mobile.listCodeReviews",
		Payload: json.RawMessage(`{}`),
	})
	if !legacyResp.OK {
		t.Fatalf("legacy listCodeReviews failed: %s", legacyResp.Error)
	}
	legacyMap := legacyResp.Data.(map[string]any)
	legacyItems := legacyMap["items"].([]domain.CodeReviewItem)
	if len(legacyItems) != 1 || len(legacyItems[0].Files) != 1 || legacyItems[0].ChangeBrief == "" {
		t.Fatalf("expected legacy response to preserve full fields, got %#v", legacyItems)
	}

	// 2. With lean=true: bulky fields stripped from items while single item stays intact.
	leanResp := mgr.executeMobileRPC(ctx, "dev-pub", connectproto.MobileRPCRequest{
		Action:  "mobile.listCodeReviews",
		Payload: json.RawMessage(`{"lean":true}`),
	})
	if !leanResp.OK {
		t.Fatalf("lean listCodeReviews failed: %s", leanResp.Error)
	}
	leanMap := leanResp.Data.(map[string]any)
	leanItems := leanMap["items"].([]domain.CodeReviewItem)
	if len(leanItems) != 1 {
		t.Fatalf("expected 1 lean item, got %d", len(leanItems))
	}
	got := leanItems[0]
	if got.DiffPreview != "" || got.Description != "" || got.ChangeBrief != "" || len(got.Files) != 0 || len(got.History) != 0 {
		t.Fatalf("expected bulky fields stripped, got files=%d history=%d desc=%d brief=%d diff=%d",
			len(got.Files), len(got.History), len(got.Description), len(got.ChangeBrief), len(got.DiffPreview))
	}
	if len([]rune(got.Summary)) > 282 {
		t.Fatalf("expected summary truncated, got %d runes", len([]rune(got.Summary)))
	}
	if len(got.Findings) != 1 || got.Findings[0].Severity != "blocker" || !got.Findings[0].Included || got.Findings[0].Detail != "" {
		t.Fatalf("expected slim finding preserving count/severity/flags without detail, got %#v", got.Findings)
	}
	singleItem := leanMap["item"].(domain.CodeReviewItem)
	if len(singleItem.Files) != 1 || singleItem.ChangeBrief == "" {
		t.Fatalf("expected single item detail preserved untouched")
	}
}
