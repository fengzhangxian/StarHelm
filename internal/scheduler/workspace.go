package scheduler

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"starhelm/internal/domain"
	"starhelm/internal/store"
	synclib "starhelm/internal/sync"
	"starhelm/internal/sysutil"
)

const (
	MaxAttachmentBytes     int64 = 50 * 1024 * 1024 // 50MB single-file limit (§4.6)
	previewCacheMaxBytes         = 32 * 1024 * 1024 // 32MB bounded LRU for image preview data URLs
	previewCacheMaxItemCap       = 16 * 1024 * 1024 // never cache a single entry > 16MB
)

type previewLRUEntry struct {
	key     string
	dataURL string
	bytes   int
}

// WorkspaceManager handles isolated git worktrees, non-code task directories, attachments, and 30-day retention (§4.3/§4.6/§4.8).
type WorkspaceManager struct {
	dataRoot           string
	store              *store.Store
	thumbLocks         [64]sync.Mutex // fixed FNV-32a striped locks (zero leak, zero alloc)
	previewMu          sync.Mutex
	previewMap         map[string]*list.Element
	previewList        *list.List
	previewBytes       int
	blobMu             sync.RWMutex
	attachmentHydrator func(ctx context.Context, att domain.Attachment, destPath string) (string, error)
	blobUploadFn       func(ctx context.Context, sha256Hex string, plain []byte) error
	blobDownloadFn     func(ctx context.Context, sha256Hex string) ([]byte, error)
}

func NewWorkspaceManager(dataRoot string, st *store.Store) *WorkspaceManager {
	return &WorkspaceManager{dataRoot: dataRoot, store: st}
}

func fnv32aStripe(s string) uint32 {
	const (
		offset32 uint32 = 2166136261
		prime32  uint32 = 16777619
	)
	h := offset32
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= prime32
	}
	return h & 63
}

func (w *WorkspaceManager) thumbLockFor(key string) *sync.Mutex {
	return &w.thumbLocks[fnv32aStripe(key)]
}

func (w *WorkspaceManager) getCachedPreview(key string) (string, bool) {
	w.previewMu.Lock()
	defer w.previewMu.Unlock()
	if w.previewMap == nil {
		return "", false
	}
	if el, ok := w.previewMap[key]; ok {
		w.previewList.MoveToFront(el)
		return el.Value.(*previewLRUEntry).dataURL, true
	}
	return "", false
}

func (w *WorkspaceManager) putCachedPreview(key, dataURL string) {
	sz := len(dataURL)
	if sz == 0 || sz > previewCacheMaxItemCap {
		return
	}
	w.previewMu.Lock()
	defer w.previewMu.Unlock()
	if w.previewMap == nil {
		w.previewMap = make(map[string]*list.Element)
		w.previewList = list.New()
	}
	if el, ok := w.previewMap[key]; ok {
		ent := el.Value.(*previewLRUEntry)
		w.previewBytes -= ent.bytes
		ent.dataURL = dataURL
		ent.bytes = sz
		w.previewBytes += sz
		w.previewList.MoveToFront(el)
	} else {
		ent := &previewLRUEntry{key: key, dataURL: dataURL, bytes: sz}
		el := w.previewList.PushFront(ent)
		w.previewMap[key] = el
		w.previewBytes += sz
	}
	for w.previewBytes > previewCacheMaxBytes {
		back := w.previewList.Back()
		if back == nil {
			break
		}
		w.previewList.Remove(back)
		old := back.Value.(*previewLRUEntry)
		delete(w.previewMap, old.key)
		w.previewBytes -= old.bytes
	}
}

// SetAttachmentHydrator registers the on-demand attachment download/decrypt callback (wired by sync engine).
func (s *Scheduler) SetAttachmentHydrator(fn func(ctx context.Context, att domain.Attachment, destPath string) (string, error)) {
	if s == nil || s.workspace == nil {
		return
	}
	s.workspace.blobMu.Lock()
	s.workspace.attachmentHydrator = fn
	s.workspace.blobMu.Unlock()
}

// SetBlobTransfer registers encrypted blob upload/download callbacks for chat attachments and on-demand hydration.
func (s *Scheduler) SetBlobTransfer(uploadFn func(ctx context.Context, sha256Hex string, plain []byte) error, downloadFn func(ctx context.Context, sha256Hex string) ([]byte, error)) {
	if s == nil || s.workspace == nil {
		return
	}
	s.workspace.blobMu.Lock()
	s.workspace.blobUploadFn = uploadFn
	s.workspace.blobDownloadFn = downloadFn
	s.workspace.blobMu.Unlock()
}

func (s *Scheduler) getBlobUploadFn() func(ctx context.Context, sha256Hex string, plain []byte) error {
	if s == nil || s.workspace == nil {
		return nil
	}
	s.workspace.blobMu.RLock()
	fn := s.workspace.blobUploadFn
	s.workspace.blobMu.RUnlock()
	return fn
}

func (s *Scheduler) getBlobDownloadFn() func(ctx context.Context, sha256Hex string) ([]byte, error) {
	if s == nil || s.workspace == nil {
		return nil
	}
	s.workspace.blobMu.RLock()
	fn := s.workspace.blobDownloadFn
	s.workspace.blobMu.RUnlock()
	return fn
}

// EnsureAttachmentAvailable ensures a task attachment exists on local disk, hydrating it via the
// configured attachment hydrator (or blob download fallback) when synced from another host.
func (s *Scheduler) EnsureAttachmentAvailable(ctx context.Context, att domain.Attachment) (string, error) {
	if s == nil || s.workspace == nil {
		return "", errors.New("workspace manager unavailable")
	}
	return s.workspace.EnsureAttachmentAvailable(ctx, att)
}

