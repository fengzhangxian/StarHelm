package app

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"starhelm/internal/agents"
	"starhelm/internal/probe"
	"starhelm/internal/scheduler"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestWave30_IsUTF8TextSampleBoundaryAndBinary(t *testing.T) {
	// Construct a >8 KB UTF-8 Chinese buffer where a 3-byte rune ("中" = 0xE4 0xB8 0xAD)
	// straddles byte 8191 with either 1-byte or 2-byte cutoff inside the 8192-byte window.
	cjk := []byte("中") // 3 bytes: 0xE4, 0xB8, 0xAD
	if len(cjk) != 3 {
		t.Fatalf("expected 3-byte CJK rune, got %d", len(cjk))
	}

	// 1-byte cutoff: 8191 ASCII bytes + first byte (0xE4) of "中" at index 8191.
	buf1 := make([]byte, 8192)
	for i := 0; i < 8191; i++ {
		buf1[i] = 'a'
	}
	buf1[8191] = cjk[0]
	if utf8.Valid(buf1) {
		t.Fatalf("sanity check failed: 1-byte cutoff buffer must be raw-invalid UTF-8")
	}
	if !isUTF8TextSample(buf1, len(buf1)) {
		t.Fatalf("expected 1-byte CJK split at byte 8191 to be classified as valid UTF-8 text")
	}

	// 2-byte cutoff: 8190 ASCII bytes + first 2 bytes (0xE4, 0xB8) of "中" at indices 8190..8191.
	buf2 := make([]byte, 8192)
	for i := 0; i < 8190; i++ {
		buf2[i] = 'b'
	}
	buf2[8190] = cjk[0]
	buf2[8191] = cjk[1]
	if utf8.Valid(buf2) {
		t.Fatalf("sanity check failed: 2-byte cutoff buffer must be raw-invalid UTF-8")
	}
	if !isUTF8TextSample(buf2, len(buf2)) {
		t.Fatalf("expected 2-byte CJK split at byte 8191 to be classified as valid UTF-8 text")
	}

	// 3-byte cutoff of a 4-byte emoji rune at byte 8189..8191.
	emoji := []byte("🚀") // 4 bytes
	buf3 := make([]byte, 8192)
	for i := 0; i < 8189; i++ {
		buf3[i] = 'c'
	}
	copy(buf3[8189:], emoji[:3])
	if !isUTF8TextSample(buf3, len(buf3)) {
		t.Fatalf("expected 3-byte 4-byte-rune split at byte 8191 to be classified as valid UTF-8 text")
	}

	// Short file (n < len(head)) with trailing invalid UTF-8 byte MUST NOT be trimmed.
	shortBuf := make([]byte, 8192)
	copy(shortBuf, []byte("hello"))
	shortBuf[5] = 0xE4
	if isUTF8TextSample(shortBuf, 6) {
		t.Fatalf("expected short file with trailing invalid UTF-8 byte to be rejected as binary")
	}

	// Binary file containing NUL byte (interior or at byte 8191) MUST be rejected.
	nulInterior := bytes.Repeat([]byte("a"), 8192)
	nulInterior[500] = 0x00
	if isUTF8TextSample(nulInterior, len(nulInterior)) {
		t.Fatalf("expected buffer with interior NUL byte to be rejected")
	}
	nulTail := bytes.Repeat([]byte("a"), 8192)
	nulTail[8191] = 0x00
	if isUTF8TextSample(nulTail, len(nulTail)) {
		t.Fatalf("expected buffer with trailing NUL byte to be rejected")
	}

	// Binary file with invalid UTF-8 bytes in the interior MUST be rejected.
	invalidInterior := bytes.Repeat([]byte("a"), 8192)
	invalidInterior[4000] = 0xFF
	invalidInterior[4001] = 0xFE
	if isUTF8TextSample(invalidInterior, len(invalidInterior)) {
		t.Fatalf("expected buffer with invalid UTF-8 in interior to be rejected")
	}

	// Empty file is valid text.
	if !isUTF8TextSample(make([]byte, 8192), 0) {
		t.Fatalf("expected empty file sample to be valid UTF-8 text")
	}
}

