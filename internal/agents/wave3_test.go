package agents

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func buildMultiTurnCleanTranscript(turns int) string {
	var sb strings.Builder
	for i := 1; i <= turns; i++ {
		fmt.Fprintf(&sb, "> Turn %d: explain module %d architecture and verify edge cases\n\n", i, i)
		fmt.Fprintf(&sb, "● Analyzed module %d carefully.\n", i)
		sb.WriteString("  - Checked interface boundaries, error handling, and concurrency invariants.\n")
		sb.WriteString("  - Confirmed unit tests pass with zero regressions.\n\n")
	}
	return sb.String()
}

func TestCleanOrcaStartupPreambleMultiTurnFastPath(t *testing.T) {
	clean := buildMultiTurnCleanTranscript(25)
	got := CleanOrcaStartupPreamble(clean)
	if got != clean {
		t.Fatalf("expected clean multi-turn transcript to pass through untouched")
	}
	// Verify O(1) fast path (at most 1 tiny <=1KB tailCheck lower-case alloc, zero line splitting!).
	allocs := testing.AllocsPerRun(50, func() {
		_ = CleanOrcaStartupPreamble(clean)
	})
	if allocs > 1 {
		t.Fatalf("expected <=1 heap alloc on clean multi-turn fast path, got %.1f", allocs)
	}

	// Verify actual adjacent duplicate prompts ARE still collapsed!
	dupPrompt := "> 可以，补上。\n\n> 可以，补上。\n● 好的，已补上。"
	cleanedDup := CleanOrcaStartupPreamble(dupPrompt)
	if strings.Count(cleanedDup, "> 可以，补上。") != 1 {
		t.Fatalf("expected adjacent duplicate prompt to collapse to 1, got:\n%s", cleanedDup)
	}
	if !strings.Contains(cleanedDup, "● 好的，已补上。") {
		t.Fatalf("expected assistant output preserved, got:\n%s", cleanedDup)
	}
}

func BenchmarkCleanOrcaStartupPreambleMultiTurn(b *testing.B) {
	screen := buildMultiTurnCleanTranscript(40)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = CleanOrcaStartupPreamble(screen)
	}
}

func TestTranscriptIncrementalParserFeedFileIdleAndAppend(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "session.jsonl")
	line1 := `{"type":"user","message":{"role":"user","content":"Hello Wave 3"}}` + "\n" +
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"First reply ready."}]}}` + "\n"
	if err := os.WriteFile(fp, []byte(line1), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	p := newTranscriptIncrementalParser()
	ctx := context.Background()
	main1, hash1, sz1, _, ok1 := p.FeedFile(ctx, fp)
	if !ok1 || !strings.Contains(main1, "First reply ready.") || sz1 == 0 {
		t.Fatalf("unexpected first FeedFile: ok=%v sz=%d main=%q", ok1, sz1, main1)
	}

	// Idle tick with 0 new bytes must keep identical mainHash and skip rebuildFormattedMain.
	main2, hash2, _, _, ok2 := p.FeedFile(ctx, fp)
	if !ok2 || hash2 != hash1 || main2 != main1 {
		t.Fatalf("expected identical idle result, got hash %q vs %q", hash2, hash1)
	}

	// Append a second turn; FeedFile must pick it up incrementally (including on Windows NTFS).
	f, err := os.OpenFile(fp, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	_, _ = f.WriteString(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Second reply appended."}]}}` + "\n")
	_ = f.Close()

	main3, hash3, _, _, ok3 := p.FeedFile(ctx, fp)
	if !ok3 || hash3 == hash1 || !strings.Contains(main3, "Second reply appended.") {
		t.Fatalf("expected appended line parsed, got ok=%v hash=%q main=%q", ok3, hash3, main3)
	}
}

func BenchmarkTranscriptFeedFileIdle(b *testing.B) {
	dir := b.TempDir()
	fp := filepath.Join(dir, "idle.jsonl")
	var sb strings.Builder
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&sb, `{"type":"user","message":{"role":"user","content":"Turn %d"}}`+"\n", i)
		fmt.Fprintf(&sb, `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Reply %d content"}]}}`+"\n", i)
	}
	if err := os.WriteFile(fp, []byte(sb.String()), 0o644); err != nil {
		b.Fatalf("write: %v", err)
	}
	p := newTranscriptIncrementalParser()
	ctx := context.Background()
	if _, _, _, _, ok := p.FeedFile(ctx, fp); !ok {
		b.Fatalf("initial FeedFile failed")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _, _, _, _ = p.FeedFile(ctx, fp)
	}
}

