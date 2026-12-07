package scheduler

import (
	"fmt"
	"strings"
	"testing"
)

func TestComputeScreenLineDelta(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&sb, "line-%03d: 历史终端输出内容用于模拟真实长会话记录 abcdefghij\n", i)
	}
	base := sb.String() + "tail-old"
	baseNL := strings.Count(base, "\n")

	// 1. Modify only the last line & append 2 new lines -> >98% byte reduction!
	next := sb.String() + "tail-updated\nnew-line-1\nnew-line-2"
	keep, tail, nextNL, ok := computeScreenLineDelta(base, baseNL, next)
	if !ok {
		t.Fatalf("expected delta ok=true")
	}
	if keep != 200 || tail != "tail-updated\nnew-line-1\nnew-line-2" || nextNL != 202 {
		t.Fatalf("unexpected delta: keep=%d tail=%q nextNL=%d", keep, tail, nextNL)
	}
	// Reconstruct via JS-equivalent line splice and verify byte-for-byte parity!
	rebuiltLines := append(strings.Split(base, "\n")[:keep], strings.Split(tail, "\n")...)
	if got := strings.Join(rebuiltLines, "\n"); got != next {
		t.Fatalf("reconstructed mismatch!\ngot len=%d want len=%d", len(got), len(next))
	}

	// 2. Pure newline-prefixed append right after base
	nextAppend := base + "\nappended-line-1\nappended-line-2"
	keep2, tail2, nextNL2, ok2 := computeScreenLineDelta(base, baseNL, nextAppend)
	if !ok2 || keep2 != 201 || tail2 != "appended-line-1\nappended-line-2" || nextNL2 != 202 {
		t.Fatalf("unexpected pure append delta: ok=%v keep=%d tail=%q nextNL=%d", ok2, keep2, tail2, nextNL2)
	}
	rebuilt2 := append(strings.Split(base, "\n")[:keep2], strings.Split(tail2, "\n")...)
	if got := strings.Join(rebuilt2, "\n"); got != nextAppend {
		t.Fatalf("pure append reconstructed mismatch")
	}
}
