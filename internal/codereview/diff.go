package codereview

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"starhelm/internal/domain"
	"starhelm/internal/sysutil"
)

var (
	hunkHeaderRe = regexp.MustCompile(`^@@\s*-(\d+)(?:,(\d+))?\s+\+(\d+)(?:,(\d+))?\s*@@`)
	codeupMRURLRe      = regexp.MustCompile(`https?://codeup\.aliyun\.com/([^/\s]+)/([^/\s]+(?:/[^/\s]+){0,3})/(?:change|merge_requests)/(\d+)`)
	shortMRRefRe       = regexp.MustCompile(`^([A-Za-z0-9_./-]+)\s*(?:#|MR\s*#|!)\s*(\d+)$`)
	workitemSerRe      = regexp.MustCompile(`\b([A-Z][A-Z0-9]{1,9}-\d{1,7})\b`)
	workitemBranchSerRe = regexp.MustCompile(`(?i)(?:^|[/_\-\s])([A-Z][A-Z0-9]{1,9}-\d{1,7})(?:$|[/_\-\s])`)
	workitemURLIDRe    = regexp.MustCompile(`https?://devops\.aliyun\.com/(?:projex/project/[^/\s]+/(?:req|task|bug|workitem)|workitem)/([A-Za-z0-9_-]{8,64})`)
	wipPrefixRe        = regexp.MustCompile(`(?i)^(?:\[?\s*(?:wip|draft|do not merge|dnm|草稿|暂勿合并)\s*\]?[\s:：\-]*)`)
)

// AnnotatedDiffResult carries the line-numbered diff text for AI consumption and exact valid new-file line maps.
type AnnotatedDiffResult struct {
	AnnotatedText string
	PreviewText   string
	ValidNewLines map[string]map[int]bool // normalized filePath -> set of valid new-file line numbers in hunks
	FileStats     []domain.CodeReviewDiffFileStat
	TotalAdded    int
	TotalDeleted  int
	Truncated     bool
	ProdTruncated bool
}

