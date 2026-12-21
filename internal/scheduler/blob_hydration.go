package scheduler

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
)

const (
	maxHydratedBlobUncompressedBytes = 8 * 1024 * 1024
	maxTaskBlobUploadBytes           = 10 * 1024 * 1024
	maxSourceMediaUploadBytes        = 32 * 1024 * 1024
	screenBlobPeriodicMinInterval    = 30 * time.Second
	screenBlobPeriodicMinChars       = 256
	screenBlobMaxSteps               = 120
	diffsBlobMaxFiles                = 80
	diffsBlobMaxUncompressedBytes    = 4 * 1024 * 1024
	diffsBlobRunningMinInterval      = 2 * time.Minute
	maxDiffsCacheEntries             = 32
	blobFailCooldown                 = 60 * time.Second
	maxBlobTrackerEntries            = 512
)

type hydratedDiffsEntry struct {
	sha   string
	diffs map[string]domain.FileDiffResult
}

type taskStepsSyncReplacer interface {
	ReplaceTaskStepsFromSync(ctx context.Context, taskID string, steps []domain.StepEvent) error
}

type taskStepsForceSyncReplacer interface {
	ForceReplaceTaskStepsFromSync(ctx context.Context, taskID string, steps []domain.StepEvent) error
}

func (s *Scheduler) mediaLockFor(key string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return &s.mediaLocks[h.Sum32()%uint32(len(s.mediaLocks))]
}

func (s *Scheduler) isBlobInFailCooldown(blobSHA string) bool {
	if s == nil || blobSHA == "" {
		return false
	}
	now := time.Now()
	s.blobHydrateMu.Lock()
	until, ok := s.blobFailUntil[blobSHA]
	if ok && !now.Before(until) {
		delete(s.blobFailUntil, blobSHA)
		ok = false
	}
	s.blobHydrateMu.Unlock()
	return ok
}

func (s *Scheduler) markBlobFailed(blobSHA string) {
	if s == nil || blobSHA == "" {
		return
	}
	now := time.Now()
	s.blobHydrateMu.Lock()
	if s.blobFailUntil == nil {
		s.blobFailUntil = make(map[string]time.Time)
	}
	if len(s.blobFailUntil) >= maxBlobTrackerEntries {
		for k, exp := range s.blobFailUntil {
			if !now.Before(exp) {
				delete(s.blobFailUntil, k)
			}
		}
		if len(s.blobFailUntil) >= maxBlobTrackerEntries {
			// Evict oldest entry to keep bounded memory.
			var oldestKey string
			var oldestTime time.Time
			for k, exp := range s.blobFailUntil {
				if oldestKey == "" || exp.Before(oldestTime) {
					oldestKey = k
					oldestTime = exp
				}
			}
			if oldestKey != "" {
				delete(s.blobFailUntil, oldestKey)
			}
		}
	}
	s.blobFailUntil[blobSHA] = now.Add(blobFailCooldown)
	s.blobHydrateMu.Unlock()
}

func (s *Scheduler) clearBlobFailed(blobSHA string) {
	if s == nil || blobSHA == "" {
		return
	}
	s.blobHydrateMu.Lock()
	delete(s.blobFailUntil, blobSHA)
	s.blobHydrateMu.Unlock()
}

func (s *Scheduler) getHydratedScreenSHA(taskID string) string {
	s.blobHydrateMu.Lock()
	sha := s.hydratedScreenSHA[taskID]
	s.blobHydrateMu.Unlock()
	return sha
}

func (s *Scheduler) setHydratedScreenSHA(taskID, sha string) {
	if s == nil || taskID == "" || sha == "" {
		return
	}
	s.blobHydrateMu.Lock()
	if s.hydratedScreenSHA == nil {
		s.hydratedScreenSHA = make(map[string]string)
	}
	if len(s.hydratedScreenSHA) >= maxBlobTrackerEntries {
		if _, exists := s.hydratedScreenSHA[taskID]; !exists {
			for k := range s.hydratedScreenSHA {
				delete(s.hydratedScreenSHA, k)
				break
			}
		}
	}
	s.hydratedScreenSHA[taskID] = sha
	s.blobHydrateMu.Unlock()
}

func (s *Scheduler) getHydratedStepsSHA(taskID string) string {
	s.blobHydrateMu.Lock()
	sha := s.hydratedStepsSHA[taskID]
	s.blobHydrateMu.Unlock()
	return sha
}

func (s *Scheduler) hasHydratedStepsSHA(taskID string) bool {
	return s.getHydratedStepsSHA(taskID) != ""
}

