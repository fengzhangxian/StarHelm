package sources

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"starhelm/internal/domain"
)

func TestExtractEmbeddedMediaAndDownload(t *testing.T) {
	// 1. Yunxiao HTML JSON description with embedded screenshot and file ID
	rawYX := `{"htmlValue":"<p>测试环境截图：</p><img src=\"https://oss.example.com/files/abcdef0123456789abcdef0123456789/test-screen.png?Expires=123\" alt=\"测试环境截图.png\" data-file-id=\"abcdef0123456789abcdef0123456789\" /><p>方案文档：[demo-优化方案.md](https://oss.example.com/docs/demo-plan.md)</p>"}`
	media := ExtractEmbeddedMedia(rawYX, "yunxiao")
	if len(media) < 1 {
		t.Fatalf("expected embedded media from Yunxiao HTML, got %d", len(media))
	}
	if media[0].Kind != "image" || media[0].RemoteID != "abcdef0123456789abcdef0123456789" {
		t.Fatalf("unexpected first media: %+v", media[0])
	}

	// 2. Markdown image & file links
	md := "请看截图：![告警图](https://cdn.example.com/img/alert.png)\n详细文档：[方案文档.pdf](https://cdn.example.com/doc/spec.pdf)"
	mdMedia := ExtractEmbeddedMedia(md, "dida365")
	if len(mdMedia) != 2 || mdMedia[0].Kind != "image" || mdMedia[1].Kind != "file" || mdMedia[1].Name != "方案文档.pdf" {
		t.Fatalf("unexpected markdown media: %+v", mdMedia)
	}

	// 3. MergeSourceMedia preserves cached LocalPath
	merged := MergeSourceMedia(
		[]domain.SourceMedia{{ID: "m1", Name: "a.png", Kind: "image", RemoteID: "r1", LocalPath: `C:\cache\a.png`}},
		[]domain.SourceMedia{{ID: "m1", Name: "a.png", Kind: "image", RemoteID: "r1", RemoteURL: "https://new.url/a.png"}},
	)
	if len(merged) != 1 || merged[0].LocalPath != `C:\cache\a.png` || merged[0].RemoteURL != "https://new.url/a.png" {
		t.Fatalf("unexpected merged media: %+v", merged)
	}

	// 4. DownloadMediaFile atomic download
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4})
	}))
	defer srv.Close()

	dir := t.TempDir()
	localPath, sz, mt, err := DownloadMediaFile(context.Background(), srv.URL+"/shot.png", "shot.png", "", dir)
	if err != nil {
		t.Fatalf("DownloadMediaFile failed: %v", err)
	}
	if sz != 12 || !strings.HasPrefix(mt, "image/png") || filepath.Dir(localPath) != dir {
		t.Fatalf("unexpected download result: path=%s sz=%d mt=%s", localPath, sz, mt)
	}
	if _, err := os.Stat(localPath); err != nil {
		t.Fatalf("downloaded file missing: %v", err)
	}

	// 5. Real Yunxiao fileIdentifier= URL extraction & auth-gate detection
	fiURL := "https://devops.aliyun.com/projex/api/workitem/file/url?fileIdentifier=890538ab171d42187ce471040c"
	if got := ExtractYunxiaoFileID(fiURL); got != "890538ab171d42187ce471040c" {
		t.Fatalf("expected fileIdentifier extraction, got %q", got)
	}
	if !IsYunxiaoAuthGateURL(fiURL) {
		t.Fatalf("expected IsYunxiaoAuthGateURL=true for fileIdentifier URL")
	}
	fiMedia := ExtractEmbeddedMedia(`<p><img src="`+fiURL+`" /></p>`, "yunxiao")
	if len(fiMedia) != 1 || fiMedia[0].RemoteID != "890538ab171d42187ce471040c" || !fiMedia[0].Inline {
		t.Fatalf("expected Inline=true & RemoteID from fileIdentifier HTML img, got %+v", fiMedia)
	}
	// 6. cleanRichDescription keeps inline <img> in exact original text position as Markdown ![alt](url)
	cleaned := cleanRichDescription(`{"htmlValue":"<p>预期结果：</p><p>测试环境截图：</p><img src=\"` + fiURL + `\" alt=\"测试截图.png\" /><p>实际结果：生产无数据</p>"}`)
	wantIdx1 := strings.Index(cleaned, "测试环境截图：")
	wantIdx2 := strings.Index(cleaned, "![测试截图.png]("+fiURL+")")
	wantIdx3 := strings.Index(cleaned, "实际结果：生产无数据")
	if !(wantIdx1 >= 0 && wantIdx2 > wantIdx1 && wantIdx3 > wantIdx2) {
		t.Fatalf("inline image position not preserved: %q", cleaned)
	}
}