// EnsureAttachmentAvailable verifies that att exists locally or fetches & decrypts it into AttachDir(att.TaskID).
func (w *WorkspaceManager) EnsureAttachmentAvailable(ctx context.Context, att domain.Attachment) (string, error) {
	if p := strings.TrimSpace(att.StoredPath); p != "" {
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
			return p, nil
		}
	}
	blobSHA := strings.ToLower(strings.TrimSpace(att.BlobSHA256))
	if blobSHA == "" {
		return "", fmt.Errorf("附件本地文件不存在且缺少同步摘要：%s", firstNonEmpty(att.Name, att.ID))
	}
	if ctx == nil {
		ctx = context.Background()
	}

	safeFileName := sanitizeFilename(strings.TrimSpace(att.Name))
	if safeFileName == "" {
		safeFileName = "attachment.bin"
	}
	prefix := sanitizeName(strings.TrimSpace(att.ID))
	if prefix == "" || prefix == "task" {
		if len(blobSHA) >= 8 {
			prefix = "att_" + blobSHA[:8]
		} else {
			prefix = "att"
		}
	}
	if !strings.HasPrefix(strings.ToLower(safeFileName), strings.ToLower(prefix)+"_") {
		safeFileName = prefix + "_" + safeFileName
	}

	destDir := w.AttachDir(att.TaskID)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", fmt.Errorf("create attachment dir: %w", err)
	}
	destPath := filepath.Join(destDir, safeFileName)

	// Fast path: already hydrated into destPath with matching SHA-256.
	if info, err := os.Stat(destPath); err == nil && info.Mode().IsRegular() {
		if b, rErr := os.ReadFile(destPath); rErr == nil {
			sum := sha256.Sum256(b)
			if hex.EncodeToString(sum[:]) == blobSHA {
				if w.store != nil && strings.TrimSpace(att.ID) != "" {
					_ = w.store.UpdateAttachmentStoredPath(ctx, att.ID, destPath)
				}
				return destPath, nil
			}
		}
	}

	w.blobMu.RLock()
	hydrator := w.attachmentHydrator
	downloadFn := w.blobDownloadFn
	w.blobMu.RUnlock()

	if hydrator != nil {
		localPath, err := hydrator(ctx, att, destPath)
		if err != nil {
			return "", err
		}
		localPath = strings.TrimSpace(localPath)
		if localPath == "" {
			localPath = destPath
		}
		if w.store != nil && strings.TrimSpace(att.ID) != "" {
			_ = w.store.UpdateAttachmentStoredPath(ctx, att.ID, localPath)
		}
		return localPath, nil
	}

	if downloadFn != nil {
		plain, err := downloadFn(ctx, blobSHA)
		if err != nil {
			return "", err
		}
		sum := sha256.Sum256(plain)
		if got := hex.EncodeToString(sum[:]); got != blobSHA {
			return "", fmt.Errorf("附件摘要校验失败：期望 %s 实际 %s", blobSHA, got)
		}
		_ = os.Chmod(destPath, 0o644)
		tmpFile, err := os.CreateTemp(destDir, ".hydrate-*.tmp")
		if err != nil {
			return "", err
		}
		tmpPath := tmpFile.Name()
		_, wErr := tmpFile.Write(plain)
		cErr := tmpFile.Close()
		if wErr != nil || cErr != nil {
			_ = os.Remove(tmpPath)
			if wErr != nil {
				return "", wErr
			}
			return "", cErr
		}
		_ = os.Chmod(tmpPath, 0o444)
		if rErr := os.Rename(tmpPath, destPath); rErr != nil {
			_ = os.Chmod(destPath, 0o644)
			_ = os.Remove(destPath)
			if rErr2 := os.Rename(tmpPath, destPath); rErr2 != nil {
				_ = os.Chmod(tmpPath, 0o644)
				_ = os.Remove(tmpPath)
				return "", rErr2
			}
		}
		if w.store != nil && strings.TrimSpace(att.ID) != "" {
			_ = w.store.UpdateAttachmentStoredPath(ctx, att.ID, destPath)
		}
		return destPath, nil
	}

	return "", errors.New("附件同步拉取器未就绪，无法按需下载远端附件")
}

// loadCanonicalRepoMap returns lower(repoCanonicalID) -> existing local directory path from local_repo_mappings.
func (s *Scheduler) loadCanonicalRepoMap(ctx context.Context) map[string]string {
	if s == nil || s.store == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	mappings, err := s.store.ListLocalRepoMappings(ctx)
	if err != nil || len(mappings) == 0 {
		return nil
	}
	out := make(map[string]string, len(mappings))
	for _, m := range mappings {
		cid := strings.ToLower(strings.TrimSpace(m.RepoCanonicalID))
		lp := strings.TrimSpace(m.LocalPath)
		if cid == "" || lp == "" {
			continue
		}
		out[cid] = filepath.Clean(lp)
	}
	return out
}