func (s *Scheduler) setHydratedStepsSHA(taskID, sha string) {
	if s == nil || taskID == "" || sha == "" {
		return
	}
	s.blobHydrateMu.Lock()
	if s.hydratedStepsSHA == nil {
		s.hydratedStepsSHA = make(map[string]string)
	}
	if len(s.hydratedStepsSHA) >= maxBlobTrackerEntries {
		if _, exists := s.hydratedStepsSHA[taskID]; !exists {
			for k := range s.hydratedStepsSHA {
				delete(s.hydratedStepsSHA, k)
				break
			}
		}
	}
	s.hydratedStepsSHA[taskID] = sha
	s.blobHydrateMu.Unlock()
}

func (s *Scheduler) clearTaskBlobHydrationState(taskID string) {
	if s == nil || taskID == "" {
		return
	}
	s.blobHydrateMu.Lock()
	delete(s.hydratedScreenSHA, taskID)
	delete(s.hydratedStepsSHA, taskID)
	delete(s.hydratedDiffs, taskID)
	delete(s.diffsBlobLastUpload, taskID)
	s.blobHydrateMu.Unlock()
}

func normalizeDiffBlobKey(p string) string {
	s := strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	s = strings.TrimPrefix(s, "./")
	for strings.HasPrefix(s, "/") {
		s = strings.TrimPrefix(s, "/")
	}
	return s
}

func (s *Scheduler) uploadTaskDiffsAsync(taskID string) {
	id := strings.TrimSpace(taskID)
	if s == nil || id == "" || s.getBlobUploadFn() == nil {
		return
	}
	s.blobHydrateMu.Lock()
	delete(s.diffsBlobLastUpload, id)
	s.blobHydrateMu.Unlock()
	s.uploadTaskScreenAndStepsAsync(id)
}

func (s *Scheduler) setHydratedDiffsCache(taskID, sha string, diffs map[string]domain.FileDiffResult) {
	if s == nil || taskID == "" || sha == "" || len(diffs) == 0 {
		return
	}
	s.blobHydrateMu.Lock()
	if s.hydratedDiffs == nil {
		s.hydratedDiffs = make(map[string]*hydratedDiffsEntry)
	}
	if len(s.hydratedDiffs) >= maxDiffsCacheEntries {
		if _, exists := s.hydratedDiffs[taskID]; !exists {
			for k := range s.hydratedDiffs {
				delete(s.hydratedDiffs, k)
				break
			}
		}
	}
	s.hydratedDiffs[taskID] = &hydratedDiffsEntry{sha: sha, diffs: diffs}
	s.blobHydrateMu.Unlock()
}

func (s *Scheduler) shouldUploadTaskDiffs(t *domain.Task) bool {
	if s == nil || t == nil || len(t.Files) == 0 {
		return false
	}
	if strings.TrimSpace(t.DiffsBlobSHA256) == "" {
		return true
	}
	if t.Status != domain.StatusRunning {
		return true
	}
	s.blobHydrateMu.Lock()
	last := s.diffsBlobLastUpload[t.ID]
	s.blobHydrateMu.Unlock()
	return last.IsZero() || time.Since(last) >= diffsBlobRunningMinInterval
}

func (s *Scheduler) collectTaskDiffsMap(ctx context.Context, t *domain.Task) map[string]domain.FileDiffResult {
	if s == nil || t == nil || len(t.Files) == 0 {
		return nil
	}
	if s.resolveTaskWorkspaceForGitOps(ctx, t) == "" {
		return nil
	}
	diffs := make(map[string]domain.FileDiffResult, min(len(t.Files), diffsBlobMaxFiles))
	totalBytes := 0
	for i, fc := range t.Files {
		if i >= diffsBlobMaxFiles || ctx.Err() != nil {
			break
		}
		key := normalizeDiffBlobKey(fc.Path)
		if key == "" {
			continue
		}
		if _, dup := diffs[key]; dup {
			continue
		}
		res, err := s.getTaskFileDiffLocal(ctx, t, fc.Path)
		if err != nil {
			continue
		}
		res.TaskID = ""
		res.FilePath = key
		estBytes := len(res.Diff) + len(key) + 128
		if totalBytes+estBytes > diffsBlobMaxUncompressedBytes {
			break
		}
		diffs[key] = res
		totalBytes += estBytes
	}
	if len(diffs) == 0 {
		return nil
	}
	return diffs
}