func TestLocalTranscriptTailerSessionIDRaceAndBackoff(t *testing.T) {
	root := t.TempDir()
	workDir := filepath.Join(root, "work", "StarHelm")
	tailer := newLocalTranscriptTailer(domain.StationClaude, "t1", workDir, "", time.Now())
	tailer.claudeRoot = filepath.Join(root, "claude_projects")
	_ = os.MkdirAll(tailer.claudeRoot, 0o755)

	// 1st Poll misses -> arms 250ms discovery backoff
	_ = tailer.Poll("run1", false)
	tailer.mu.RLock()
	misses1 := tailer.discoverMisses
	next1 := tailer.nextDiscoverTryAt
	tailer.mu.RUnlock()
	if misses1 != 1 || next1.IsZero() {
		t.Fatalf("expected 1 miss and armed backoff, got misses=%d next=%v", misses1, next1)
	}

	// Concurrent SetSessionID + Poll must be race-free and reset backoff on new sessionID!
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			tailer.SetSessionID("sid-wave3-test")
			_ = tailer.getSessionID()
		}(i)
	}
	wg.Wait()
	if got := tailer.getSessionID(); got != "sid-wave3-test" {
		t.Fatalf("expected sid-wave3-test, got %q", got)
	}

	// Place transcript inside deterministic Claude slug directory and verify immediate O(1) discovery.
	slugDir := filepath.Join(tailer.claudeRoot, claudeProjectDirSlug(workDir))
	if err := os.MkdirAll(slugDir, 0o755); err != nil {
		t.Fatalf("mkdir slugDir: %v", err)
	}
	tfp := filepath.Join(slugDir, "sid-wave3-test.jsonl")
	payload := `{"type":"assistant","sessionId":"sid-wave3-test","message":{"role":"assistant","content":[{"type":"text","text":"Found via slug!"}]}}` + "\n"
	if err := os.WriteFile(tfp, []byte(payload), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	delta := tailer.Poll("run1", false)
	if tailer.FilePath() != tfp {
		t.Fatalf("expected discovered path %q, got %q", tfp, tailer.FilePath())
	}
	if delta.LastReply != "Found via slug!" {
		t.Fatalf("expected parsed reply, got %+v", delta)
	}
	if tailer.Offset() <= 0 {
		t.Fatalf("expected non-zero atomic offset after read")
	}

	// Verify Windows NTFS open-handle live append (even while writer handle remains open!).
	if runtime.GOOS == "windows" {
		wf, err := os.OpenFile(tfp, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatalf("open writer: %v", err)
		}
		defer wf.Close()
		_, _ = wf.WriteString(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Live open-handle write!"}]}}` + "\n")
		d2 := tailer.Poll("run1", false)
		if d2.LastReply != "Live open-handle write!" {
			t.Fatalf("expected Windows open-handle append detected, got %+v", d2)
		}
	}
}

func TestExecuteBuiltinToolSearchFilesRespectsContextCancel(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 10; i++ {
		_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%d.txt", i)), []byte("needle line\n"), 0o644)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out, err := executeBuiltinTool(ctx, dir, "", "search_files", map[string]any{"pattern": "needle"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out != "未找到匹配项" {
		t.Fatalf("expected cancelled context to stop WalkDir immediately with no hits, got %q", out)
	}
}

func TestExtractTranscriptWaitingQuestionFromFileCache(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "q.jsonl")
	line := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Analysis body"},{"type":"tool_use","name":"AskUserQuestion","input":{"questions":[{"question":"Pick mode?","options":[{"label":"Fast"},{"label":"Safe"}]}]}}]}}` + "\n"
	if err := os.WriteFile(fp, []byte(line), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	q1 := extractTranscriptWaitingQuestionFromFile(fp, 0)
	if !strings.Contains(q1.Prompt, "Pick mode?") || len(q1.Options) != 2 {
		t.Fatalf("unexpected q1: %+v", q1)
	}
	// Mutating returned slice must not poison cache.
	q1.Options[0] = "MUTATED"
	q2 := extractTranscriptWaitingQuestionFromFile(fp, 0)
	if len(q2.Options) != 2 || q2.Options[0] != "Fast" {
		t.Fatalf("expected cached options protected from mutation, got %+v", q2.Options)
	}
}