// detectRepoCanonicalID resolves the stable canonical ID for a local repo directory using local_repo_mappings first,
// then falling back to git remote / repo-name identity detection.
func (s *Scheduler) detectRepoCanonicalID(ctx context.Context, repoPath string) string {
	rp := strings.TrimSpace(repoPath)
	if rp == "" {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	clean := filepath.Clean(rp)
	if s != nil && s.store != nil {
		if mappings, err := s.store.ListLocalRepoMappings(ctx); err == nil {
			for _, m := range mappings {
				lp := strings.TrimSpace(m.LocalPath)
				cid := strings.TrimSpace(m.RepoCanonicalID)
				if lp != "" && cid != "" && strings.EqualFold(filepath.Clean(lp), clean) {
					return cid
				}
			}
		}
	}
	if info, err := os.Stat(clean); err == nil && info.IsDir() {
		gCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if cid, _, _, err := synclib.DetectGitRepoIdentity(gCtx, clean); err == nil && strings.TrimSpace(cid) != "" {
			return strings.TrimSpace(cid)
		}
	}
	return ""
}

// resolveLocalRepoByCanonicalID looks up a canonical repository ID in local_repo_mappings first,
// then falls back to configured AppSettings.Repos whose detected git canonical ID matches,
// returning the local directory if it exists on this machine.
func (s *Scheduler) resolveLocalRepoByCanonicalID(ctx context.Context, canonicalID string) string {
	return s.resolveLocalRepoByCanonicalIDWithSettings(ctx, canonicalID, nil)
}

func (s *Scheduler) resolveLocalRepoByCanonicalIDWithSettings(ctx context.Context, canonicalID string, cfg *domain.AppSettings) string {
	cid := strings.ToLower(strings.TrimSpace(canonicalID))
	if cid == "" || s == nil || s.store == nil {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if mappings, err := s.store.ListLocalRepoMappings(ctx); err == nil {
		for _, m := range mappings {
			if strings.EqualFold(strings.TrimSpace(m.RepoCanonicalID), cid) {
				lp := strings.TrimSpace(m.LocalPath)
				if lp != "" {
					if info, stErr := os.Stat(lp); stErr == nil && info.IsDir() {
						return filepath.Clean(lp)
					}
				}
			}
		}
	}
	var repos []domain.RepoEntry
	if cfg != nil {
		repos = cfg.Repos
	} else if loaded, err := s.store.LoadSettings(ctx); err == nil {
		repos = loaded.Repos
	}
	for _, r := range repos {
		lp := strings.TrimSpace(r.Path)
		if lp == "" {
			continue
		}
		clean := filepath.Clean(lp)
		info, stErr := os.Stat(clean)
		if stErr != nil || !info.IsDir() {
			continue
		}
		gCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		detected, _, _, dErr := synclib.DetectGitRepoIdentity(gCtx, clean)
		cancel()
		if dErr == nil && strings.EqualFold(strings.TrimSpace(detected), cid) {
			return clean
		}
	}
	return ""
}

// resolveLocalRepoPath resolves canonicalID via local_repo_mappings first when provided;
// otherwise returns repoPath if it exists locally as a directory.
func (s *Scheduler) resolveLocalRepoPath(ctx context.Context, repoPath, canonicalID string) string {
	if strings.TrimSpace(canonicalID) != "" {
		if mapped := s.resolveLocalRepoByCanonicalID(ctx, canonicalID); mapped != "" {
			return mapped
		}
	}
	rp := strings.TrimSpace(repoPath)
	if rp != "" {
		if info, err := os.Stat(rp); err == nil && info.IsDir() {
			return rp
		}
	}
	return rp
}

func (w *WorkspaceManager) TaskRoot(taskID string) string {
	return filepath.Join(w.dataRoot, "tasks", sanitizeName(taskID))
}

func (w *WorkspaceManager) AttachDir(taskID string) string {
	return filepath.Join(w.TaskRoot(taskID), "attachments")
}

func (w *WorkspaceManager) SourceMediaDir(taskID string) string {
	return filepath.Join(w.TaskRoot(taskID), "source_media")
}

// ReadImagePreviewFromPath encodes a local image file (<= 8MB) as a data URL for UI thumbnail and lightbox display.
func (w *WorkspaceManager) ReadImagePreviewFromPath(filePath, mimeHint string) (string, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		return "", err
	}
	if info.Size() > 8*1024*1024 {
		return "", errors.New("图片超过 8MB，请点击「本地工具打开」查看")
	}
	mt := strings.ToLower(strings.TrimSpace(mimeHint))
	if mt == "" || !strings.HasPrefix(mt, "image/") {
		mt = strings.ToLower(mime.TypeByExtension(strings.ToLower(filepath.Ext(filePath))))
	}
	if !strings.HasPrefix(mt, "image/") {
		mt = "image/png"
	}
	cacheKey := fmt.Sprintf("%s|%d|%d|false|0|%s", filepath.Clean(filePath), info.Size(), info.ModTime().UnixNano(), mt)
	if cached, ok := w.getCachedPreview(cacheKey); ok {
		return cached, nil
	}
	b, err := os.ReadFile(filePath)
	if err != nil {
		return "", err
	}
	dataURL := "data:" + mt + ";base64," + base64.StdEncoding.EncodeToString(b)
	w.putCachedPreview(cacheKey, dataURL)
	return dataURL, nil
}

// ReadImageThumbnailFromPath returns a cached 360px JPEG thumbnail data URL (~15KB) for fast WebView2 gallery display.
func (w *WorkspaceManager) ReadImageThumbnailFromPath(filePath, mimeHint string, maxWidth int) (string, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		return "", err
	}
	// Small files (<= 36KB) need no resizing
	if info.Size() <= 36*1024 {
		return w.ReadImagePreviewFromPath(filePath, mimeHint)
	}
	if maxWidth <= 0 {
		maxWidth = 960
	}
	cleanPath := filepath.Clean(filePath)
	cacheKey := fmt.Sprintf("%s|%d|%d|true|%d", cleanPath, info.Size(), info.ModTime().UnixNano(), maxWidth)
	if cached, ok := w.getCachedPreview(cacheKey); ok {
		return cached, nil
	}
	sum := sha1.Sum([]byte(fmt.Sprintf("%s:%d:%d:%d:v2", cleanPath, info.Size(), info.ModTime().UnixNano(), maxWidth)))
	// Always store thumbnails under StarHelm's own data directory so previewing repo images never pollutes user Git worktrees!
	thumbDir := filepath.Join(w.dataRoot, "thumb-cache")
	thumbPath := filepath.Join(thumbDir, hex.EncodeToString(sum[:8])+".jpg")
	if tb, rErr := os.ReadFile(thumbPath); rErr == nil && len(tb) > 0 {
		dataURL := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(tb)
		w.putCachedPreview(cacheKey, dataURL)
		return dataURL, nil
	}

	// Striped FNV-32a lock per thumbPath so concurrent UI requests never decode the same 15MB PNG in parallel (zero leak).
	tMu := w.thumbLockFor(thumbPath)
	tMu.Lock()
	defer tMu.Unlock()
	if tb, rErr := os.ReadFile(thumbPath); rErr == nil && len(tb) > 0 {
		dataURL := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(tb)
		w.putCachedPreview(cacheKey, dataURL)
		return dataURL, nil
	}

	// Guard against giant image files causing memory spikes during full decode
	if info.Size() > 16*1024*1024 {
		return "", errors.New("图片超过 16MB，请使用本地应用打开")
	}

	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	img, _, decErr := image.Decode(f)
	_ = f.Close()
	if decErr != nil {
		// Non-stdlib format (e.g. webp/svg): fall back to raw preview
		return w.ReadImagePreviewFromPath(filePath, mimeHint)
	}

	b := img.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	dstImg := img
	if srcW > maxWidth && srcW > 0 && srcH > 0 {
		dstW := maxWidth
		dstH := max(1, srcH*dstW/srcW)
		rgba := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
		// Area/box-averaged downsampling keeps UI screenshot text crisp instead of nearest-neighbor aliasing.
		for y := 0; y < dstH; y++ {
			sy0 := b.Min.Y + y*srcH/dstH
			sy1 := b.Min.Y + (y+1)*srcH/dstH
			if sy1 <= sy0 {
				sy1 = sy0 + 1
			}
			if sy1 > b.Max.Y {
				sy1 = b.Max.Y
			}
			for x := 0; x < dstW; x++ {
				sx0 := b.Min.X + x*srcW/dstW
				sx1 := b.Min.X + (x+1)*srcW/dstW
				if sx1 <= sx0 {
					sx1 = sx0 + 1
				}
				if sx1 > b.Max.X {
					sx1 = b.Max.X
				}
				var rSum, gSum, bSum, cnt uint64
				for sy := sy0; sy < sy1; sy++ {
					for sx := sx0; sx < sx1; sx++ {
						c := color.RGBAModel.Convert(img.At(sx, sy)).(color.RGBA)
						r, g, bl := uint64(c.R), uint64(c.G), uint64(c.B)
						if c.A < 255 {
							a := uint64(c.A)
							inv := 255 - a
							r = (r*a + 24*inv) / 255
							g = (g*a + 28*inv) / 255
							bl = (bl*a + 36*inv) / 255
						}
						rSum += r
						gSum += g
						bSum += bl
						cnt++
					}
				}
				if cnt == 0 {
					cnt = 1
				}
				rgba.SetRGBA(x, y, color.RGBA{
					R: uint8(rSum / cnt),
					G: uint8(gSum / cnt),
					B: uint8(bSum / cnt),
					A: 255,
				})
			}
		}
		dstImg = rgba
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dstImg, &jpeg.Options{Quality: 86}); err != nil {
		return w.ReadImagePreviewFromPath(filePath, mimeHint)
	}
	if err := os.MkdirAll(thumbDir, 0o755); err == nil {
		if tf, tErr := os.CreateTemp(thumbDir, "thumb-*.tmp"); tErr == nil {
			tmpPath := tf.Name()
			_, wErr := tf.Write(buf.Bytes())
			cErr := tf.Close()
			if wErr == nil && cErr == nil {
				if rErr := os.Rename(tmpPath, thumbPath); rErr != nil {
					_ = os.Remove(tmpPath)
				}
			} else {
				_ = os.Remove(tmpPath)
			}
		}
	}
	dataURL := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
	w.putCachedPreview(cacheKey, dataURL)
	return dataURL, nil
}