// GetTaskFileDiffFromBlob downloads and gunzips a task's E2EE synced file-diffs blob (cached per task+SHA)
// so cross-device and offline diff review works without local repo access or an online owner host.
func (s *Scheduler) GetTaskFileDiffFromBlob(ctx context.Context, taskID, filePath string) (domain.FileDiffResult, bool) {
	id := strings.TrimSpace(taskID)
	wantKey := normalizeDiffBlobKey(filePath)
	if s == nil || s.store == nil || id == "" || wantKey == "" {
		return domain.FileDiffResult{}, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	t, err := s.store.GetTaskMeta(ctx, id)
	if err != nil || t == nil {
		return domain.FileDiffResult{}, false
	}
	blobSHA := strings.ToLower(strings.TrimSpace(t.DiffsBlobSHA256))
	if blobSHA == "" {
		return domain.FileDiffResult{}, false
	}

	lookup := func(diffs map[string]domain.FileDiffResult) (domain.FileDiffResult, bool) {
		if len(diffs) == 0 {
			return domain.FileDiffResult{}, false
		}
		if res, ok := diffs[wantKey]; ok {
			res.TaskID = id
			if res.FilePath == "" {
				res.FilePath = wantKey
			}
			return res, true
		}
		wantLow := strings.ToLower(wantKey)
		for k, res := range diffs {
			if strings.ToLower(k) == wantLow {
				res.TaskID = id
				if res.FilePath == "" {
					res.FilePath = k
				}
				return res, true
			}
		}
		return domain.FileDiffResult{}, false
	}

	s.blobHydrateMu.Lock()
	cached := s.hydratedDiffs[id]
	s.blobHydrateMu.Unlock()
	if cached != nil && cached.sha == blobSHA {
		return lookup(cached.diffs)
	}

	downloadFn := s.getBlobDownloadFn()
	if downloadFn == nil || s.isBlobInFailCooldown(blobSHA) {
		return domain.FileDiffResult{}, false
	}

	ml := s.mediaLockFor("diffs_blob:" + id)
	ml.Lock()
	defer ml.Unlock()

	s.blobHydrateMu.Lock()
	cached = s.hydratedDiffs[id]
	s.blobHydrateMu.Unlock()
	if cached != nil && cached.sha == blobSHA {
		return lookup(cached.diffs)
	}
	if s.isBlobInFailCooldown(blobSHA) {
		return domain.FileDiffResult{}, false
	}

	dlCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		dlCtx, cancel = context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
	}
	raw, err := downloadFn(dlCtx, blobSHA)
	if err != nil || len(raw) == 0 {
		s.markBlobFailed(blobSHA)
		return domain.FileDiffResult{}, false
	}
	if sha256HexBytes(raw) != blobSHA {
		s.markBlobFailed(blobSHA)
		return domain.FileDiffResult{}, false
	}
	plain, err := gunzipBounded(raw, maxHydratedBlobUncompressedBytes)
	if err != nil || len(plain) == 0 {
		s.markBlobFailed(blobSHA)
		return domain.FileDiffResult{}, false
	}
	var diffs map[string]domain.FileDiffResult
	if err := json.Unmarshal(plain, &diffs); err != nil || len(diffs) == 0 {
		s.markBlobFailed(blobSHA)
		return domain.FileDiffResult{}, false
	}
	s.clearBlobFailed(blobSHA)
	s.setHydratedDiffsCache(id, blobSHA, diffs)
	return lookup(diffs)
}

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func gzipDeterministic(plain []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		return nil, err
	}
	// Deterministic gzip header ensures identical inputs hash to the exact same SHA-256 across hosts/runs.
	zw.ModTime = time.Time{}
	zw.OS = 255
	if _, err := zw.Write(plain); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func gunzipBounded(gz []byte, maxBytes int64) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out, err := io.ReadAll(io.LimitReader(zr, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(out)) > maxBytes {
		return nil, fmt.Errorf("decompressed blob exceeds %d bytes", maxBytes)
	}
	return out, nil
}

func writeBytesAtomically(dir, destPath string, data []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".blob-hydrate-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	_ = os.Chmod(tmpPath, 0o644)
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Chmod(destPath, 0o644)
		_ = os.Remove(destPath)
		if err2 := os.Rename(tmpPath, destPath); err2 != nil {
			_ = os.Remove(tmpPath)
			return err2
		}
	}
	return nil
}