// CountUnifiedDiffStats counts added and deleted code lines in a unified diff string.
func CountUnifiedDiffStats(diff string) (added, deleted int) {
	for _, ln := range strings.Split(strings.ReplaceAll(diff, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(ln, "+++") || strings.HasPrefix(ln, "---") || strings.HasPrefix(ln, "@@") {
			continue
		}
		if strings.HasPrefix(ln, "+") {
			added++
		} else if strings.HasPrefix(ln, "-") {
			deleted++
		}
	}
	return added, deleted
}

// NormalizeDiffPath canonicalizes a relative repository file path for consistent matching.
func NormalizeDiffPath(p string) string {
	p = strings.TrimSpace(p)
	p = strings.ReplaceAll(p, "\\", "/")
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimLeft(p, "/")
	return p
}

// AnnotateUnifiedDiff adds explicit new-file line numbers (e.g. `L142: + ...`) to every hunk line
// so LLMs can cite exact line numbers without manually counting @@ hunk offsets, and builds the
// authoritative set of valid new-file line numbers for inline comment verification.
func AnnotateUnifiedDiff(files []CodeupDiffFile, maxPromptChars, maxPreviewChars int) AnnotatedDiffResult {
	if maxPromptChars <= 0 {
		maxPromptChars = 36000
	}
	if maxPreviewChars <= 0 {
		maxPreviewChars = 24000
	}
	res := AnnotatedDiffResult{
		ValidNewLines: make(map[string]map[int]bool, len(files)),
		FileStats:     make([]domain.CodeReviewDiffFileStat, 0, len(files)),
	}
	var promptBuf strings.Builder
	var previewBuf strings.Builder

	// Prioritize production code / SQL / config files ahead of test files so huge MRs never truncate core logic.
	var prodFiles, testFiles []CodeupDiffFile
	for _, f := range files {
		if isReviewTestFile(fallbackStr(f.NewPath, f.OldPath)) {
			testFiles = append(testFiles, f)
		} else {
			prodFiles = append(prodFiles, f)
		}
	}
	ordered := append(prodFiles, testFiles...)
	testDiffBudget := 6000
	testDiffUsed := 0

	for _, f := range ordered {
		path := NormalizeDiffPath(f.NewPath)
		if path == "" {
			path = NormalizeDiffPath(f.OldPath)
		}
		if path == "" {
			continue
		}
		fIsTest := isReviewTestFile(path)
		fIsNoise := isReviewNoiseFile(path)
		add, del := f.AddedLines, f.DeletedLines
		if add == 0 && del == 0 && f.Diff != "" {
			add, del = CountUnifiedDiffStats(f.Diff)
		}
		if !fIsNoise {
			res.TotalAdded += add
			res.TotalDeleted += del
		}
		res.FileStats = append(res.FileStats, domain.CodeReviewDiffFileStat{
			Path:      path,
			OldPath:   NormalizeDiffPath(f.OldPath),
			NewFile:   f.NewFile,
			Deleted:   f.DeletedFile,
			Renamed:   f.RenamedFile,
			Added:     add,
			DeletedLn: del,
		})

		lineSet := res.ValidNewLines[path]
		if lineSet == nil {
			lineSet = make(map[int]bool)
			res.ValidNewLines[path] = lineSet
		}

		var fileAnnotated strings.Builder
		tag := ""
		if f.NewFile {
			tag = " [新增]"
		} else if f.DeletedFile {
			tag = " [删除]"
		} else if f.RenamedFile {
			tag = fmt.Sprintf(" [重命名自 %s]", NormalizeDiffPath(f.OldPath))
		}
		fileAnnotated.WriteString(fmt.Sprintf("=== FILE: %s%s (+%d / -%d) ===\n", path, tag, add, del))

		if fIsNoise {
			fileAnnotated.WriteString("（锁文件/生成代码/二进制资源，已省略详细 diff）\n\n")
		} else if strings.TrimSpace(f.Diff) == "" {
			fileAnnotated.WriteString("（无文本 diff，可能为二进制或纯重命名）\n\n")
		} else {
			lines := strings.Split(strings.ReplaceAll(f.Diff, "\r\n", "\n"), "\n")
			newLine := 0
			inHunk := false
			for _, ln := range lines {
				if strings.HasPrefix(ln, "diff --git") || strings.HasPrefix(ln, "index ") ||
					strings.HasPrefix(ln, "--- ") || strings.HasPrefix(ln, "+++ ") {
					continue
				}
				if m := hunkHeaderRe.FindStringSubmatch(ln); len(m) >= 4 {
					nStart, _ := strconv.Atoi(m[3])
					newLine = nStart
					inHunk = true
					fileAnnotated.WriteString(ln + "\n")
					continue
				}
				if !inHunk {
					continue
				}
				if strings.HasPrefix(ln, "+") {
					lineSet[newLine] = true
					fileAnnotated.WriteString(fmt.Sprintf("L%d: %s\n", newLine, ln))
					newLine++
				} else if strings.HasPrefix(ln, "-") {
					fileAnnotated.WriteString(fmt.Sprintf("    %s\n", ln))
				} else if strings.HasPrefix(ln, `\`) {
					// "\ No newline at end of file"
					continue
				} else if strings.HasPrefix(ln, " ") {
					// Context line in hunk is also a valid anchor in Codeup inline diffs;
					// skip empty trailing split elements so ValidNewLines never invents line N+1.
					if newLine > 0 {
						lineSet[newLine] = true
						fileAnnotated.WriteString(fmt.Sprintf("L%d: %s\n", newLine, ln))
						newLine++
					}
				}
			}
			fileAnnotated.WriteByte('\n')
		}

		block := fileAnnotated.String()
		if fIsTest && len(prodFiles) > 0 && testDiffUsed+len(block) > testDiffBudget {
			res.Truncated = true
			if testDiffUsed < testDiffBudget {
				summaryLine := fmt.Sprintf("=== FILE: %s [单测文件省略详情，+%d / -%d] ===\n\n", path, add, del)
				if promptBuf.Len()+len(summaryLine) <= maxPromptChars {
					promptBuf.WriteString(summaryLine)
				}
			}
		} else if promptBuf.Len()+len(block) <= maxPromptChars {
			promptBuf.WriteString(block)
			if fIsTest {
				testDiffUsed += len(block)
			}
		} else if !res.Truncated {
			res.Truncated = true
			if !fIsTest {
				res.ProdTruncated = true
			}
			rem := maxPromptChars - promptBuf.Len()
			if rem > 200 {
				promptBuf.WriteString(truncateLinesByBytes(block, rem))
				promptBuf.WriteString("\n...（Diff 过长已截断，其余文件请结合本地只读仓库或文件清单核对）\n")
			}
		} else if !fIsTest {
			res.ProdTruncated = true
		}
		if !fIsNoise && previewBuf.Len()+len(block) <= maxPreviewChars {
			previewBuf.WriteString(block)
		}
	}

	res.AnnotatedText = strings.TrimSpace(promptBuf.String())
	res.PreviewText = strings.TrimSpace(previewBuf.String())
	return res
}

// AnnotateSingleFileDiff formats one changed file's complete unified diff with explicit new-file
// line numbers (never truncated by whole-MR preview budgets) and returns the sorted list of valid
// new-file anchor line numbers for interactive inline comments.
func AnnotateSingleFileDiff(f CodeupDiffFile) (annotated string, validLines []int, added, deleted int) {
	path := NormalizeDiffPath(f.NewPath)
	if path == "" {
		path = NormalizeDiffPath(f.OldPath)
	}
	added, deleted = f.AddedLines, f.DeletedLines
	if added == 0 && deleted == 0 && f.Diff != "" {
		added, deleted = CountUnifiedDiffStats(f.Diff)
	}
	var b strings.Builder
	tag := ""
	if f.NewFile {
		tag = " [新增]"
	} else if f.DeletedFile {
		tag = " [删除]"
	} else if f.RenamedFile {
		tag = fmt.Sprintf(" [重命名自 %s]", NormalizeDiffPath(f.OldPath))
	}
	b.WriteString(fmt.Sprintf("=== FILE: %s%s (+%d / -%d) ===\n", path, tag, added, deleted))
	if strings.TrimSpace(f.Diff) == "" {
		b.WriteString("（无文本 diff，可能为二进制或纯重命名）\n")
		return strings.TrimSpace(b.String()), nil, added, deleted
	}
	lineSet := map[int]bool{}
	lines := strings.Split(strings.ReplaceAll(f.Diff, "\r\n", "\n"), "\n")
	newLine := 0
	inHunk := false
	for _, ln := range lines {
		if strings.HasPrefix(ln, "diff --git") || strings.HasPrefix(ln, "index ") ||
			strings.HasPrefix(ln, "--- ") || strings.HasPrefix(ln, "+++ ") {
			continue
		}
		if m := hunkHeaderRe.FindStringSubmatch(ln); len(m) >= 4 {
			nStart, _ := strconv.Atoi(m[3])
			newLine = nStart
			inHunk = true
			b.WriteString(ln + "\n")
			continue
		}
		if !inHunk {
			continue
		}
		if strings.HasPrefix(ln, "+") {
			lineSet[newLine] = true
			b.WriteString(fmt.Sprintf("L%d: %s\n", newLine, ln))
			newLine++
		} else if strings.HasPrefix(ln, "-") {
			b.WriteString(fmt.Sprintf("    %s\n", ln))
		} else if strings.HasPrefix(ln, `\`) {
			continue
		} else if strings.HasPrefix(ln, " ") && newLine > 0 {
			lineSet[newLine] = true
			b.WriteString(fmt.Sprintf("L%d: %s\n", newLine, ln))
			newLine++
		}
	}
	validLines = make([]int, 0, len(lineSet))
	for l := range lineSet {
		validLines = append(validLines, l)
	}
	sort.Ints(validLines)
	return strings.TrimSpace(b.String()), validLines, added, deleted
}

// ReviewDiffBatch represents one partition of files for full-coverage MR review.
type ReviewDiffBatch struct {
	Index         int
	Total         int
	Files         []string
	AnnotatedText string
	Truncated     bool
}

func truncateLinesByBytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	if nl := strings.LastIndexByte(s[:cut], '\n'); nl > maxBytes/2 {
		cut = nl
	}
	return s[:cut]
}

func isReviewNoiseFile(p string) bool {
	low := strings.ToLower(NormalizeDiffPath(p))
	base := filepath.Base(low)
	switch base {
	case "package-lock.json", "pnpm-lock.yaml", "yarn.lock", "go.sum", "cargo.lock", "poetry.lock", "composer.lock", "bun.lock", "bun.lockb", "uv.lock", "podfile.lock":
		return true
	}
	if strings.HasPrefix(low, "vendor/") || strings.Contains(low, "/vendor/") ||
		strings.HasPrefix(low, "dist/") || strings.Contains(low, "/dist/") ||
		strings.HasPrefix(low, "node_modules/") || strings.Contains(low, "/node_modules/") {
		return true
	}
	for _, suf := range []string{
		".min.js", ".min.css", ".map", ".pb.go", "_gen.go", ".generated.ts", ".generated.go", ".generated.cs",
		".snap", ".svg", ".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".pdf", ".woff", ".woff2", ".ttf", ".eot",
	} {
		if strings.HasSuffix(low, suf) {
			return true
		}
	}
	return false
}

func isReviewTestFile(p string) bool {
	low := strings.ToLower(NormalizeDiffPath(p))
	base := filepath.Base(low)
	return strings.Contains(low, "/test/") || strings.Contains(low, "/__tests__/") ||
		strings.HasSuffix(low, "test.java") || strings.HasSuffix(low, "it.java") ||
		strings.HasSuffix(low, "_test.go") || strings.HasSuffix(low, ".test.ts") ||
		strings.HasSuffix(low, ".spec.ts") || strings.HasSuffix(low, ".test.tsx") ||
		strings.HasSuffix(low, ".spec.tsx") || strings.HasSuffix(low, ".test.js") ||
		strings.HasSuffix(low, ".spec.js") || strings.HasSuffix(low, "_test.py") ||
		strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py")
}

// BuildReviewDiffBatches partitions changed files into bounded, UTF-8-safe review batches.
// Production code/SQL/XML/protocol files are always covered ahead of test files.
func BuildReviewDiffBatches(files []CodeupDiffFile, maxBatchChars int) []ReviewDiffBatch {
	if maxBatchChars <= 0 {
		maxBatchChars = 48000
	}
	if len(files) == 0 {
		return []ReviewDiffBatch{{Index: 1, Total: 1}}
	}

	var prodFiles, testFiles []CodeupDiffFile
	for _, f := range files {
		p := NormalizeDiffPath(fallbackStr(f.NewPath, f.OldPath))
		if p == "" {
			continue
		}
		if isReviewTestFile(p) {
			testFiles = append(testFiles, f)
		} else {
			prodFiles = append(prodFiles, f)
		}
	}
	sort.SliceStable(prodFiles, func(i, j int) bool {
		pi := strings.ToLower(NormalizeDiffPath(fallbackStr(prodFiles[i].NewPath, prodFiles[i].OldPath)))
		pj := strings.ToLower(NormalizeDiffPath(fallbackStr(prodFiles[j].NewPath, prodFiles[j].OldPath)))
		return pi < pj
	})
	sort.SliceStable(testFiles, func(i, j int) bool {
		pi := strings.ToLower(NormalizeDiffPath(fallbackStr(testFiles[i].NewPath, testFiles[i].OldPath)))
		pj := strings.ToLower(NormalizeDiffPath(fallbackStr(testFiles[j].NewPath, testFiles[j].OldPath)))
		return pi < pj
	})
	ordered := append(prodFiles, testFiles...)
	if len(ordered) == 0 {
		return []ReviewDiffBatch{{Index: 1, Total: 1}}
	}

	const maxBatches = 8
	singleFileCap := maxBatchChars * 2
	lastBatchCap := maxBatchChars * 2
	testTotalCap := maxBatchChars * 2
	testCharsUsed := 0

	var batches []ReviewDiffBatch
	var curBuf strings.Builder
	var curFiles []string
	curTruncated := false

	flush := func() {
		if curBuf.Len() == 0 && len(curFiles) == 0 {
			return
		}
		batches = append(batches, ReviewDiffBatch{
			Files:         append([]string(nil), curFiles...),
			AnnotatedText: strings.TrimSpace(curBuf.String()),
			Truncated:     curTruncated,
		})
		curBuf.Reset()
		curFiles = nil
		curTruncated = false
	}

	for _, f := range ordered {
		p := NormalizeDiffPath(fallbackStr(f.NewPath, f.OldPath))
		isTest := isReviewTestFile(p)
		var block string
		fileTrunc := false
		if isReviewNoiseFile(p) {
			add, del := f.AddedLines, f.DeletedLines
			if add == 0 && del == 0 && f.Diff != "" {
				add, del = CountUnifiedDiffStats(f.Diff)
			}
			block = fmt.Sprintf("=== FILE: %s [锁文件/生成代码省略细节，+%d / -%d] ===\n\n", p, add, del)
		} else if isTest && len(prodFiles) > 0 && testCharsUsed >= testTotalCap {
			add, del := f.AddedLines, f.DeletedLines
			if add == 0 && del == 0 && f.Diff != "" {
				add, del = CountUnifiedDiffStats(f.Diff)
			}
			block = fmt.Sprintf("=== FILE: %s [测试文件较多仅保留摘要，+%d / -%d] ===\n\n", p, add, del)
		} else {
			ann, _, _, _ := AnnotateSingleFileDiff(f)
			if len(ann) > singleFileCap {
				ann = truncateLinesByBytes(ann, singleFileCap) + "\n...（单文件 Diff 超长已截断末尾）"
				fileTrunc = true
			}
			block = ann + "\n\n"
			if isTest {
				testCharsUsed += len(block)
			}
		}

		if curBuf.Len() > 0 && curBuf.Len()+len(block) > maxBatchChars && len(batches) < maxBatches-1 {
			flush()
		}
		// Never overflow the final batch unboundedly; summarize overflow files and mark Truncated honestly.
		if len(batches) == maxBatches-1 && curBuf.Len()+len(block) > lastBatchCap {
			add, del := f.AddedLines, f.DeletedLines
			if add == 0 && del == 0 && f.Diff != "" {
				add, del = CountUnifiedDiffStats(f.Diff)
			}
			block = fmt.Sprintf("=== FILE: %s [超出单批上限已省略详文，+%d / -%d] ===\n\n", p, add, del)
			fileTrunc = true
		}
		if fileTrunc {
			curTruncated = true
		}
		curBuf.WriteString(block)
		curFiles = append(curFiles, p)
	}
	flush()

	total := len(batches)
	for i := range batches {
		batches[i].Index = i + 1
		batches[i].Total = total
	}
	return batches
}

// ExtractChangedNewLines parses unified diffs and returns the set of new-file line numbers
// actually modified ('+' lines, plus the nearest surviving new-file anchor line for pure '-' deletions).
func ExtractChangedNewLines(files []CodeupDiffFile) map[string]map[int]bool {
	out := make(map[string]map[int]bool, len(files))
	for _, f := range files {
		path := NormalizeDiffPath(fallbackStr(f.NewPath, f.OldPath))
		if path == "" {
			continue
		}
		lineSet := out[path]
		if lineSet == nil {
			lineSet = make(map[int]bool)
			out[path] = lineSet
		}
		if strings.TrimSpace(f.Diff) == "" {
			continue
		}
		lines := strings.Split(strings.ReplaceAll(f.Diff, "\r\n", "\n"), "\n")
		newLine := 0
		inHunk := false
		for _, ln := range lines {
			if strings.HasPrefix(ln, "diff --git") || strings.HasPrefix(ln, "index ") ||
				strings.HasPrefix(ln, "--- ") || strings.HasPrefix(ln, "+++ ") {
				continue
			}
			if m := hunkHeaderRe.FindStringSubmatch(ln); len(m) >= 4 {
				nStart, _ := strconv.Atoi(m[3])
				newLine = nStart
				inHunk = true
				continue
			}
			if !inHunk {
				continue
			}
			if strings.HasPrefix(ln, "+") {
				if newLine > 0 {
					lineSet[newLine] = true
				}
				newLine++
			} else if strings.HasPrefix(ln, "-") {
				if newLine > 0 {
					lineSet[newLine] = true
				}
			} else if strings.HasPrefix(ln, `\`) {
				continue
			} else if strings.HasPrefix(ln, " ") && newLine > 0 {
				newLine++
			}
		}
	}
	return out
}

func diffPathsMatch(a, b string) bool {
	na := strings.ToLower(NormalizeDiffPath(a))
	nb := strings.ToLower(NormalizeDiffPath(b))
	if na == "" || nb == "" {
		return false
	}
	return na == nb || strings.HasSuffix(na, "/"+nb) || strings.HasSuffix(nb, "/"+na)
}

// FilterIncrementalDiffToMR filters commit-to-commit incremental diff files down to paths
// that belong to the MR itself (or to unresolved previous findings), preventing target-branch
// merges/rebases from polluting follow-up reviews with unrelated commits.
func FilterIncrementalDiffToMR(fullDiffFiles, incDiffFiles []CodeupDiffFile, activePrevFindings []domain.CodeReviewFinding) []CodeupDiffFile {
	if len(incDiffFiles) == 0 {
		return nil
	}
	var allowed []string
	seenAllowed := map[string]bool{}
	addAllowed := func(p string) {
		n := strings.ToLower(NormalizeDiffPath(p))
		if n != "" && !seenAllowed[n] {
			seenAllowed[n] = true
			allowed = append(allowed, n)
		}
	}
	for _, f := range fullDiffFiles {
		addAllowed(f.NewPath)
		addAllowed(f.OldPath)
	}
	for _, pf := range activePrevFindings {
		addAllowed(pf.FilePath)
	}
	if len(allowed) == 0 {
		return nil
	}
	var filtered []CodeupDiffFile
	for _, inc := range incDiffFiles {
		pNew := NormalizeDiffPath(inc.NewPath)
		pOld := NormalizeDiffPath(inc.OldPath)
		matched := false
		for _, a := range allowed {
			if (pNew != "" && diffPathsMatch(pNew, a)) || (pOld != "" && diffPathsMatch(pOld, a)) {
				matched = true
				break
			}
		}
		if matched {
			filtered = append(filtered, inc)
		}
	}
	return filtered
}

// CollectFollowUpFindingSets splits historical findings into:
// - activePrev: findings from the latest round that still require verification (included, and not PASS-accepted suggestions)
// - dismissed: findings explicitly unchecked by the reviewer or non-blocker suggestions accepted via a PASS submission
func CollectFollowUpFindingSets(history []domain.CodeReviewRoundRecord) (activePrev []domain.CodeReviewFinding, dismissed []domain.CodeReviewFinding) {
	if len(history) == 0 {
		return nil, nil
	}
	last := history[len(history)-1]
	lastPassed := strings.EqualFold(strings.TrimSpace(last.SubmittedAs), "PASS")
	seenDismissed := map[string]bool{}
	addDismissed := func(f domain.CodeReviewFinding) {
		k := strings.ToLower(NormalizeDiffPath(f.FilePath)) + "|" + strconv.Itoa(f.Line) + "|" + normalizeFindingTitle(f.Title)
		if seenDismissed[k] {
			return
		}
		seenDismissed[k] = true
		dismissed = append(dismissed, f)
	}

	for _, f := range last.Findings {
		if !f.Included {
			addDismissed(f)
			continue
		}
		if lastPassed && !strings.EqualFold(strings.TrimSpace(f.Severity), "blocker") {
			addDismissed(f)
			continue
		}
		activePrev = append(activePrev, f)
	}

	for _, r := range history[:len(history)-1] {
		rPassed := strings.EqualFold(strings.TrimSpace(r.SubmittedAs), "PASS")
		for _, f := range r.Findings {
			if !f.Included || (rPassed && !strings.EqualFold(strings.TrimSpace(f.Severity), "blocker")) {
				// Do not mark as dismissed if the latest round explicitly still tracks it as active.
				stillActive := false
				for _, af := range activePrev {
					if diffPathsMatch(f.FilePath, af.FilePath) && (findingTitlesSimilar(f.Title, af.Title) || (f.Line > 0 && af.Line > 0 && absInt(f.Line-af.Line) <= 5)) {
						stillActive = true
						break
					}
				}
				if !stillActive {
					addDismissed(f)
				}
			}
		}
	}
	return activePrev, dismissed
}

// SelectIncrementalReviewFiles selects only the subset of MR diff files touched in the latest
// incremental push or referenced by unresolved previous findings, skipping untouched files from
// earlier rounds so follow-up reviews stay fast and never re-nitpick already-cleared code.
func SelectIncrementalReviewFiles(fullDiffFiles, mrIncDiffFiles []CodeupDiffFile, activePrevFindings []domain.CodeReviewFinding) (scoped []CodeupDiffFile, skippedCount int, usedIncremental bool) {
	if len(fullDiffFiles) == 0 {
		return nil, 0, true
	}
	var targets []string
	seenTarget := map[string]bool{}
	addTarget := func(p string) {
		n := strings.ToLower(NormalizeDiffPath(p))
		if n != "" && !seenTarget[n] {
			seenTarget[n] = true
			targets = append(targets, n)
		}
	}
	for _, inc := range mrIncDiffFiles {
		addTarget(inc.NewPath)
		addTarget(inc.OldPath)
	}
	for _, pf := range activePrevFindings {
		addTarget(pf.FilePath)
	}
	for _, f := range fullDiffFiles {
		pNew := NormalizeDiffPath(f.NewPath)
		pOld := NormalizeDiffPath(f.OldPath)
		matched := false
		for _, t := range targets {
			if (pNew != "" && diffPathsMatch(pNew, t)) || (pOld != "" && diffPathsMatch(pOld, t)) {
				matched = true
				break
			}
		}
		if matched {
			scoped = append(scoped, f)
		}
	}
	skippedCount = len(fullDiffFiles) - len(scoped)
	return scoped, skippedCount, true
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func normalizeFindingTitle(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func findingTitlesSimilar(a, b string) bool {
	na := normalizeFindingTitle(a)
	nb := normalizeFindingTitle(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	ra := []rune(na)
	rb := []rune(nb)
	minLen := len(ra)
	if len(rb) < minLen {
		minLen = len(rb)
	}
	if minLen >= 6 && (strings.Contains(na, nb) || strings.Contains(nb, na)) {
		return true
	}
	if len(ra) < 2 || len(rb) < 2 {
		return false
	}
	// Character bigram Dice similarity handles minor phrasing edits like "仍存在..." vs "存在...".
	bgA := make(map[string]int, len(ra)-1)
	for i := 0; i < len(ra)-1; i++ {
		bgA[string(ra[i:i+2])]++
	}
	inter := 0
	for i := 0; i < len(rb)-1; i++ {
		g := string(rb[i : i+2])
		if bgA[g] > 0 {
			inter++
			bgA[g]--
		}
	}
	dice := float64(2*inter) / float64((len(ra)-1)+(len(rb)-1))
	return dice >= 0.48
}

func isLineTouchedInIncremental(filePath string, line int, incChangedLines map[string]map[int]bool) bool {
	if len(incChangedLines) == 0 {
		return false
	}
	var lineSet map[int]bool
	norm := NormalizeDiffPath(filePath)
	if ls, ok := incChangedLines[norm]; ok {
		lineSet = ls
	} else {
		for k, ls := range incChangedLines {
			if diffPathsMatch(k, norm) {
				lineSet = ls
				break
			}
		}
	}
	if lineSet == nil {
		return false
	}
	if line <= 0 {
		return true
	}
	for delta := -5; delta <= 5; delta++ {
		if line+delta > 0 && lineSet[line+delta] {
			return true
		}
	}
	return false
}

func findingMatchesHistoryList(f ParsedReviewFinding, list []domain.CodeReviewFinding) bool {
	for _, h := range list {
		if !diffPathsMatch(f.FilePath, h.FilePath) {
			continue
		}
		if findingTitlesSimilar(f.Title, h.Title) {
			return true
		}
		if f.Line > 0 && h.Line > 0 && absInt(f.Line-h.Line) <= 5 {
			return true
		}
	}
	return false
}

// FilterFollowUpFindings deterministically enforces re-review convergence:
// - All blocker findings are always preserved.
// - Non-blocker suggestions on untouched lines that were previously dismissed/PASS-accepted are dropped.
// - When incremental diff line data is available, brand-new non-blocker suggestions on lines untouched
//   in this push (and not matching an unresolved previous finding) are dropped.
// - If all findings are filtered away, verdict converges cleanly to "pass".
func FilterFollowUpFindings(
	parsed ParsedReviewOutput,
	incChangedLines map[string]map[int]bool,
	hasIncrementalDiff bool,
	activePrev, dismissed []domain.CodeReviewFinding,
) (ParsedReviewOutput, int) {
	if len(parsed.Findings) == 0 {
		return parsed, 0
	}
	kept := make([]ParsedReviewFinding, 0, len(parsed.Findings))
	dropped := 0
	for _, f := range parsed.Findings {
		if strings.EqualFold(strings.TrimSpace(f.Severity), "blocker") {
			kept = append(kept, f)
			continue
		}
		touched := hasIncrementalDiff && isLineTouchedInIncremental(f.FilePath, f.Line, incChangedLines)
		if !touched && findingMatchesHistoryList(f, dismissed) {
			dropped++
			continue
		}
		if hasIncrementalDiff && !touched && !findingMatchesHistoryList(f, activePrev) {
			dropped++
			continue
		}
		kept = append(kept, f)
	}
	if dropped == 0 {
		return parsed, 0
	}
	parsed.Findings = kept
	if len(kept) == 0 {
		parsed.Verdict = "pass"
		parsed.Summary = "已核对上一轮问题修复及本轮增量改动，未发现新的实质问题，已通过。"
	}
	return parsed, dropped
}

// ValidateInlineTarget checks whether (filePath, line) can safely be posted as a Yunxiao INLINE_COMMENT.
// If exact line is not found, it snaps within ±2 lines inside the same changed hunk; otherwise returns false
// so the caller cleanly merges it into the global review comment without losing feedback.
func ValidateInlineTarget(filePath string, line int, valid map[string]map[int]bool) (canonicalPath string, alignedLine int, ok bool) {
	if line <= 0 || len(valid) == 0 {
		return NormalizeDiffPath(filePath), line, false
	}
	norm := NormalizeDiffPath(filePath)
	lineSet, found := valid[norm]
	canonicalPath = norm
	if !found && norm != "" {
		// Suffix match fallback when LLM omits leading sub-directory or adds repo prefix.
		for k, ls := range valid {
			if strings.HasSuffix(k, "/"+norm) || strings.HasSuffix(norm, "/"+k) || strings.EqualFold(k, norm) {
				canonicalPath = k
				lineSet = ls
				found = true
				break
			}
		}
	}
	if !found || len(lineSet) == 0 {
		return canonicalPath, line, false
	}
	if lineSet[line] {
		return canonicalPath, line, true
	}
	for delta := 1; delta <= 2; delta++ {
		if lineSet[line+delta] {
			return canonicalPath, line + delta, true
		}
		if line-delta > 0 && lineSet[line-delta] {
			return canonicalPath, line - delta, true
		}
	}
	return canonicalPath, line, false
}

// EvaluateRiskGuardrails checks high-risk conditions (protected target branch, diff size, sensitive paths)
// that prevent unattended auto-PASS in semi_auto mode.
func EvaluateRiskGuardrails(mr CodeupMR, files []domain.CodeReviewDiffFileStat, totalAdded, totalDeleted int, cfg domain.CodeReviewConfig) ([]string, bool) {
	var flags []string
	if IsDraftOrWIPTitle(mr.Title) {
		flags = append(flags, "标题含 WIP / Draft 标记（禁止自动通过，需人工确认）")
	}
	tbLow := strings.ToLower(strings.TrimSpace(mr.TargetBranch))
	for _, pb := range cfg.ProtectedBranches {
		pbLow := strings.ToLower(strings.TrimSpace(pb))
		if pbLow == "" {
			continue
		}
		if tbLow == pbLow || strings.HasPrefix(tbLow, pbLow+"/") || (pbLow == "prod" && strings.Contains(tbLow, "prod")) {
			flags = append(flags, fmt.Sprintf("目标分支受保护 (%s)", mr.TargetBranch))
			break
		}
	}
	nonNoiseFiles := 0
	for _, f := range files {
		if !isReviewNoiseFile(f.Path) {
			nonNoiseFiles++
		}
	}
	totalLines := totalAdded + totalDeleted
	if cfg.MaxAutoPassLines > 0 && totalLines > cfg.MaxAutoPassLines {
		flags = append(flags, fmt.Sprintf("改动行数较大 (%d 行 > 阈值 %d)", totalLines, cfg.MaxAutoPassLines))
	}
	if cfg.MaxAutoPassFiles > 0 && nonNoiseFiles > cfg.MaxAutoPassFiles {
		flags = append(flags, fmt.Sprintf("改动文件较多 (%d 个 > 阈值 %d)", nonNoiseFiles, cfg.MaxAutoPassFiles))
	}
	matchedKw := map[string]bool{}
	for _, f := range files {
		pLow := strings.ToLower(f.Path)
		for _, kw := range cfg.SensitivePathKeywords {
			kLow := strings.ToLower(strings.TrimSpace(kw))
			if kLow == "" || matchedKw[kLow] {
				continue
			}
			if strings.Contains(pLow, kLow) {
				matchedKw[kLow] = true
				flags = append(flags, fmt.Sprintf("涉及敏感路径 (%s: %s)", kw, filepath.Base(f.Path)))
			}
		}
	}
	return flags, len(flags) > 0
}

// IsDraftOrWIPTitle reports whether an MR title indicates unfinished WIP/Draft work.
func IsDraftOrWIPTitle(title string) bool {
	t := strings.TrimSpace(title)
	if t == "" {
		return false
	}
	return wipPrefixRe.MatchString(t)
}

var (
	serialGluedPrefixes = []string{"ISSUE", "TASK", "REQ", "BUG", "ID", "NO"}
	nonSerialPrefixes   = map[string]bool{
		"UTF": true, "HTTP": true, "HTTPS": true, "SHA": true, "ISO": true,
		"JDK": true, "TLS": true, "AES": true, "MD": true, "RFC": true, "CVE": true,
		"V1": true, "V2": true, "V3": true,
	}
)

// NormalizeWorkitemSerialCandidate cleans accidental glued prefixes like "IDWTFP-2041" -> "WTFP-2041"
// or "BUGWTFP-123" -> "WTFP-123" while preserving genuine short keys like "ID-123" or "REQ-45".
func NormalizeWorkitemSerialCandidate(raw string) string {
	cand := strings.ToUpper(strings.TrimSpace(raw))
	prefix, num, ok := strings.Cut(cand, "-")
	if !ok || len(prefix) < 2 || num == "" {
		return cand
	}
	for _, glued := range serialGluedPrefixes {
		if strings.HasPrefix(prefix, glued) {
			rest := prefix[len(glued):]
			if len(rest) >= 2 && rest[0] >= 'A' && rest[0] <= 'Z' && !nonSerialPrefixes[rest] {
				return rest + "-" + num
			}
		}
	}
	return cand
}

// ExtractLinkedWorkitemSerial finds the first Yunxiao workitem serial (e.g. WTFP-1528) in title/branch/description.
func ExtractLinkedWorkitemSerial(title, desc, branch string) string {
	for _, src := range []string{title, desc} {
		for _, m := range workitemSerRe.FindAllStringSubmatch(src, -1) {
			if len(m) < 2 {
				continue
			}
			cand := NormalizeWorkitemSerialCandidate(m[1])
			if prefix, _, ok := strings.Cut(cand, "-"); ok && len(prefix) >= 2 && !nonSerialPrefixes[prefix] {
				return cand
			}
		}
	}
	if m := workitemBranchSerRe.FindStringSubmatch(branch); len(m) >= 2 {
		cand := NormalizeWorkitemSerialCandidate(m[1])
		// Avoid false positives like "UTF-8" or "HTTP-2" on branch names.
		if prefix, _, ok := strings.Cut(cand, "-"); ok && len(prefix) >= 2 && !nonSerialPrefixes[prefix] {
			return cand
		}
	}
	return ""
}

// ExtractLinkedWorkitemIDFromURL extracts a Yunxiao Projex workitem ID from a URL embedded in MR description.
func ExtractLinkedWorkitemIDFromURL(desc string) string {
	if m := workitemURLIDRe.FindStringSubmatch(desc); len(m) >= 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// ParseManualMRInput parses either a Codeup MR URL or shorthand like `bffoona #245`.
func ParseManualMRInput(raw string) (orgHint, repoHint, localID string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", "", false
	}
	if m := codeupMRURLRe.FindStringSubmatch(s); len(m) >= 4 {
		return strings.TrimSpace(m[1]), strings.TrimSpace(m[2]), strings.TrimSpace(m[3]), true
	}
	if m := shortMRRefRe.FindStringSubmatch(s); len(m) >= 3 {
		return "", strings.TrimSpace(m[1]), strings.TrimSpace(m[2]), true
	}
	return "", "", "", false
}

// FormatReviewDisplayTitle produces a crisp human-friendly title like `评审 bffoona #245 的 title 字段改动`.
func FormatReviewDisplayTitle(repoName, localID, mrTitle string) string {
	repo := strings.TrimSpace(repoName)
	lid := strings.TrimSpace(localID)
	t := strings.TrimSpace(mrTitle)
	prefix := "评审"
	if repo != "" && lid != "" {
		prefix = fmt.Sprintf("评审 %s #%s", repo, lid)
	} else if lid != "" {
		prefix = fmt.Sprintf("评审 #%s", lid)
	}
	if t == "" {
		return prefix
	}
	return prefix + "：" + t
}

// MatchLocalRepoPath finds a configured local Git repository matching a Codeup MR repo name/path.
func MatchLocalRepoPath(repos []domain.RepoEntry, repoName, repoPath string) (string, string) {
	wantName := strings.ToLower(strings.TrimSpace(repoName))
	wantTail := ""
	if p := strings.Trim(strings.TrimSpace(repoPath), "/"); p != "" {
		parts := strings.Split(p, "/")
		wantTail = strings.ToLower(strings.TrimSpace(parts[len(parts)-1]))
	}
	for _, r := range repos {
		rp := strings.TrimSpace(r.Path)
		if rp == "" {
			continue
		}
		if fi, err := os.Stat(rp); err != nil || !fi.IsDir() {
			continue
		}
		rn := strings.ToLower(strings.TrimSpace(r.Name))
		base := strings.ToLower(filepath.Base(rp))
		if (wantName != "" && (rn == wantName || base == wantName)) ||
			(wantTail != "" && (rn == wantTail || base == wantTail)) {
			name := strings.TrimSpace(r.Name)
			if name == "" {
				name = filepath.Base(rp)
			}
			return rp, name
		}
	}
	return "", ""
}

// ReadLocalGitDiffFallback tries a strictly read-only `git diff` on an existing local repo if commits exist locally.
// It NEVER checks out branches, mutates the index, or modifies the user's working tree.
func ReadLocalGitDiffFallback(ctx context.Context, localRepoPath, baseRef, headRef string) ([]CodeupDiffFile, error) {
	if strings.TrimSpace(localRepoPath) == "" || strings.TrimSpace(baseRef) == "" || strings.TrimSpace(headRef) == "" {
		return nil, fmt.Errorf("missing git diff parameters")
	}
	gCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	gitEnv := append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=Never", "SSH_ASKPASS_REQUIRE=never")

	resolveRef := func(ref string) string {
		for _, cand := range []string{ref, "origin/" + ref} {
			if out, _, err := sysutil.RunHiddenProcess(gCtx, "git", []string{"-C", localRepoPath, "rev-parse", "--verify", "--quiet", cand}, "", gitEnv, ""); err == nil && strings.TrimSpace(string(out)) != "" {
				return strings.TrimSpace(string(out))
			}
		}
		return ""
	}
	fromSHA := resolveRef(baseRef)
	toSHA := resolveRef(headRef)
	if fromSHA == "" || toSHA == "" {
		// Only fetch remote refs when at least one commit/branch is missing locally.
		_, _, _ = sysutil.RunHiddenProcess(gCtx, "git", []string{"-C", localRepoPath, "fetch", "--no-tags", "--quiet", "origin"}, "", gitEnv, "")
		if fromSHA == "" {
			fromSHA = resolveRef(baseRef)
		}
		if toSHA == "" {
			toSHA = resolveRef(headRef)
		}
	}
	if fromSHA == "" || toSHA == "" {
		return nil, fmt.Errorf("refs not found locally")
	}
	out, _, err := sysutil.RunHiddenProcess(gCtx, "git", []string{"-C", localRepoPath, "diff", "--no-color", "--unified=3", fromSHA + "..." + toSHA}, "", gitEnv, "")
	if err != nil {
		return nil, err
	}
	return SplitRawGitUnifiedDiff(string(out)), nil
}

// SplitRawGitUnifiedDiff splits a combined `git diff` output into per-file CodeupDiffFile slices.
func SplitRawGitUnifiedDiff(raw string) []CodeupDiffFile {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	lines := strings.Split(raw, "\n")
	var files []CodeupDiffFile
	var cur *CodeupDiffFile
	var curBuf bytes.Buffer
	flush := func() {
		if cur == nil {
			return
		}
		cur.Diff = strings.TrimSpace(curBuf.String())
		cur.AddedLines, cur.DeletedLines = CountUnifiedDiffStats(cur.Diff)
		if cur.NewPath == "" {
			cur.NewPath = cur.OldPath
		}
		if cur.NewPath != "" {
			files = append(files, *cur)
		}
		cur = nil
		curBuf.Reset()
	}
	for _, ln := range lines {
		if strings.HasPrefix(ln, "diff --git ") {
			flush()
			cur = &CodeupDiffFile{}
			rest := strings.TrimSpace(strings.TrimPrefix(ln, "diff --git "))
			if idx := strings.Index(rest, " b/"); idx > 0 {
				cur.OldPath = strings.TrimPrefix(strings.Trim(rest[:idx], `"`), "a/")
				cur.NewPath = strings.TrimPrefix(strings.Trim(rest[idx+1:], `"`), "b/")
			} else {
				parts := strings.Fields(ln)
				if len(parts) >= 4 {
					cur.OldPath = strings.TrimPrefix(strings.Trim(parts[2], `"`), "a/")
					cur.NewPath = strings.TrimPrefix(strings.Trim(parts[3], `"`), "b/")
				}
			}
			curBuf.WriteString(ln + "\n")
			continue
		}
		if cur == nil {
			continue
		}
		if strings.HasPrefix(ln, "new file mode") {
			cur.NewFile = true
		} else if strings.HasPrefix(ln, "deleted file mode") {
			cur.DeletedFile = true
		} else if strings.HasPrefix(ln, "rename from ") {
			cur.RenamedFile = true
			cur.OldPath = strings.TrimSpace(strings.TrimPrefix(ln, "rename from "))
		} else if strings.HasPrefix(ln, "rename to ") {
			cur.RenamedFile = true
			cur.NewPath = strings.TrimSpace(strings.TrimPrefix(ln, "rename to "))
		}
		curBuf.WriteString(ln + "\n")
	}
	flush()
	return files
}