// PrepareWorkspace sets up an isolated git worktree for code tasks or a clean sandbox dir for non-code tasks (§4.3 / B1-B2).
func (w *WorkspaceManager) PrepareWorkspace(ctx context.Context, taskID, repoPath string, isCode bool) (workDir, branch string, err error) {
	if err := os.MkdirAll(w.AttachDir(taskID), 0o755); err != nil {
		return "", "", fmt.Errorf("create attachment dir: %w", err)
	}
	// Hydrate any remote-synced task attachments into AttachDir so cross-host task handoff always carries attachments.
	if w.store != nil && strings.TrimSpace(taskID) != "" {
		if atts, aErr := w.store.ListAttachments(ctx, taskID); aErr == nil && len(atts) > 0 {
			for _, att := range atts {
				if _, hErr := w.EnsureAttachmentAvailable(ctx, att); hErr != nil {
					_, _ = w.store.AppendStep(ctx, domain.StepEvent{
						TaskID: taskID,
						Kind:   "SYSTEM",
						Title:  fmt.Sprintf("附件同步拉取失败（%s）：%v", firstNonEmpty(att.Name, att.ID), hErr),
					})
				}
			}
		}
	}
	if !isCode || strings.TrimSpace(repoPath) == "" {
		dir := filepath.Join(w.TaskRoot(taskID), "workspace")
		if strings.TrimSpace(repoPath) != "" {
			if st, statErr := os.Stat(repoPath); statErr == nil && st.IsDir() {
				return repoPath, "", nil
			}
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", "", fmt.Errorf("create non-code workspace: %w", err)
		}
		return dir, "", nil
	}

	absRepo, err := filepath.Abs(repoPath)
	if err != nil {
		return "", "", err
	}
	if _, err := os.Stat(filepath.Join(absRepo, ".git")); err != nil {
		return "", "", fmt.Errorf("所选路径不是有效的 Git 仓库：%s", absRepo)
	}

	gitCtx, gitCancel := context.WithTimeout(ctx, 30*time.Second)
	defer gitCancel()

	wtDir := filepath.Join(w.TaskRoot(taskID), "worktree")
	branch = fmt.Sprintf("starhelm/%s-%s", sanitizeName(taskID), time.Now().Format("0102-150405"))
	if _, err := os.Stat(wtDir); err == nil {
		// Verify existing worktree actually belongs to absRepo (avoid reusing RepoA's worktree when switched to RepoB).
		sameRepo := false
		if o1, _, e1 := runGitHidden(gitCtx, wtDir, "", "rev-parse", "--git-common-dir"); e1 == nil {
			if o2, _, e2 := runGitHidden(gitCtx, absRepo, "", "rev-parse", "--git-common-dir"); e2 == nil {
				p1 := strings.TrimSpace(string(o1))
				if !filepath.IsAbs(p1) {
					p1 = filepath.Join(wtDir, p1)
				}
				p2 := strings.TrimSpace(string(o2))
				if !filepath.IsAbs(p2) {
					p2 = filepath.Join(absRepo, p2)
				}
				if r1, err := filepath.EvalSymlinks(p1); err == nil && r1 != "" {
					p1 = r1
				}
				if r2, err := filepath.EvalSymlinks(p2); err == nil && r2 != "" {
					p2 = r2
				}
				sameRepo = strings.EqualFold(filepath.Clean(p1), filepath.Clean(p2))
			}
		}
		if sameRepo {
			if bOut, _, bErr := runGitHidden(gitCtx, wtDir, "", "rev-parse", "--abbrev-ref", "HEAD"); bErr == nil && strings.TrimSpace(string(bOut)) != "" {
				branch = strings.TrimSpace(string(bOut))
			}
			return wtDir, branch, nil
		}
		_ = makeWritableRecursive(wtDir)
		_ = os.RemoveAll(wtDir)
	}

	_, _, _ = runGitHidden(gitCtx, absRepo, "", "worktree", "prune")

	if out, errOut, err := runGitHidden(gitCtx, absRepo, "", "worktree", "add", "-b", branch, wtDir); err != nil {
		// Fallback to detached worktree if branch collision
		if out2, errOut2, err2 := runGitHidden(gitCtx, absRepo, "", "worktree", "add", "--detach", wtDir); err2 != nil {
			msg1 := strings.TrimSpace(string(out) + " " + string(errOut))
			msg2 := strings.TrimSpace(string(out2) + " " + string(errOut2))
			return "", "", fmt.Errorf("创建独立 git worktree 失败: %s / %s", msg1, msg2)
		}
		branch = "detached"
	}
	return wtDir, branch, nil
}