func chooseSourceMediaFilePath(mediaDir, mediaID, name, mimeType, blobSHA string) string {
	safeName := sanitizeFilename(strings.TrimSpace(name))
	if safeName == "" || safeName == "." || safeName == ".." {
		safeName = sanitizeName(strings.TrimSpace(mediaID))
	}
	if safeName == "" || safeName == "task" {
		if len(blobSHA) >= 12 {
			safeName = "media_" + blobSHA[:12]
		} else {
			safeName = "media"
		}
	}
	if filepath.Ext(safeName) == "" && strings.TrimSpace(mimeType) != "" {
		mt := strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0]))
		switch mt {
		case "image/png":
			safeName += ".png"
		case "image/jpeg", "image/jpg":
			safeName += ".jpg"
		case "image/webp":
			safeName += ".webp"
		case "image/gif":
			safeName += ".gif"
		case "application/pdf":
			safeName += ".pdf"
		default:
			if exts, err := mime.ExtensionsByType(mt); err == nil && len(exts) > 0 {
				safeName += exts[0]
			}
		}
	}
	prefix := sanitizeName(strings.TrimSpace(mediaID))
	if prefix != "" && prefix != "task" && !strings.HasPrefix(strings.ToLower(safeName), strings.ToLower(prefix)+"_") {
		safeName = prefix + "_" + safeName
	}
	return filepath.Join(mediaDir, safeName)
}

func matchSourceMediaIndex(list []domain.SourceMedia, mediaID, remoteID, remoteURL string) int {
	normTargetID := strings.TrimSpace(mediaID)
	if strings.HasPrefix(normTargetID, "dingtalk-file://") || strings.HasPrefix(normTargetID, "dingtalk-media://") {
		rawSpec := strings.TrimPrefix(strings.TrimPrefix(normTargetID, "dingtalk-file://"), "dingtalk-media://")
		if parts := strings.SplitN(rawSpec, ":", 2); len(parts) == 2 && (parts[0] == "mediaId" || parts[0] == "fileId") {
			normTargetID = parts[1]
		} else {
			normTargetID = rawSpec
		}
	}
	targetCanon := sources.CanonicalDingTalkMediaKey(firstNonEmpty(remoteID, normTargetID))
	for i := range list {
		sm := list[i]
		if (mediaID != "" && (sm.ID == mediaID || sm.RemoteID == mediaID || sm.RemoteURL == mediaID)) ||
			(normTargetID != "" && (sm.ID == normTargetID || sm.RemoteID == normTargetID)) ||
			(remoteID != "" && sm.RemoteID == remoteID) ||
			(remoteURL != "" && sm.RemoteURL == remoteURL) ||
			(targetCanon != "" && sm.RemoteID != "" && sources.CanonicalDingTalkMediaKey(sm.RemoteID) == targetCanon) {
			return i
		}
	}
	return -1
}

// uploadTaskScreenAndStepsAsync debounces/coalesces per-task gzipped terminal screen and execution steps
// uploads to the configured encrypted Relay/WebDAV blob transfer callback and records SHA-256 pointers quietly.
func (s *Scheduler) uploadTaskScreenAndStepsAsync(taskID string) {
	id := strings.TrimSpace(taskID)
	if s == nil || s.store == nil || id == "" || s.getBlobUploadFn() == nil {
		return
	}
	s.screenBlobUploadMu.Lock()
	if s.screenBlobUploadInFlight == nil {
		s.screenBlobUploadInFlight = map[string]bool{}
	}
	if s.screenBlobUploadPending == nil {
		s.screenBlobUploadPending = map[string]bool{}
	}
	if s.screenBlobUploadInFlight[id] {
		s.screenBlobUploadPending[id] = true
		s.screenBlobUploadMu.Unlock()
		return
	}
	s.screenBlobUploadInFlight[id] = true
	s.screenBlobUploadMu.Unlock()

	go func() {
		for {
			s.uploadTaskScreenAndStepsNow(context.Background(), id)
			s.screenBlobUploadMu.Lock()
			if s.screenBlobUploadPending[id] {
				delete(s.screenBlobUploadPending, id)
				s.screenBlobUploadMu.Unlock()
				continue
			}
			delete(s.screenBlobUploadInFlight, id)
			s.screenBlobUploadMu.Unlock()
			return
		}
	}()
}

// maybeUploadTaskScreenPeriodic throttles mid-turn screen/steps uploads so substantial terminal output
// becomes viewable across devices without spamming Relay on every frame.
func (s *Scheduler) maybeUploadTaskScreenPeriodic(taskID, scr string) {
	id := strings.TrimSpace(taskID)
	if s == nil || id == "" || len(scr) < screenBlobPeriodicMinChars || s.getBlobUploadFn() == nil {
		return
	}
	now := time.Now()
	s.screenBlobUploadMu.Lock()
	if s.screenBlobLastPeriodic == nil {
		s.screenBlobLastPeriodic = map[string]time.Time{}
	}
	if last := s.screenBlobLastPeriodic[id]; !last.IsZero() && now.Sub(last) < screenBlobPeriodicMinInterval {
		s.screenBlobUploadMu.Unlock()
		return
	}
	s.screenBlobLastPeriodic[id] = now
	s.screenBlobUploadMu.Unlock()
	s.uploadTaskScreenAndStepsAsync(id)
}

