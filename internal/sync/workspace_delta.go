package sync

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"starhelm/internal/domain"
	"starhelm/internal/sysutil"
)

const (
	// MaxUntrackedDeltaFileBytes caps each untracked file included in a Workspace Delta Bundle (5MB).
	MaxUntrackedDeltaFileBytes = 5 * 1024 * 1024
	// MaxTotalUntrackedDeltaBytes caps total untracked file content in one delta bundle (12MB before gzip).
	MaxTotalUntrackedDeltaBytes = 12 * 1024 * 1024
)

var sensitiveFileExts = map[string]bool{
	".pem": true, ".key": true, ".p12": true, ".pfx": true, ".jks": true,
	".keystore": true, ".crt": true, ".der": true, ".kdbx": true,
	".exe": true, ".dll": true, ".so": true, ".dylib": true, ".zip": true,
	".tar": true, ".gz": true, ".7z": true, ".rar": true, ".sqlite": true, ".db": true,
}

var ignoredPathSegments = map[string]bool{
	"node_modules": true, ".git": true, "target": true, "dist": true,
	"build": true, ".venv": true, "venv": true, "__pycache__": true,
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never")
	stdout, stderr, err := sysutil.RunHiddenProcess(ctx, "git", args, dir, env, "")
	if err != nil {
		msg := strings.TrimSpace(string(stderr))
		if msg == "" {
			msg = err.Error()
		}
		return string(stdout), fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return string(stdout), nil
}

// DetectGitRepoIdentity returns (repoCanonicalID, repoName, branchName, error) for a local git directory.
func DetectGitRepoIdentity(ctx context.Context, repoDir string) (canonicalID, repoName, branch string, err error) {
	remoteOut, rErr := runGit(ctx, repoDir, "remote", "get-url", "origin")
	if rErr == nil && strings.TrimSpace(remoteOut) != "" {
		canonicalID = CanonicalRepoID(remoteOut)
	}
	topOut, tErr := runGit(ctx, repoDir, "rev-parse", "--show-toplevel")
	if tErr != nil {
		return "", "", "", tErr
	}
	repoName = filepath.Base(strings.TrimSpace(topOut))
	if canonicalID == "" {
		canonicalID = CanonicalRepoID("local-repo/" + repoName)
	}
	if bOut, bErr := runGit(ctx, repoDir, "rev-parse", "--abbrev-ref", "HEAD"); bErr == nil {
		branch = strings.TrimSpace(bOut)
	}
	return canonicalID, repoName, branch, nil
}

// ResolveBaseCommitSHA resolves the remote common ancestor via `git merge-base HEAD <ref>`,
// checking `@{upstream}`, `origin/HEAD`, `origin/main`, and `origin/master` before falling back
// to `HEAD` so unpushed local commits on branches without an upstream (e.g. starhelm/<id>) are
// captured in TrackedDiff against a commit peer hosts can fetch (§5.4).
func ResolveBaseCommitSHA(ctx context.Context, repoDir string) (string, error) {
	for _, ref := range []string{"@{upstream}", "origin/HEAD", "origin/main", "origin/master"} {
		if out, err := runGit(ctx, repoDir, "merge-base", "HEAD", ref); err == nil {
			if sha := strings.TrimSpace(out); sha != "" {
				return sha, nil
			}
		}
	}
	out, err := runGit(ctx, repoDir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func isSensitiveOrIgnoredUntracked(relPosix string) bool {
	low := strings.ToLower(relPosix)
	base := filepath.Base(low)
	if base == ".env" || strings.HasPrefix(base, ".env.") || strings.HasSuffix(base, ".env") {
		return true
	}
	if base == "id_rsa" || base == "id_ed25519" || base == "id_ecdsa" || strings.Contains(base, "credentials") && strings.HasSuffix(base, ".json") {
		return true
	}
	if ext := filepath.Ext(base); sensitiveFileExts[ext] {
		return true
	}
	for _, seg := range strings.Split(low, "/") {
		if ignoredPathSegments[seg] {
			return true
		}
	}
	return false
}

func looksLikeText(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	sample := data
	if len(sample) > 8192 {
		sample = sample[:8192]
		// Trim up to 3 trailing bytes of a multi-byte UTF-8 rune split across the 8192-byte boundary.
		for trim := 0; trim < 3 && len(sample) > 0 && !utf8.Valid(sample); trim++ {
			sample = sample[:len(sample)-1]
		}
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return false
	}
	return utf8.Valid(sample)
}

func isValidCommitSHA(sha string) bool {
	s := strings.TrimSpace(sha)
	if len(s) < 7 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// BuildWorkspaceDelta captures tracked git diff relative to remote merge-base plus .gitignore-filtered
// untracked new text files (<=5MB, excluding .env/secrets/binaries), with all paths normalized to POSIX '/'.
func BuildWorkspaceDelta(ctx context.Context, repoDir string) (*domain.WorkspaceDeltaBundle, error) {
	canonicalID, _, branch, err := DetectGitRepoIdentity(ctx, repoDir)
	if err != nil {
		return nil, fmt.Errorf("sync: detect repo identity: %w", err)
	}
	baseSHA, err := ResolveBaseCommitSHA(ctx, repoDir)
	if err != nil {
		return nil, fmt.Errorf("sync: resolve base commit: %w", err)
	}

	// Capture all tracked changes since baseCommitSha (covers both unpushed local commits AND unstaged/staged edits, including binary files).
	diffOut, err := runGit(ctx, repoDir, "diff", "--binary", "--no-color", baseSHA)
	if err != nil {
		return nil, fmt.Errorf("sync: git diff %s: %w", baseSHA, err)
	}

	// Enumerate untracked files honoring .gitignore.
	untrackedOut, err := runGit(ctx, repoDir, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, fmt.Errorf("sync: git ls-files untracked: %w", err)
	}

	var untracked []domain.WorkspaceDeltaFile
	var skipped []string
	var totalBytes int64

	for _, rawRel := range strings.Split(untrackedOut, "\x00") {
		rawRel = strings.TrimSpace(rawRel)
		if rawRel == "" {
			continue
		}
		posixRel := filepath.ToSlash(filepath.Clean(rawRel))
		if strings.HasPrefix(posixRel, "../") || strings.HasPrefix(posixRel, "/") || posixRel == ".." {
			continue
		}
		if isSensitiveOrIgnoredUntracked(posixRel) {
			skipped = append(skipped, posixRel)
			continue
		}
		absPath := filepath.Join(repoDir, filepath.FromSlash(posixRel))
		fi, sErr := os.Lstat(absPath)
		if sErr != nil || fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			skipped = append(skipped, posixRel)
			continue
		}
		if fi.Size() > MaxUntrackedDeltaFileBytes || totalBytes+fi.Size() > MaxTotalUntrackedDeltaBytes {
			skipped = append(skipped, posixRel)
			continue
		}
		content, rErr := os.ReadFile(absPath)
		if rErr != nil {
			continue
		}
		if !looksLikeText(content) {
			skipped = append(skipped, posixRel)
			continue
		}
		totalBytes += int64(len(content))
		untracked = append(untracked, domain.WorkspaceDeltaFile{
			RelPath: posixRel,
			Mode:    uint32(fi.Mode().Perm()),
			Content: content,
		})
	}

	return &domain.WorkspaceDeltaBundle{
		Version:         1,
		RepoCanonicalID: canonicalID,
		BranchName:      branch,
		BaseCommitSHA:   baseSHA,
		TrackedDiff:     diffOut,
		UntrackedFiles:  untracked,
		SkippedFiles:    skipped,
		CreatedAt:       time.Now().UTC(),
	}, nil
}

// EncodeWorkspaceDelta serializes and gzips a WorkspaceDeltaBundle.
func EncodeWorkspaceDelta(b *domain.WorkspaceDeltaBundle) ([]byte, error) {
	if b == nil {
		return nil, errors.New("sync: nil workspace delta bundle")
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(raw); err != nil {
		_ = gz.Close()
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// DecodeWorkspaceDelta gunzips and unmarshals a WorkspaceDeltaBundle.
func DecodeWorkspaceDelta(compressed []byte) (*domain.WorkspaceDeltaBundle, error) {
	gr, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer gr.Close()
	const maxDecompressedDeltaBytes = 32 * 1024 * 1024
	raw, err := io.ReadAll(io.LimitReader(gr, maxDecompressedDeltaBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxDecompressedDeltaBytes {
		return nil, fmt.Errorf("sync: workspace delta exceeds maximum decompressed size (%d bytes)", maxDecompressedDeltaBytes)
	}
	var out domain.WorkspaceDeltaBundle
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ApplyWorkspaceDeltaInWorktree creates an isolated git worktree at worktreeDir anchored on bundle.BaseCommitSHA
// (after best-effort `git fetch origin`), applies TrackedDiff with CRLF/LF compatibility, and restores UntrackedFiles.
// Never touches or dirties repoDir's primary working tree (§5.4).
func ApplyWorkspaceDeltaInWorktree(ctx context.Context, repoDir, worktreeDir string, bundle *domain.WorkspaceDeltaBundle) (retErr error) {
	if bundle == nil {
		return errors.New("sync: nil bundle")
	}
	if !isValidCommitSHA(bundle.BaseCommitSHA) {
		return fmt.Errorf("sync: invalid baseCommitSha %q", bundle.BaseCommitSHA)
	}
	baseSHA := strings.TrimSpace(bundle.BaseCommitSHA)
	// Check locally first so offline handoffs succeed immediately; only fetch all remotes when commit is missing.
	if _, catErr := runGit(ctx, repoDir, "cat-file", "-e", baseSHA+"^{commit}"); catErr != nil {
		_, _ = runGit(ctx, repoDir, "fetch", "--all", "--prune", "--quiet")
		if _, catErr2 := runGit(ctx, repoDir, "cat-file", "-e", baseSHA+"^{commit}"); catErr2 != nil {
			shortSHA := baseSHA
			if len(shortSHA) > 10 {
				shortSHA = shortSHA[:10]
			}
			return fmt.Errorf("本地仓库尚未包含基线提交 %s，请先在原电脑推送分支或开启该仓库的 WIP 分支后再接管", shortSHA)
		}
	}

	if err := os.MkdirAll(filepath.Dir(worktreeDir), 0o755); err != nil {
		return err
	}
	// Remove stale or empty worktree directory and prune git worktree metadata before recreating.
	if _, statErr := os.Stat(worktreeDir); statErr == nil {
		_, _ = runGit(ctx, repoDir, "worktree", "remove", "--force", worktreeDir)
		_ = os.RemoveAll(worktreeDir)
	}
	_, _ = runGit(ctx, repoDir, "worktree", "prune")
	if _, err := runGit(ctx, repoDir, "worktree", "add", "--detach", "--", worktreeDir, baseSHA); err != nil {
		return fmt.Errorf("sync: create isolated handoff worktree: %w", err)
	}
	defer func() {
		if retErr != nil {
			cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cleanCancel()
			_, _ = runGit(cleanCtx, repoDir, "worktree", "remove", "--force", worktreeDir)
			_ = os.RemoveAll(worktreeDir)
			_, _ = runGit(cleanCtx, repoDir, "worktree", "prune")
		}
	}()

	if strings.TrimSpace(bundle.TrackedDiff) != "" {
		// Apply tracked diff tolerating Windows/macOS CRLF/LF differences.
		if err := applyGitDiffBytes(ctx, worktreeDir, []byte(bundle.TrackedDiff)); err != nil {
			return fmt.Errorf("sync: apply tracked diff: %w", err)
		}
	}

	cleanWT := filepath.Clean(worktreeDir)
	for _, f := range bundle.UntrackedFiles {
		rel := filepath.ToSlash(filepath.Clean(f.RelPath))
		lowRel := strings.ToLower(rel)
		if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || strings.HasPrefix(rel, "/") ||
			lowRel == ".git" || strings.HasPrefix(lowRel, ".git/") || strings.Contains(lowRel, "/.git/") || strings.HasSuffix(lowRel, "/.git") ||
			filepath.VolumeName(filepath.FromSlash(rel)) != "" {
			return fmt.Errorf("sync: unsafe untracked file path %q", f.RelPath)
		}
		dst := filepath.Join(cleanWT, filepath.FromSlash(rel))
		if !strings.HasPrefix(filepath.Clean(dst), cleanWT+string(filepath.Separator)) {
			return fmt.Errorf("sync: untracked path escapes worktree %q", f.RelPath)
		}
		// Reject writing through any symlink created by TrackedDiff inside worktree.
		if err := ensureNoSymlinkInRelativePath(cleanWT, rel); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		perm := os.FileMode(f.Mode & 0o777)
		if perm == 0 {
			perm = 0o644
		}
		if err := os.WriteFile(dst, f.Content, perm); err != nil {
			return err
		}
	}
	return nil
}

func ensureNoSymlinkInRelativePath(rootDir, posixRel string) error {
	cur := rootDir
	for _, seg := range strings.Split(posixRel, "/") {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		fi, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("sync: refusing to write through symlink %q", posixRel)
		}
	}
	return nil
}

func applyGitDiffBytes(ctx context.Context, worktreeDir string, diff []byte) error {
	// First try clean apply; if line-ending mismatch occurs across OSes, retry with --ignore-space-change.
	diffStr := string(diff)
	for _, args := range [][]string{
		{"apply", "--whitespace=nowarn"},
		{"apply", "--whitespace=nowarn", "--ignore-space-change"},
	} {
		if _, _, err := sysutil.RunHiddenProcess(ctx, "git", args, worktreeDir, nil, diffStr); err == nil {
			return nil
		}
	}
	_, stderr, err := sysutil.RunHiddenProcess(ctx, "git", []string{"apply", "--3way", "--whitespace=nowarn"}, worktreeDir, nil, diffStr)
	if err != nil {
		msg := strings.TrimSpace(string(stderr))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s", msg)
	}
	return nil
}

// WIPBranchName formats the optional per-repo hidden WIP branch name.
func WIPBranchName(syncKey, hostID string) string {
	safeKey := strings.NewReplacer(":", "-", "/", "-", " ", "-").Replace(strings.TrimSpace(syncKey))
	if len(safeKey) > 24 {
		safeKey = safeKey[len(safeKey)-24:]
	}
	return fmt.Sprintf("starhelm-wip/%s/%s", safeKey, strings.TrimSpace(hostID))
}

// PushWIPBranch pushes the current HEAD of repoDir to an optional remote WIP branch (only when repo wip_branch_mode != off).
func PushWIPBranch(ctx context.Context, repoDir, syncKey, hostID string) (string, error) {
	branch := WIPBranchName(syncKey, hostID)
	if _, err := runGit(ctx, repoDir, "push", "--force", "origin", "HEAD:refs/heads/"+branch); err != nil {
		return "", err
	}
	return branch, nil
}

// DeleteWIPBranch cleans up a remote WIP branch once the task is completed or archived.
func DeleteWIPBranch(ctx context.Context, repoDir, wipBranch string) error {
	wipBranch = strings.TrimSpace(wipBranch)
	if wipBranch == "" || !strings.HasPrefix(wipBranch, "starhelm-wip/") {
		return nil
	}
	_, err := runGit(ctx, repoDir, "push", "origin", "--delete", wipBranch)
	return err
}