// AddAttachment copies a local file into the task's isolated read-only attachment directory, enforcing the 50MB limit (§4.6 / E1-E2).
func (w *WorkspaceManager) AddAttachment(ctx context.Context, taskID, srcPath string) (domain.Attachment, error) {
	info, err := os.Stat(srcPath)
	if err != nil {
		return domain.Attachment{}, fmt.Errorf("无法读取附件：%w", err)
	}
	if info.IsDir() {
		return domain.Attachment{}, errors.New("暂不支持直接拖入文件夹，请打包为压缩包或选择文件")
	}
	if info.Size() > MaxAttachmentBytes {
		return domain.Attachment{}, fmt.Errorf("单文件大小超过 50MB 上限（当前 %.1f MB）", float64(info.Size())/(1024*1024))
	}

	dir := w.AttachDir(taskID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return domain.Attachment{}, err
	}
	base := sanitizeFilename(filepath.Base(srcPath))
	attID := "att_" + uuid.NewString()[:8]
	dst := filepath.Join(dir, attID+"_"+base)

	in, err := os.Open(srcPath)
	if err != nil {
		return domain.Attachment{}, err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return domain.Attachment{}, err
	}
	n, copyErr := io.Copy(out, io.LimitReader(in, MaxAttachmentBytes+1))
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(dst)
		return domain.Attachment{}, copyErr
	}
	if closeErr != nil {
		_ = os.Remove(dst)
		return domain.Attachment{}, closeErr
	}
	if n > MaxAttachmentBytes {
		_ = os.Remove(dst)
		return domain.Attachment{}, errors.New("文件大小超过 50MB 上限")
	}
	// Mark read-only so agent can only read the isolated attachment (§4.6)
	_ = os.Chmod(dst, 0o444)

	mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(base)))
	att := domain.Attachment{
		ID:         attID,
		TaskID:     taskID,
		Name:       base,
		StoredPath: dst,
		SizeBytes:  n,
		MimeType:   mimeType,
		CreatedAt:  time.Now().UTC(),
	}
	if err := w.store.SaveAttachment(ctx, att); err != nil {
		_ = os.Chmod(dst, 0o644)
		_ = os.Remove(dst)
		return domain.Attachment{}, err
	}
	return att, nil
}

// CopyAttachment copies an existing stored attachment into taskID's isolated directory while preserving its clean
// display Name and deduplicating against attachments already present on the target task.
func (w *WorkspaceManager) CopyAttachment(ctx context.Context, taskID string, srcAtt domain.Attachment) (domain.Attachment, bool, error) {
	if resolvedPath, hErr := w.EnsureAttachmentAvailable(ctx, srcAtt); hErr == nil && resolvedPath != "" {
		srcAtt.StoredPath = resolvedPath
	}
	if strings.TrimSpace(srcAtt.StoredPath) == "" {
		return domain.Attachment{}, false, errors.New("源附件路径为空")
	}
	cleanName := sanitizeFilename(strings.TrimSpace(srcAtt.Name))
	if cleanName == "" || cleanName == "attachment" {
		cleanName = sanitizeFilename(filepath.Base(srcAtt.StoredPath))
	}
	existing, err := w.store.ListAttachments(ctx, taskID)
	if err == nil {
		for _, ex := range existing {
			if strings.EqualFold(strings.TrimSpace(ex.Name), cleanName) && (srcAtt.SizeBytes <= 0 || ex.SizeBytes == srcAtt.SizeBytes) {
				return ex, false, nil
			}
		}
	}
	info, err := os.Stat(srcAtt.StoredPath)
	if err != nil {
		return domain.Attachment{}, false, fmt.Errorf("无法读取附件：%w", err)
	}
	if info.IsDir() {
		return domain.Attachment{}, false, errors.New("暂不支持直接拖入文件夹")
	}
	if info.Size() > MaxAttachmentBytes {
		return domain.Attachment{}, false, fmt.Errorf("单文件大小超过 50MB 上限")
	}
	dir := w.AttachDir(taskID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return domain.Attachment{}, false, err
	}
	attID := "att_" + uuid.NewString()[:8]
	dst := filepath.Join(dir, attID+"_"+cleanName)
	in, err := os.Open(srcAtt.StoredPath)
	if err != nil {
		return domain.Attachment{}, false, err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return domain.Attachment{}, false, err
	}
	n, copyErr := io.Copy(out, io.LimitReader(in, MaxAttachmentBytes+1))
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil || n > MaxAttachmentBytes {
		_ = os.Remove(dst)
		if copyErr != nil {
			return domain.Attachment{}, false, copyErr
		}
		if closeErr != nil {
			return domain.Attachment{}, false, closeErr
		}
		return domain.Attachment{}, false, errors.New("文件大小超过 50MB 上限")
	}
	_ = os.Chmod(dst, 0o444)
	mimeType := srcAtt.MimeType
	if mimeType == "" {
		mimeType = mime.TypeByExtension(strings.ToLower(filepath.Ext(cleanName)))
	}
	att := domain.Attachment{
		ID:         attID,
		TaskID:     taskID,
		Name:       cleanName,
		StoredPath: dst,
		SizeBytes:  n,
		MimeType:   mimeType,
		BlobSHA256: srcAtt.BlobSHA256,
		CreatedAt:  time.Now().UTC(),
	}
	if err := w.store.SaveAttachment(ctx, att); err != nil {
		_ = os.Chmod(dst, 0o644)
		_ = os.Remove(dst)
		return domain.Attachment{}, false, err
	}
	return att, true, nil
}