func (s *Scheduler) pruneScreenBlobPeriodic(now time.Time, activeIDs map[string]bool, focusedTaskID string) {
	if s == nil {
		return
	}
	s.screenBlobUploadMu.Lock()
	for tid, ts := range s.screenBlobLastPeriodic {
		if now.Sub(ts) > time.Hour || (activeIDs != nil && !activeIDs[tid] && tid != focusedTaskID) {
			delete(s.screenBlobLastPeriodic, tid)
		}
	}
	s.screenBlobUploadMu.Unlock()
}

// UploadTaskScreenAndStepsNow synchronously uploads the task's latest terminal screen and steps blobs.
func (s *Scheduler) UploadTaskScreenAndStepsNow(parentCtx context.Context, taskID string) {
	s.uploadTaskScreenAndStepsNow(parentCtx, taskID)
}

func (s *Scheduler) uploadTaskScreenAndStepsNow(parentCtx context.Context, taskID string) {
	if s == nil || s.store == nil || strings.TrimSpace(taskID) == "" {
		return
	}
	uploadFn := s.getBlobUploadFn()
	if uploadFn == nil {
		return
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentCtx, 20*time.Second)
	defer cancel()

	t, err := s.store.GetTaskMeta(ctx, taskID)
	if err != nil || t == nil {
		return
	}
	if s.isOwnedByOtherHost(t.OwnerHostID) {
		return
	}

	var newScreenSHA string
	s.mu.Lock()
	scr := s.liveScreens[taskID]
	s.mu.Unlock()
	if scr == "" {
		if dbScr, sErr := s.store.GetTaskScreen(ctx, taskID); sErr == nil {
			scr = dbScr
		}
	}
	if strings.TrimSpace(scr) != "" {
		if gz, gErr := gzipDeterministic([]byte(scr)); gErr == nil && len(gz) > 0 && len(gz) <= maxTaskBlobUploadBytes {
			sha := sha256HexBytes(gz)
			if sha != strings.ToLower(strings.TrimSpace(t.ScreenBlobSHA256)) {
				if uErr := uploadFn(ctx, sha, gz); uErr == nil {
					newScreenSHA = sha
				}
			}
		}
	}

	var newStepsSHA string
	if steps, lErr := s.store.ListSteps(ctx, taskID, screenBlobMaxSteps); lErr == nil && len(steps) > 0 {
		if rawJSON, mErr := json.Marshal(steps); mErr == nil && len(rawJSON) > 0 {
			if gz, gErr := gzipDeterministic(rawJSON); gErr == nil && len(gz) > 0 && len(gz) <= maxTaskBlobUploadBytes {
				sha := sha256HexBytes(gz)
				if sha != strings.ToLower(strings.TrimSpace(t.StepsBlobSHA256)) {
					if uErr := uploadFn(ctx, sha, gz); uErr == nil {
						newStepsSHA = sha
					}
				}
			}
		}
	}

	var newDiffsSHA string
	var newDiffsMap map[string]domain.FileDiffResult
	if s.shouldUploadTaskDiffs(t) {
		if diffs := s.collectTaskDiffsMap(ctx, t); len(diffs) > 0 {
			if rawJSON, mErr := json.Marshal(diffs); mErr == nil && len(rawJSON) > 0 {
				if gz, gErr := gzipDeterministic(rawJSON); gErr == nil && len(gz) > 0 && len(gz) <= maxTaskBlobUploadBytes {
					sha := sha256HexBytes(gz)
					if sha != strings.ToLower(strings.TrimSpace(t.DiffsBlobSHA256)) {
						if uErr := uploadFn(ctx, sha, gz); uErr == nil {
							newDiffsSHA = sha
							newDiffsMap = diffs
						}
					} else {
						s.setHydratedDiffsCache(taskID, sha, diffs)
					}
				}
			}
		}
		s.blobHydrateMu.Lock()
		if s.diffsBlobLastUpload == nil {
			s.diffsBlobLastUpload = make(map[string]time.Time)
		}
		s.diffsBlobLastUpload[taskID] = time.Now()
		s.blobHydrateMu.Unlock()
	}

	if newScreenSHA == "" && newStepsSHA == "" && newDiffsSHA == "" {
		return
	}
	if newScreenSHA != "" {
		s.setHydratedScreenSHA(taskID, newScreenSHA)
	}
	if newStepsSHA != "" {
		s.setHydratedStepsSHA(taskID, newStepsSHA)
	}
	if newDiffsSHA != "" && len(newDiffsMap) > 0 {
		s.setHydratedDiffsCache(taskID, newDiffsSHA, newDiffsMap)
	}
	_, _ = s.store.UpdateTaskQuiet(ctx, taskID, func(cur *domain.Task) (bool, error) {
		changed := false
		if newScreenSHA != "" && !strings.EqualFold(strings.TrimSpace(cur.ScreenBlobSHA256), newScreenSHA) {
			cur.ScreenBlobSHA256 = newScreenSHA
			changed = true
		}
		if newStepsSHA != "" && !strings.EqualFold(strings.TrimSpace(cur.StepsBlobSHA256), newStepsSHA) {
			cur.StepsBlobSHA256 = newStepsSHA
			changed = true
		}
		if newDiffsSHA != "" && !strings.EqualFold(strings.TrimSpace(cur.DiffsBlobSHA256), newDiffsSHA) {
			cur.DiffsBlobSHA256 = newDiffsSHA
			changed = true
		}
		return changed, nil
	})
}

