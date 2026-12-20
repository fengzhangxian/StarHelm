package sync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"starhelm/internal/domain"
)

func TestWave27EnsureAttachmentLocalPathTraversal(t *testing.T) {
	ctx := context.Background()
	_, engA, stB, engB, _ := setupTwoEnginesWithSharedMemoryMailbox(t, nil)

	payload := []byte("wave27-attachment-traversal-test-payload")
	sum := sha256.Sum256(payload)
	blobHash := hex.EncodeToString(sum[:])
	if err := engA.UploadBlob(ctx, blobHash, payload); err != nil {
		t.Fatalf("UploadBlob: %v", err)
	}

	baseDir := filepath.Clean(filepath.Join(stB.RootDir(), "attachments"))
	basePrefix := baseDir + string(filepath.Separator)

	cases := []struct {
		name           string
		att            domain.Attachment
		wantDirSegment string
		wantFilePrefix string
		wantFileSuffix string
	}{
		{
			name: "dotdot_task_and_traversal_id_and_dotdot_name",
			att: domain.Attachment{
				ID:         "../../evil",
				TaskID:     "..",
				Name:       "..",
				BlobSHA256: blobHash,
			},
			wantDirSegment: "misc",
			wantFilePrefix: "evil_",
			wantFileSuffix: "attachment.bin",
		},
		{
			name: "windows_backslash_traversal_name",
			att: domain.Attachment{
				ID:         `..\..\evil2`,
				TaskID:     `..\escape`,
				Name:       `..\..\pwn.exe`,
				BlobSHA256: blobHash,
			},
			wantDirSegment: "escape",
			wantFilePrefix: "evil2_",
			wantFileSuffix: "pwn.exe",
		},
		{
			name: "empty_ids_and_volume_prefixed_name",
			att: domain.Attachment{
				ID:         "",
				TaskID:     "",
				Name:       `C:\Windows\System32\cmd.exe`,
				BlobSHA256: blobHash,
			},
			wantDirSegment: "misc",
			wantFilePrefix: "att_",
			wantFileSuffix: "cmd.exe",
		},
		{
			name: "unix_absolute_and_dots_only",
			att: domain.Attachment{
				ID:         "...",
				TaskID:     "///",
				Name:       ".",
				BlobSHA256: blobHash,
			},
			wantDirSegment: "misc",
			wantFilePrefix: "att_",
			wantFileSuffix: "attachment.bin",
		},
		{
			name: "drive_relative_name",
			att: domain.Attachment{
				ID:         "../id-9",
				TaskID:     "task-7",
				Name:       "C:sneaky.txt",
				BlobSHA256: blobHash,
			},
			wantDirSegment: "task-7",
			wantFilePrefix: "id-9_",
			wantFileSuffix: "sneaky.txt",
		},
		{
			name: "valid_normal_attachment",
			att: domain.Attachment{
				ID:         "att_ok-1",
				TaskID:     "task_ok-2",
				Name:       "design.md",
				BlobSHA256: blobHash,
			},
			wantDirSegment: "task_ok-2",
			wantFilePrefix: "att_ok-1_",
			wantFileSuffix: "design.md",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			localPath, err := engB.EnsureAttachmentLocal(ctx, tc.att, "")
			if err != nil {
				t.Fatalf("EnsureAttachmentLocal(%+v): %v", tc.att, err)
			}
			cleaned := filepath.Clean(localPath)
			if !strings.HasPrefix(cleaned, basePrefix) {
				t.Fatalf("escaped attachments dir: got %q, want prefix %q", cleaned, basePrefix)
			}
			rel, err := filepath.Rel(baseDir, cleaned)
			if err != nil {
				t.Fatalf("filepath.Rel: %v", err)
			}
			if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				t.Fatalf("relative path escapes baseDir: %q", rel)
			}
			parts := strings.Split(rel, string(filepath.Separator))
			if len(parts) != 2 {
				t.Fatalf("expected <safeTask>/<safeID>_<safeName> under attachments/, got rel=%q", rel)
			}
			if parts[0] != tc.wantDirSegment {
				t.Fatalf("unexpected sanitized task dir %q (want %q)", parts[0], tc.wantDirSegment)
			}
			fileName := parts[1]
			if !strings.HasPrefix(fileName, tc.wantFilePrefix) || !strings.HasSuffix(fileName, tc.wantFileSuffix) {
				t.Fatalf("unexpected sanitized filename %q (want prefix %q, suffix %q)", fileName, tc.wantFilePrefix, tc.wantFileSuffix)
			}
			got, err := os.ReadFile(cleaned)
			if err != nil {
				t.Fatalf("ReadFile(%q): %v", cleaned, err)
			}
			if !bytes.Equal(got, payload) {
				t.Fatalf("payload mismatch: got %q want %q", got, payload)
			}
		})
	}
}