// StageSourceMediaToAttachDir stages a verified local SourceMedia file into `<AttachDir>/source_media/`
// with 0o444 read-only permissions so every sandboxed agent (`--add-dir <AttachDir>`, Custom Agent builtin
// tools, etc.) can reliably read the file without touching the original download cache.
func (w *WorkspaceManager) StageSourceMediaToAttachDir(taskID string, m domain.SourceMedia) (string, error) {
	srcPath := strings.TrimSpace(m.LocalPath)
	if srcPath == "" {
		return "", errors.New("来源媒体本地路径为空")
	}
	info, err := os.Stat(srcPath)
	if err != nil {
		return "", err
	}
	if info.IsDir() || info.Size() <= 0 {
		return "", errors.New("来源媒体文件无效或为空")
	}
	if info.Size() > MaxAttachmentBytes {
		return "", fmt.Errorf("来源媒体超过 50MB 上限")
	}

	attachDir := filepath.Clean(w.AttachDir(taskID))
	cleanSrc := filepath.Clean(srcPath)
	if rel, rErr := filepath.Rel(attachDir, cleanSrc); rErr == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
		return cleanSrc, nil
	}

	stageDir := filepath.Join(attachDir, "source_media")
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return "", err
	}

	// Pick a clean, human-readable filename preserving the real extension from disk when m.Name lacks one.
	nameCand := sanitizeFilename(strings.TrimSpace(m.Name))
	diskBase := sanitizeFilename(filepath.Base(cleanSrc))
	if nameCand == "" || nameCand == "attachment.txt" || strings.EqualFold(nameCand, "dingtalk-file") || strings.EqualFold(nameCand, "inline-image.png") {
		if diskBase != "" && diskBase != "attachment.txt" {
			nameCand = diskBase
		}
	}
	if filepath.Ext(nameCand) == "" {
		if diskExt := filepath.Ext(diskBase); diskExt != "" {
			nameCand += diskExt
		}
	}
	// Trim overly long basenames (e.g. raw DingTalk IDs) safely while preserving extension.
	ext := filepath.Ext(nameCand)
	stem := strings.TrimSuffix(nameCand, ext)
	if r := []rune(stem); len(r) > 80 {
		stem = string(r[:80])
	}
	nameCand = stem + ext

	// Stable short prefix avoids collisions across subtasks (e.g. multiple "image.png") while staying idempotent.
	key := strings.TrimSpace(m.RemoteID) + "|" + strings.TrimSpace(m.ID) + "|" + strings.ToLower(cleanSrc)
	h := sha1.Sum([]byte(key))
	prefix := hex.EncodeToString(h[:4]) + "_"
	if !strings.HasPrefix(nameCand, prefix) {
		nameCand = prefix + nameCand
	}
	dst := filepath.Join(stageDir, nameCand)

	if dstInfo, dErr := os.Stat(dst); dErr == nil && !dstInfo.IsDir() && dstInfo.Size() == info.Size() && !dstInfo.ModTime().Before(info.ModTime()) {
		return dst, nil
	}

	in, err := os.Open(cleanSrc)
	if err != nil {
		return "", err
	}
	defer in.Close()

	// Make existing read-only copy writable before replacing (Windows requires this before truncate/rename).
	_ = os.Chmod(dst, 0o644)
	tmpFile, err := os.CreateTemp(stageDir, ".stage-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmpFile.Name()
	n, copyErr := io.Copy(tmpFile, io.LimitReader(in, MaxAttachmentBytes+1))
	closeErr := tmpFile.Close()
	if copyErr != nil || closeErr != nil || n > MaxAttachmentBytes {
		_ = os.Remove(tmpPath)
		if copyErr != nil {
			return "", copyErr
		}
		if closeErr != nil {
			return "", closeErr
		}
		return "", errors.New("来源媒体超过 50MB 上限")
	}
	_ = os.Chmod(tmpPath, 0o444)
	if rErr := os.Rename(tmpPath, dst); rErr != nil {
		_ = os.Chmod(dst, 0o644)
		_ = os.Remove(dst)
		if rErr2 := os.Rename(tmpPath, dst); rErr2 != nil {
			_ = os.Chmod(tmpPath, 0o644)
			_ = os.Remove(tmpPath)
			return "", rErr2
		}
	}
	return dst, nil
}

// RemoveAttachment deletes a task attachment record from SQLite and removes its read-only copy from the task's isolated directory.
func (w *WorkspaceManager) RemoveAttachment(ctx context.Context, taskID, attachmentID string) (domain.Attachment, error) {
	taskID = strings.TrimSpace(taskID)
	attachmentID = strings.TrimSpace(attachmentID)
	if taskID == "" || attachmentID == "" {
		return domain.Attachment{}, errors.New("缺少任务或附件 ID")
	}
	att, found, err := w.store.DeleteAttachment(ctx, taskID, attachmentID)
	if err != nil {
		return domain.Attachment{}, err
	}
	if !found {
		return domain.Attachment{}, errors.New("附件不存在或已移除")
	}
	if att.StoredPath != "" {
		attachDir := filepath.Clean(w.AttachDir(taskID))
		cleanTarget := filepath.Clean(att.StoredPath)
		if rel, rErr := filepath.Rel(attachDir, cleanTarget); rErr == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel) {
			// Attachments are marked 0o444 read-only; restore write permission first so Windows os.Remove always succeeds.
			_ = os.Chmod(cleanTarget, 0o644)
			_ = os.Remove(cleanTarget)
		}
	}
	return att, nil
}

// AddTextAttachment creates a read-only text/link attachment inside the task's isolated attachment directory (§4.6).
func (w *WorkspaceManager) AddTextAttachment(ctx context.Context, taskID, name, content string) (domain.Attachment, error) {
	if int64(len(content)) > MaxAttachmentBytes {
		return domain.Attachment{}, errors.New("补充内容超过 50MB 上限")
	}
	dir := w.AttachDir(taskID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return domain.Attachment{}, err
	}
	if strings.TrimSpace(name) == "" {
		name = fmt.Sprintf("note-%s.txt", time.Now().Format("150405"))
	}
	attID := "att_" + uuid.NewString()[:8]
	dst := filepath.Join(dir, attID+"_"+sanitizeFilename(name))
	if err := os.WriteFile(dst, []byte(content), 0o444); err != nil {
		return domain.Attachment{}, err
	}
	att := domain.Attachment{
		ID:         attID,
		TaskID:     taskID,
		Name:       name,
		StoredPath: dst,
		SizeBytes:  int64(len(content)),
		MimeType:   "text/plain",
		CreatedAt:  time.Now().UTC(),
	}
	if err := w.store.SaveAttachment(ctx, att); err != nil {
		_ = os.Chmod(dst, 0o644)
		_ = os.Remove(dst)
		return domain.Attachment{}, err
	}
	return att, nil
}

// MaterializeAttachmentBytes writes raw attachment bytes into the task's local AttachDir for an existing
// synced attachment record whose StoredPath does not yet exist on this host, updating StoredPath in SQLite.
func (s *Scheduler) MaterializeAttachmentBytes(ctx context.Context, att domain.Attachment, data []byte) (domain.Attachment, error) {
	if s == nil || s.workspace == nil {
		return domain.Attachment{}, errors.New("workspace manager unavailable")
	}
	return s.workspace.MaterializeAttachmentBytes(ctx, att, data)
}