// HydrateTaskScreenFromBlob downloads and gunzips a remote host's persisted terminal screen blob into local
// SQLite task_screens when local task_screens is empty OR when a remote-owned / previously-hydrated task's
// ScreenBlobSHA256 has advanced to a newer blob.
func (s *Scheduler) HydrateTaskScreenFromBlob(ctx context.Context, taskID string) (string, bool) {
	id := strings.TrimSpace(taskID)
	if s == nil || s.store == nil || id == "" {
		return "", false
	}
	downloadFn := s.getBlobDownloadFn()
	if downloadFn == nil {
		return "", false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	t, err := s.store.GetTaskMeta(ctx, id)
	if err != nil || t == nil {
		return "", false
	}
	blobSHA := strings.ToLower(strings.TrimSpace(t.ScreenBlobSHA256))
	dbScr, _ := s.store.GetTaskScreen(ctx, id)
	if blobSHA == "" {
		return dbScr, false
	}
	remoteOwned := s.isOwnedByOtherHost(t.OwnerHostID)
	lastHydrated := s.getHydratedScreenSHA(id)
	if dbScr != "" {
		if lastHydrated == blobSHA {
			return dbScr, false
		}
		if !remoteOwned && lastHydrated == "" {
			return dbScr, false
		}
	}
	if s.isBlobInFailCooldown(blobSHA) {
		return dbScr, false
	}

	ml := s.mediaLockFor("screen_blob:" + id)
	ml.Lock()
	defer ml.Unlock()

	dbScr, _ = s.store.GetTaskScreen(ctx, id)
	lastHydrated = s.getHydratedScreenSHA(id)
	if dbScr != "" {
		if lastHydrated == blobSHA {
			return dbScr, false
		}
		if !remoteOwned && lastHydrated == "" {
			return dbScr, false
		}
	}
	if s.isBlobInFailCooldown(blobSHA) {
		return dbScr, false
	}

	dlCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		dlCtx, cancel = context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
	}
	raw, err := downloadFn(dlCtx, blobSHA)
	if err != nil || len(raw) == 0 {
		s.markBlobFailed(blobSHA)
		return dbScr, false
	}
	if sha256HexBytes(raw) != blobSHA {
		s.markBlobFailed(blobSHA)
		return dbScr, false
	}
	plain, err := gunzipBounded(raw, maxHydratedBlobUncompressedBytes)
	if err != nil || len(plain) == 0 {
		s.markBlobFailed(blobSHA)
		return dbScr, false
	}
	s.clearBlobFailed(blobSHA)
	text := string(plain)
	_ = s.store.SaveTaskScreen(ctx, id, text)
	_ = s.store.IndexTaskScreenFTS(ctx, id)
	s.setHydratedScreenSHA(id, blobSHA)
	return text, true
}

