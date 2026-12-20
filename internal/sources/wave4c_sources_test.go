package sources

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestMergeSourceMediaPreservesBlobSHA256(t *testing.T) {
	existing := []domain.SourceMedia{
		{
			ID:         "dt_m_abc",
			Name:       "screenshot.png",
			Kind:       "image",
			Source:     "dingtalk",
			RemoteID:   "$media_123",
			LocalPath:  `C:\cache\screenshot.png`,
			BlobSHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		},
	}
	incoming := []domain.SourceMedia{
		{
			ID:       "dt_m_new",
			Name:     "screenshot.png",
			Kind:     "image",
			Source:   "dingtalk",
			RemoteID: "$media_123",
		},
	}

	merged := MergeSourceMedia(existing, incoming)
	if len(merged) != 1 {
		t.Fatalf("expected 1 merged media item, got %d", len(merged))
	}
	if merged[0].BlobSHA256 != existing[0].BlobSHA256 {
		t.Fatalf("expected BlobSHA256 %q preserved, got %q", existing[0].BlobSHA256, merged[0].BlobSHA256)
	}
	if merged[0].LocalPath != existing[0].LocalPath {
		t.Fatalf("expected LocalPath %q preserved, got %q", existing[0].LocalPath, merged[0].LocalPath)
	}

	// Incoming non-empty BlobSHA256 should populate when existing had none.
	existingNoBlob := []domain.SourceMedia{{ID: "m1", RemoteID: "r1", Name: "a.png"}}
	incomingWithBlob := []domain.SourceMedia{{ID: "m1", RemoteID: "r1", Name: "a.png", BlobSHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}
	merged2 := MergeSourceMedia(existingNoBlob, incomingWithBlob)
	if len(merged2) != 1 || merged2[0].BlobSHA256 != incomingWithBlob[0].BlobSHA256 {
		t.Fatalf("expected incoming BlobSHA256 adopted, got %+v", merged2)
	}
}

func TestInspectDWSJSONResultRejectsOKFalseAndStringError(t *testing.T) {
	cases := []struct {
		name        string
		raw         string
		wantSentID  string
		wantErrPart string
	}{
		{
			name:        "ok false with message",
			raw:         `{"ok":false,"message":"rate limit exceeded"}`,
			wantErrPart: "rate limit exceeded",
		},
		{
			name:        "ok false bare",
			raw:         `{"ok":false}`,
			wantErrPart: "未成功",
		},
		{
			name:        "string error field",
			raw:         `{"error":"invalid conversation id"}`,
			wantErrPart: "invalid conversation id",
		},
		{
			name:        "object error field",
			raw:         `{"error":{"message":"token expired"}}`,
			wantErrPart: "token expired",
		},
		{
			name:        "ok true with message id",
			raw:         `{"ok":true,"data":{"openMessageId":"msg_ok_99"}}`,
			wantSentID:  "msg_ok_99",
			wantErrPart: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sentID, errMsg := inspectDWSJSONResult([]byte(tc.raw))
			if tc.wantErrPart != "" {
				if !strings.Contains(errMsg, tc.wantErrPart) {
					t.Fatalf("expected errMsg containing %q, got %q (sentID=%q)", tc.wantErrPart, errMsg, sentID)
				}
				if sentID != "" {
					t.Fatalf("expected empty sentID on error, got %q", sentID)
				}
				return
			}
			if errMsg != "" {
				t.Fatalf("expected no error, got %q", errMsg)
			}
			if sentID != tc.wantSentID {
				t.Fatalf("expected sentID %q, got %q", tc.wantSentID, sentID)
			}
		})
	}
}

func TestDWSMetaCachesLazyEvictionCap(t *testing.T) {
	dtDirMu.Lock()
	defer dtDirMu.Unlock()

	origMembers := dtGroupMembersMap
	origConv := dtConvInfoMap
	origBrief := dtMsgBriefMap
	defer func() {
		dtGroupMembersMap = origMembers
		dtConvInfoMap = origConv
		dtMsgBriefMap = origBrief
	}()

	dtGroupMembersMap = map[string]dtGroupMembersEntry{}
	dtConvInfoMap = map[string]dtConvInfoEntry{}
	dtMsgBriefMap = map[string]dtMsgBriefEntry{}

	now := time.Now()
	for i := 0; i < dtMetaCacheMaxEntries+40; i++ {
		k := fmt.Sprintf("k_%03d", i)
		ts := now.Add(-time.Duration(i) * time.Second)
		if i < 20 {
			ts = now.Add(-40 * time.Minute) // expired
		}
		dtGroupMembersMap[k] = dtGroupMembersEntry{FetchedAt: ts}
		dtConvInfoMap[k] = dtConvInfoEntry{FetchedAt: ts}
		dtMsgBriefMap[k] = dtMsgBriefEntry{FetchedAt: ts}
	}
	pruneDTGroupMembersLocked(now)
	pruneDTConvInfoLocked(now)
	pruneDTMsgBriefLocked(now)

	if len(dtGroupMembersMap) > dtMetaCacheMaxEntries {
		t.Fatalf("dtGroupMembersMap exceeded cap: %d", len(dtGroupMembersMap))
	}
	if len(dtConvInfoMap) > dtMetaCacheMaxEntries {
		t.Fatalf("dtConvInfoMap exceeded cap: %d", len(dtConvInfoMap))
	}
	if len(dtMsgBriefMap) > dtMetaCacheMaxEntries {
		t.Fatalf("dtMsgBriefMap exceeded cap: %d", len(dtMsgBriefMap))
	}
	if _, stillThere := dtConvInfoMap["k_000"]; stillThere {
		t.Fatalf("expected expired entry k_000 evicted")
	}
}