func (w *WorkspaceManager) MaterializeAttachmentBytes(ctx context.Context, att domain.Attachment, data []byte) (domain.Attachment, error) {
	if len(data) == 0 {
		return domain.Attachment{}, errors.New("附件内容为空")
	}
	if int64(len(data)) > MaxAttachmentBytes {
		return domain.Attachment{}, fmt.Errorf("单文件大小超过 50MB 上限（当前 %.1f MB）", float64(len(data))/(1024*1024))
	}
	dir := w.AttachDir(att.TaskID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return domain.Attachment{}, err
	}
	cleanName := sanitizeFilename(strings.TrimSpace(att.Name))
	if cleanName == "" || cleanName == "attachment" {
		cleanName = "attachment.bin"
	}
	prefix := sanitizeName(strings.TrimSpace(att.ID))
	if prefix == "" || prefix == "task" {
		prefix = "att_" + uuid.NewString()[:8]
	}
	dst := filepath.Join(dir, prefix+"_"+cleanName)
	_ = os.Chmod(dst, 0o644)
	if err := os.WriteFile(dst, data, 0o444); err != nil {
		return domain.Attachment{}, err
	}
	att.StoredPath = dst
	if att.SizeBytes <= 0 {
		att.SizeBytes = int64(len(data))
	}
	if w.store != nil && strings.TrimSpace(att.ID) != "" {
		_ = w.store.UpdateAttachmentStoredPath(ctx, att.ID, dst)
	}
	return att, nil
}

// AddBytesAttachment saves a pasted screenshot or dragged file payload directly into the task's read-only attachment folder.
func (w *WorkspaceManager) AddBytesAttachment(ctx context.Context, taskID, name, mimeType string, data []byte) (domain.Attachment, error) {
	if int64(len(data)) == 0 {
		return domain.Attachment{}, errors.New("附件内容为空")
	}
	if int64(len(data)) > MaxAttachmentBytes {
		return domain.Attachment{}, fmt.Errorf("单文件大小超过 50MB 上限（当前 %.1f MB）", float64(len(data))/(1024*1024))
	}
	dir := w.AttachDir(taskID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return domain.Attachment{}, err
	}
	mimeType = strings.TrimSpace(mimeType)
	cleanName := strings.TrimSpace(name)
	if cleanName == "" {
		ext := ".bin"
		switch strings.ToLower(mimeType) {
		case "image/png":
			ext = ".png"
		case "image/jpeg", "image/jpg":
			ext = ".jpg"
		case "image/webp":
			ext = ".webp"
		case "image/gif":
			ext = ".gif"
		case "text/plain":
			ext = ".txt"
		}
		cleanName = fmt.Sprintf("screenshot-%s%s", time.Now().Format("150405"), ext)
	}
	if mimeType == "" {
		mimeType = mime.TypeByExtension(strings.ToLower(filepath.Ext(cleanName)))
	}
	attID := "att_" + uuid.NewString()[:8]
	dst := filepath.Join(dir, attID+"_"+sanitizeFilename(cleanName))
	if err := os.WriteFile(dst, data, 0o444); err != nil {
		return domain.Attachment{}, err
	}
	att := domain.Attachment{
		ID:         attID,
		TaskID:     taskID,
		Name:       cleanName,
		StoredPath: dst,
		SizeBytes:  int64(len(data)),
		MimeType:   mimeType,
		CreatedAt:  time.Now().UTC(),
	}
	if err := w.store.SaveAttachment(ctx, att); err != nil {
		_ = os.Chmod(dst, 0o644)
		_ = os.Remove(dst)
		return domain.Attachment{}, err
	}
	return att, nil
}

// ReadAttachmentPreview returns a bounded data URL for image attachments (<= 4MB) so the UI can show thumbnails & lightbox previews.
func (w *WorkspaceManager) ReadAttachmentPreview(ctx context.Context, taskID, attID string) (string, error) {
	t, err := w.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return "", errors.New("任务不存在")
	}
	for _, a := range t.Attachments {
		if a.ID != attID {
			continue
		}
		mt := strings.ToLower(strings.TrimSpace(a.MimeType))
		if mt == "" {
			mt = strings.ToLower(mime.TypeByExtension(strings.ToLower(filepath.Ext(a.Name))))
		}
		if !strings.HasPrefix(mt, "image/") {
			return "", errors.New("该附件不是图片格式")
		}
		if a.SizeBytes > 12*1024*1024 {
			return "", errors.New("图片超过 12MB，请在文件夹中查看")
		}
		localPath := a.StoredPath
		if p, hErr := w.EnsureAttachmentAvailable(ctx, a); hErr == nil && p != "" {
			localPath = p
		}
		b, rErr := os.ReadFile(localPath)
		if rErr != nil {
			return "", rErr
		}
		return "data:" + mt + ";base64," + base64.StdEncoding.EncodeToString(b), nil
	}
	return "", errors.New("未找到指定附件")
}