// HydrateTaskStepsFromBlob downloads and gunzips a remote host's persisted execution steps blob into local
// SQLite task_steps when local task_steps is empty OR when a remote-owned / previously-hydrated task's
// StepsBlobSHA256 has advanced to a newer blob.
func (s *Scheduler) HydrateTaskStepsFromBlob(ctx context.Context, taskID string) ([]domain.StepEvent, bool) {
	id := strings.TrimSpace(taskID)
	if s == nil || s.store == nil || id == "" {
		return nil, false
	}
	downloadFn := s.getBlobDownloadFn()
	if downloadFn == nil {
		return nil, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	t, err := s.store.GetTaskMeta(ctx, id)
	if err != nil || t == nil {
		return nil, false
	}
	blobSHA := strings.ToLower(strings.TrimSpace(t.StepsBlobSHA256))
	if blobSHA == "" {
		return nil, false
	}
	remoteOwned := s.isOwnedByOtherHost(t.OwnerHostID)
	lastHydrated := s.getHydratedStepsSHA(id)
	existing, _ := s.store.ListSteps(ctx, id, 1)
	if len(existing) > 0 {
		if lastHydrated == blobSHA {
			return nil, false
		}
		if !remoteOwned && lastHydrated == "" {
			return nil, false
		}
	}
	if s.isBlobInFailCooldown(blobSHA) {
		return nil, false
	}

	ml := s.mediaLockFor("steps_blob:" + id)
	ml.Lock()
	defer ml.Unlock()

	lastHydrated = s.getHydratedStepsSHA(id)
	existing, _ = s.store.ListSteps(ctx, id, 1)
	if len(existing) > 0 {
		if lastHydrated == blobSHA {
			return nil, false
		}
		if !remoteOwned && lastHydrated == "" {
			return nil, false
		}
	}
	if s.isBlobInFailCooldown(blobSHA) {
		return nil, false
	}

	dlCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		dlCtx, cancel = context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
	}
	raw, err := downloadFn(dlCtx, blobSHA)
	if err != nil || len(raw) == 0 {
		s.markBlobFailed(blobSHA)
		return nil, false
	}
	if sha256HexBytes(raw) != blobSHA {
		s.markBlobFailed(blobSHA)
		return nil, false
	}
	plain, err := gunzipBounded(raw, maxHydratedBlobUncompressedBytes)
	if err != nil || len(plain) == 0 {
		s.markBlobFailed(blobSHA)
		return nil, false
	}
	var steps []domain.StepEvent
	if err := json.Unmarshal(plain, &steps); err != nil || len(steps) == 0 {
		s.markBlobFailed(blobSHA)
		return nil, false
	}
	s.clearBlobFailed(blobSHA)
	for i := range steps {
		steps[i].TaskID = id
	}
	if rep, ok := any(s.store).(taskStepsForceSyncReplacer); ok {
		_ = rep.ForceReplaceTaskStepsFromSync(ctx, id, steps)
	} else if rep, ok := any(s.store).(taskStepsSyncReplacer); ok {
		_ = rep.ReplaceTaskStepsFromSync(ctx, id, steps)
	} else {
		for _, st := range steps {
			_, _ = s.store.AppendStep(ctx, st)
		}
	}
	s.setHydratedStepsSHA(id, blobSHA)
	return steps, true
}

// uploadSourceMediaBlobAsync uploads a locally cached SourceMedia file to the encrypted blob store in the
// background and records its SHA-256 on the task via UpdateTaskQuiet so other hosts can hydrate it offline.
func (s *Scheduler) uploadSourceMediaBlobAsync(taskID string, m domain.SourceMedia) {
	id := strings.TrimSpace(taskID)
	localPath := strings.TrimSpace(m.LocalPath)
	if s == nil || s.store == nil || id == "" || localPath == "" || strings.TrimSpace(m.BlobSHA256) != "" {
		return
	}
	uploadFn := s.getBlobUploadFn()
	if uploadFn == nil {
		return
	}
	go func() {
		lockKey := "sm_blob_up:" + id + ":" + firstNonEmpty(m.ID, m.RemoteID, localPath)
		ml := s.mediaLockFor(lockKey)
		ml.Lock()
		defer ml.Unlock()

		st, err := os.Stat(localPath)
		if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > maxSourceMediaUploadBytes {
			return
		}
		data, err := os.ReadFile(localPath)
		if err != nil || len(data) == 0 {
			return
		}
		sha := sha256HexBytes(data)
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		if err := uploadFn(ctx, sha, data); err != nil {
			return
		}
		_, _ = s.store.UpdateTaskQuiet(ctx, id, func(cur *domain.Task) (bool, error) {
			idx := matchSourceMediaIndex(cur.SourceMedia, m.ID, m.RemoteID, m.RemoteURL)
			if idx < 0 {
				return false, nil
			}
			if strings.EqualFold(strings.TrimSpace(cur.SourceMedia[idx].BlobSHA256), sha) {
				return false, nil
			}
			cur.SourceMedia[idx].BlobSHA256 = sha
			if cur.SourceMedia[idx].SizeBytes == 0 {
				cur.SourceMedia[idx].SizeBytes = int64(len(data))
			}
			return true, nil
		})
	}()
}