func TestExtractAndMergeYunxiaoMembers(t *testing.T) {
	wi := map[string]any{
		"assignedTo": map[string]any{"id": "6a7ac6bddfcb465c20a097bb", "name": "张工"},
		"creator":    map[string]any{"id": "6ad833ccb35b66ae73f4daa4", "name": "keyman"},
		"verifier":   map[string]any{"id": "6ad833ccb35b66ae73f4daa4", "name": "keyman"},
		"modifier":   map[string]any{"id": "691c536e22061217a21985ff", "name": "李婷婷"},
		"participants": []any{
			map[string]any{"id": "6551bc9044c44519acfec2b6", "name": "陈念鹏"},
		},
	}
	extracted := extractYunxiaoWorkitemMembers(wi)
	merged := MergeMemberOptions(
		[]domain.TaskMemberOption{{ID: "keyman", Name: "keyman", Role: "提出人"}},
		extracted,
		[]domain.TaskMemberOption{{ID: "我", Name: "我"}, {ID: "693785e91a2f30e9eb839233", Name: "邵德", Role: "本项目成员"}},
	)
	if len(merged) != 5 {
		t.Fatalf("expected 5 unique members (excluding '我'), got %d: %+v", len(merged), merged)
	}
	// Bare-name ID for keyman must be upgraded to real Yunxiao user ID while keeping priority position
	if merged[0].Name != "keyman" || merged[0].ID != "6ad833ccb35b66ae73f4daa4" || merged[0].Role != "提出人" {
		t.Fatalf("expected keyman ID upgraded and role kept, got %+v", merged[0])
	}
}

func TestForwardedChatMediaOuterMsgIDAndTruncatedTokenCleanup(t *testing.T) {
	outerMID := "msgOuterGroupFwd123=="
	innerMID := "msgInnerDM456=="
	resID := "@lQDPKH5UB7goRvHNBQDNAk-w2Che1rM_rWgK3d3i2b5KAA"
	objs := []map[string]any{
		{
			"messageId":      outerMID,
			"conversationId": "cidGroup1==",
			"resourceRefs": []any{
				map[string]any{
					"resourceId":     resID,
					"resourceIdType": "mediaId",
					"download": map[string]any{
						"arguments": map[string]any{
							"message-id":           innerMID,
							"open-conversation-id": "cidPrivateDM==",
							"resource-id":          resID,
							"type":                 "mediaId",
						},
					},
				},
			},
		},
	}
	exact := map[string]dtResourceOwnerHit{}
	clean := map[string]dtResourceOwnerHit{}
	indexDingTalkOwnerMessages(objs, exact, clean)
	hit, ok := exact[resID]
	if !ok || hit.MsgID != innerMID || hit.OuterMsgID != outerMID {
		t.Fatalf("expected MsgID=%q OuterMsgID=%q, got %+v (ok=%v)", innerMID, outerMID, hit, ok)
	}

	// Verify CleanDingTalkTextLinks removes dangling truncated `[图片消息](mediaId=...` when complete token exists
	raw := "[图片消息](mediaId=$iwEcAqNqcGcDAQTRDAAF0RAABrC1S6rXuX... [图片消息](mediaId=$iwEcAqNqcGcDAQTRDAAF0RAABrC1S6rXuX_full_id)"
	cleaned := CleanDingTalkTextLinks(raw)
	if cleaned != "[图片消息](mediaId=$iwEcAqNqcGcDAQTRDAAF0RAABrC1S6rXuX_full_id)" {
		t.Fatalf("expected dangling truncated mediaId token removed, got %q", cleaned)
	}
}