// CollectGitChanges inspects a git worktree for modified, staged, deleted, renamed, and untracked files
// to populate the Review Workbench, preserving UTF-8 filenames via core.quotepath=false (§4.7 / F1).
func (w *WorkspaceManager) CollectGitChanges(ctx context.Context, workDir string) []domain.FileChange {
	if strings.TrimSpace(workDir) == "" {
		return nil
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	var out []domain.FileChange
	seen := map[string]bool{}

	parseNumstat := func(raw string) {
		for _, ln := range strings.Split(strings.TrimRight(raw, "\r\n"), "\n") {
			ln = strings.TrimRight(ln, "\r")
			parts := strings.Split(ln, "\t")
			if len(parts) < 3 {
				continue
			}
			rel := gitOpsNormalizeRel(gitOpsUnquotePath(parts[2]))
			if rel == "" || seen[strings.ToLower(rel)] {
				continue
			}
			seen[strings.ToLower(rel)] = true
			if parts[0] == "-" || parts[1] == "-" {
				out = append(out, domain.FileChange{Path: rel, Add: "bin", Del: "-"})
			} else {
				out = append(out, domain.FileChange{
					Path: rel,
					Add:  "+" + parts[0],
					Del:  "-" + parts[1],
				})
			}
		}
	}

	// Prefer combined staged + unstaged diff against HEAD; fall back to cached + unstaged on unborn repos.
	if _, _, headErr := runGitHidden(ctx, workDir, "", "rev-parse", "--verify", "HEAD"); headErr == nil {
		if raw, _, err := runGitHidden(ctx, workDir, "", "-c", "core.quotepath=false", "diff", "--no-renames", "--numstat", "HEAD"); err == nil {
			parseNumstat(string(raw))
		}
	} else {
		if raw, _, err := runGitHidden(ctx, workDir, "", "-c", "core.quotepath=false", "diff", "--cached", "--no-renames", "--numstat"); err == nil {
			parseNumstat(string(raw))
		}
		if raw, _, err := runGitHidden(ctx, workDir, "", "-c", "core.quotepath=false", "diff", "--no-renames", "--numstat"); err == nil {
			parseNumstat(string(raw))
		}
	}

	if raw, _, err := runGitHidden(ctx, workDir, "", "-c", "core.quotepath=false", "status", "--porcelain=v1", "-uall"); err == nil {
		for _, e := range gitOpsParseStatusPorcelain(string(raw)) {
			if e.RelPath == "" || seen[strings.ToLower(e.RelPath)] {
				continue
			}
			seen[strings.ToLower(e.RelPath)] = true
			if e.X == 'D' || e.Y == 'D' {
				out = append(out, domain.FileChange{Path: e.RelPath, Add: "+0", Del: "-del"})
			} else {
				out = append(out, domain.FileChange{Path: e.RelPath, Add: "+new", Del: "-0"})
			}
		}
	}
	return out
}

// CountExpiredWorkspaces returns how many archived/completed task dirs exceed retentionDays (§4.8).
func (w *WorkspaceManager) CountExpiredWorkspaces(ctx context.Context, retentionDays int) int {
	if retentionDays <= 0 {
		retentionDays = 30
	}
	cutoff := time.Now().AddDate(0, 0, -retentionDays)
	tasks, err := w.store.ListTasksLight(ctx)
	if err != nil {
		return 0
	}
	count := 0
	for _, t := range tasks {
		if (t.Status == domain.StatusArchived || t.Status == domain.StatusDone || t.Status == domain.StatusCancelled) &&
			t.UpdatedAt.Before(cutoff) {
			if _, err := os.Stat(w.TaskRoot(t.ID)); err == nil {
				count++
			}
		}
	}
	return count
}

// CleanupExpiredWorkspaces removes old task directories ONLY if zero pending/failed writebacks exist (§4.8).
func (w *WorkspaceManager) CleanupExpiredWorkspaces(ctx context.Context, retentionDays int) (int, error) {
	blocked, err := w.store.HasPendingOrFailedWritebacks(ctx)
	if err != nil {
		return 0, err
	}
	if blocked {
		return 0, errors.New("存在待回写或回写失败的已完成任务，已阻止清理任务目录")
	}
	if retentionDays <= 0 {
		retentionDays = 30
	}
	cutoff := time.Now().AddDate(0, 0, -retentionDays)
	tasks, err := w.store.ListTasksLight(ctx)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, t := range tasks {
		if (t.Status == domain.StatusArchived || t.Status == domain.StatusDone || t.Status == domain.StatusCancelled) &&
			t.WritebackStatus != domain.WritebackPending && t.WritebackStatus != domain.WritebackFailed &&
			t.UpdatedAt.Before(cutoff) {
			dir := w.TaskRoot(t.ID)
			if _, statErr := os.Stat(dir); statErr == nil {
				// ONLY remove StarHelm-owned worktrees under TaskRoot(t.ID); NEVER force-remove Orca-managed worktrees!
				if t.IsCodeTask && t.RepoPath != "" && t.WorkspacePath != "" {
					rel, relErr := filepath.Rel(filepath.Clean(dir), filepath.Clean(t.WorkspacePath))
					if relErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
						_, _, _ = runGitHidden(ctx, t.RepoPath, "", "worktree", "remove", "--force", t.WorkspacePath)
					}
				}
				_ = makeWritableRecursive(dir)
				if rmErr := os.RemoveAll(dir); rmErr == nil {
					removed++
				}
			}
			_ = w.store.SaveTaskScreen(ctx, t.ID, "")
		}
	}
	w.pruneThumbCache(cutoff)
	return removed, nil
}

// configureGitCmd hardens every background git invocation across Windows/macOS/Linux:
// full process-group kill on timeout/cancel and non-interactive terminal prompt suppression.
func configureGitCmd(cmd *exec.Cmd) {
	sysutil.ConfigureCmdLifecycle(cmd)
	base := cmd.Env
	if len(base) == 0 {
		base = os.Environ()
	}
	cmd.Env = append(base, "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=Never", "SSH_ASKPASS_REQUIRE=never")
}

func gitHiddenEnv() []string {
	return append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=Never", "SSH_ASKPASS_REQUIRE=never")
}

// runGitHidden runs git inside the isolated invisible Win32 desktop ("StarHelmHeadless") on Windows
// so Git for Windows' 43KB git.exe launcher shim and its mingw64/sh/hook grandchildren can never
// flash visible black console windows during task dispatch, worktree creation, or diff refresh.
func runGitHidden(ctx context.Context, dir, stdin string, args ...string) ([]byte, []byte, error) {
	fullArgs := make([]string, 0, len(args)+2)
	if strings.TrimSpace(dir) != "" {
		fullArgs = append(fullArgs, "-C", dir)
	}
	fullArgs = append(fullArgs, args...)
	return sysutil.RunHiddenProcess(ctx, "git", fullArgs, "", gitHiddenEnv(), stdin)
}

func (w *WorkspaceManager) pruneThumbCache(cutoff time.Time) {
	thumbDir := filepath.Join(w.dataRoot, "thumb-cache")
	entries, err := os.ReadDir(thumbDir)
	if err != nil {
		return
	}
	var totalBytes int64
	type thumbFile struct {
		path string
		mod  time.Time
		size int64
	}
	var kept []thumbFile
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		p := filepath.Join(thumbDir, de.Name())
		fi, err := de.Info()
		if err != nil {
			continue
		}
		if fi.ModTime().Before(cutoff) {
			_ = os.Remove(p)
			continue
		}
		totalBytes += fi.Size()
		kept = append(kept, thumbFile{path: p, mod: fi.ModTime(), size: fi.Size()})
	}
	const maxThumbCacheBytes = 200 * 1024 * 1024
	if totalBytes > maxThumbCacheBytes {
		for _, f := range kept {
			if totalBytes <= maxThumbCacheBytes {
				break
			}
			if os.Remove(f.path) == nil {
				totalBytes -= f.size
			}
		}
	}
}

func makeWritableRecursive(root string) error {
	return filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			_ = os.Chmod(path, 0o644)
		}
		return nil
	})
}

func sanitizeFilename(s string) string {
	var sb strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch r {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			sb.WriteByte('_')
		default:
			if r >= 0x20 {
				sb.WriteRune(r)
			}
		}
	}
	res := strings.Trim(sb.String(), ". ")
	if res == "" {
		return "attachment.txt"
	}
	return res
}

func sanitizeName(s string) string {
	var sb strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			sb.WriteRune(r)
		} else {
			sb.WriteByte('_')
		}
	}
	out := strings.Trim(sb.String(), "._ ")
	if out == "" || out == "." || out == ".." {
		return "task"
	}
	return out
}