// hydrateSourceMediaFromBlob downloads a SourceMedia file directly from the encrypted Relay/WebDAV blob store
// into local SourceMediaDir without requiring any online peers or DingTalk/Yunxiao auth on this PC.
func (s *Scheduler) hydrateSourceMediaFromBlob(ctx context.Context, taskID string, m domain.SourceMedia) (domain.SourceMedia, bool) {
	blobSHA := strings.ToLower(strings.TrimSpace(m.BlobSHA256))
	if s == nil || s.workspace == nil || blobSHA == "" {
		return m, false
	}
	downloadFn := s.getBlobDownloadFn()
	if downloadFn == nil {
		return m, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	mediaDir := s.workspace.SourceMediaDir(taskID)
	destPath := chooseSourceMediaFilePath(mediaDir, m.ID, m.Name, m.MimeType, blobSHA)

	// Fast path: already hydrated on disk at canonical destination with matching SHA-256.
	if info, err := os.Stat(destPath); err == nil && info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= maxSourceMediaUploadBytes {
		if existingBytes, rErr := os.ReadFile(destPath); rErr == nil && sha256HexBytes(existingBytes) == blobSHA {
			m.LocalPath = destPath
			m.SizeBytes = int64(len(existingBytes))
			_, _ = s.store.UpdateTaskQuiet(ctx, taskID, func(cur *domain.Task) (bool, error) {
				idx := matchSourceMediaIndex(cur.SourceMedia, m.ID, m.RemoteID, m.RemoteURL)
				if idx < 0 {
					return false, nil
				}
				cur.SourceMedia[idx].LocalPath = destPath
				cur.SourceMedia[idx].SizeBytes = m.SizeBytes
				return true, nil
			})
			return m, true
		}
	}

	if s.isBlobInFailCooldown(blobSHA) {
		return m, false
	}
	dlCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		dlCtx, cancel = context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
	}
	plain, err := downloadFn(dlCtx, blobSHA)
	if err != nil || len(plain) == 0 {
		s.markBlobFailed(blobSHA)
		return m, false
	}
	if sha256HexBytes(plain) != blobSHA {
		s.markBlobFailed(blobSHA)
		return m, false
	}
	s.clearBlobFailed(blobSHA)
	if err := writeBytesAtomically(mediaDir, destPath, plain); err != nil {
		return m, false
	}
	st, err := os.Stat(destPath)
	if err != nil || st.Size() <= 0 {
		return m, false
	}
	m.LocalPath = destPath
	m.SizeBytes = st.Size()
	_, _ = s.store.UpdateTaskQuiet(ctx, taskID, func(cur *domain.Task) (bool, error) {
		idx := matchSourceMediaIndex(cur.SourceMedia, m.ID, m.RemoteID, m.RemoteURL)
		if idx < 0 {
			return false, nil
		}
		cur.SourceMedia[idx].LocalPath = destPath
		cur.SourceMedia[idx].SizeBytes = m.SizeBytes
		return true, nil
	})
	return m, true
}

// SaveCachedSourceMediaBytes persists bytes fetched from an online peer (e.g. legacy peer.previewSourceMedia)
// into local SourceMediaDir, updates SourceMedia.LocalPath quietly, and asynchronously uploads a blob copy
// when missing so future cross-device views work completely offline.
func (s *Scheduler) SaveCachedSourceMediaBytes(ctx context.Context, taskID, mediaID, name, mimeType string, data []byte) (string, error) {
	id := strings.TrimSpace(taskID)
	if s == nil || s.workspace == nil || s.store == nil {
		return "", errors.New("scheduler unavailable")
	}
	if id == "" {
		return "", errors.New("taskId is required")
	}
	if len(data) == 0 {
		return "", errors.New("empty media payload")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sha := sha256HexBytes(data)
	mediaDir := s.workspace.SourceMediaDir(id)
	destPath := chooseSourceMediaFilePath(mediaDir, mediaID, name, mimeType, sha)
	if err := writeBytesAtomically(mediaDir, destPath, data); err != nil {
		return "", err
	}
	var matched domain.SourceMedia
	var found bool
	_, _ = s.store.UpdateTaskQuiet(ctx, id, func(cur *domain.Task) (bool, error) {
		idx := matchSourceMediaIndex(cur.SourceMedia, mediaID, mediaID, mediaID)
		if idx < 0 {
			return false, nil
		}
		cur.SourceMedia[idx].LocalPath = destPath
		cur.SourceMedia[idx].SizeBytes = int64(len(data))
		if strings.TrimSpace(cur.SourceMedia[idx].MimeType) == "" && strings.TrimSpace(mimeType) != "" {
			cur.SourceMedia[idx].MimeType = strings.TrimSpace(mimeType)
		}
		matched = cur.SourceMedia[idx]
		found = true
		return true, nil
	})
	if found && strings.TrimSpace(matched.BlobSHA256) == "" && s.getBlobUploadFn() != nil {
		s.uploadSourceMediaBlobAsync(id, matched)
	}
	return destPath, nil
}