func TestWave30_PreviewLocalFileUTF8CJKBoundaryAndBinary(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)

	workDir := t.TempDir()

	// 1. Extensionless README (>8 KB): 3-byte CJK rune straddles byte 8191 with 1-byte cutoff.
	//    8191 bytes prefix ("中" * 2730 = 8190 bytes + "a" = 8191 bytes) + "中文文档说明\n"
	readme1Path := filepath.Join(workDir, "README")
	prefix1 := strings.Repeat("中", 2730) + "a" // 8191 bytes
	content1 := prefix1 + "中文文档说明：跨越 8KB 边界（1字节截断）\n"
	if len(prefix1) != 8191 || len(content1) <= 8192 {
		t.Fatalf("unexpected fixture sizes: prefix1=%d content1=%d", len(prefix1), len(content1))
	}
	if err := os.WriteFile(readme1Path, []byte(content1), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}

	raw1, _ := json.Marshal(map[string]any{"path": readme1Path})
	res1, err := svc.Call(ctx, "previewLocalFile", raw1)
	if err != nil {
		t.Fatalf("previewLocalFile README (1-byte cutoff): %v", err)
	}
	m1 := res1.(map[string]any)
	if m1["kind"] != "code" || m1["lang"] != "text" || m1["mimeType"] != "text/plain" {
		t.Fatalf("expected 1-byte cutoff CJK README previewed as text (kind=code, lang=text), got kind=%v lang=%v mime=%v", m1["kind"], m1["lang"], m1["mimeType"])
	}
	if gotContent, _ := m1["content"].(string); gotContent != content1 {
		t.Fatalf("expected full UTF-8 content preserved for 1-byte cutoff README, len got=%d want=%d", len(gotContent), len(content1))
	}

	// 2. Extensionless CHANGELOG (>8 KB): 3-byte CJK rune straddles byte 8191 with 2-byte cutoff.
	//    8190 bytes prefix ("中" * 2730 = 8190 bytes) + "更新日志内容\n"
	changelog2Path := filepath.Join(workDir, "CHANGELOG")
	prefix2 := strings.Repeat("中", 2730) // 8190 bytes
	content2 := prefix2 + "更新日志内容：跨越 8KB 边界（2字节截断）\n"
	if len(prefix2) != 8190 || len(content2) <= 8192 {
		t.Fatalf("unexpected fixture sizes: prefix2=%d content2=%d", len(prefix2), len(content2))
	}
	if err := os.WriteFile(changelog2Path, []byte(content2), 0o644); err != nil {
		t.Fatalf("write CHANGELOG: %v", err)
	}

	raw2, _ := json.Marshal(map[string]any{"path": changelog2Path})
	res2, err := svc.Call(ctx, "previewLocalFile", raw2)
	if err != nil {
		t.Fatalf("previewLocalFile CHANGELOG (2-byte cutoff): %v", err)
	}
	m2 := res2.(map[string]any)
	if m2["kind"] != "code" || m2["lang"] != "text" || m2["mimeType"] != "text/plain" {
		t.Fatalf("expected 2-byte cutoff CJK CHANGELOG previewed as text (kind=code, lang=text), got kind=%v lang=%v mime=%v", m2["kind"], m2["lang"], m2["mimeType"])
	}
	if gotContent, _ := m2["content"].(string); gotContent != content2 {
		t.Fatalf("expected full UTF-8 content preserved for 2-byte cutoff CHANGELOG, len got=%d want=%d", len(gotContent), len(content2))
	}

	// 3. Real binary file with NUL bytes (>8 KB) MUST still be classified as binary.
	binNulPath := filepath.Join(workDir, "blob_nul.dat")
	binNul := bytes.Repeat([]byte("hello "), 1500)
	binNul[1024] = 0x00
	if err := os.WriteFile(binNulPath, binNul, 0o644); err != nil {
		t.Fatalf("write blob_nul.dat: %v", err)
	}
	rawNul, _ := json.Marshal(map[string]any{"path": binNulPath})
	resNul, err := svc.Call(ctx, "previewLocalFile", rawNul)
	if err != nil {
		t.Fatalf("previewLocalFile blob_nul.dat: %v", err)
	}
	if mNul := resNul.(map[string]any); mNul["kind"] != "binary" {
		t.Fatalf("expected NUL binary file classified as kind=binary, got %+v", mNul["kind"])
	}

	// 4. Real binary file with invalid UTF-8 bytes in the interior (>8 KB, no NUL bytes) MUST still be binary.
	binBadUTF8Path := filepath.Join(workDir, "blob_bad_utf8.dat")
	binBadUTF8 := bytes.Repeat([]byte("text-prefix-"), 800) // >9 KB
	binBadUTF8[512] = 0xFF
	binBadUTF8[513] = 0xFE
	binBadUTF8[514] = 0x80
	if err := os.WriteFile(binBadUTF8Path, binBadUTF8, 0o644); err != nil {
		t.Fatalf("write blob_bad_utf8.dat: %v", err)
	}
	rawBad, _ := json.Marshal(map[string]any{"path": binBadUTF8Path})
	resBad, err := svc.Call(ctx, "previewLocalFile", rawBad)
	if err != nil {
		t.Fatalf("previewLocalFile blob_bad_utf8.dat: %v", err)
	}
	if mBad := resBad.(map[string]any); mBad["kind"] != "binary" {
		t.Fatalf("expected interior invalid-UTF-8 file classified as kind=binary, got %+v", mBad["kind"])
	}
}
