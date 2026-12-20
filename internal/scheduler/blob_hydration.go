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
	maxSourceMediaUploadBytes        = 32 * 1024 * 1024
	screenBlobPeriodicMinInterval    = 30 * time.Second
	screenBlobPeriodicMinChars       = 256
	screenBlobMaxSteps               = 120
)

type taskStepsSyncReplacer interface {
	ReplaceTaskStepsFromSync(ctx context.Context, taskID string, steps []domain.StepEvent) error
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
	_ = os.Chmod(destPath, 0o644)
	if err := os.Rename(tmpPath, destPath); err != nil {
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
		if gz, gErr := gzipDeterministic([]byte(scr)); gErr == nil && len(gz) > 0 {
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
			if gz, gErr := gzipDeterministic(rawJSON); gErr == nil && len(gz) > 0 {
				sha := sha256HexBytes(gz)
				if sha != strings.ToLower(strings.TrimSpace(t.StepsBlobSHA256)) {
					if uErr := uploadFn(ctx, sha, gz); uErr == nil {
						newStepsSHA = sha
					}
				}
			}
		}
	}

	if newScreenSHA == "" && newStepsSHA == "" {
		return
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
		return changed, nil
	})
}

// HydrateTaskScreenFromBlob downloads and gunzips a remote host's persisted terminal screen blob into local
// SQLite task_screens when local task_screens is empty and Task.ScreenBlobSHA256 is set.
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
	if dbScr, err := s.store.GetTaskScreen(ctx, id); err == nil && dbScr != "" {
		return dbScr, false
	}
	t, err := s.store.GetTaskMeta(ctx, id)
	if err != nil || t == nil {
		return "", false
	}
	blobSHA := strings.ToLower(strings.TrimSpace(t.ScreenBlobSHA256))
	if blobSHA == "" {
		return "", false
	}

	lockVal, _ := s.mediaLocks.LoadOrStore("screen_blob:"+id, &sync.Mutex{})
	ml := lockVal.(*sync.Mutex)
	ml.Lock()
	defer ml.Unlock()

	if dbScr, err := s.store.GetTaskScreen(ctx, id); err == nil && dbScr != "" {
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
		return "", false
	}
	if sha256HexBytes(raw) != blobSHA {
		return "", false
	}
	plain, err := gunzipBounded(raw, maxHydratedBlobUncompressedBytes)
	if err != nil || len(plain) == 0 {
		return "", false
	}
	text := string(plain)
	_ = s.store.SaveTaskScreen(ctx, id, text)
	return text, true
}

// HydrateTaskStepsFromBlob downloads and gunzips a remote host's persisted execution steps blob into local
// SQLite task_steps when local task_steps is empty and Task.StepsBlobSHA256 is set.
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
	if existing, err := s.store.ListSteps(ctx, id, 1); err == nil && len(existing) > 0 {
		return nil, false
	}
	t, err := s.store.GetTaskMeta(ctx, id)
	if err != nil || t == nil {
		return nil, false
	}
	blobSHA := strings.ToLower(strings.TrimSpace(t.StepsBlobSHA256))
	if blobSHA == "" {
		return nil, false
	}

	lockVal, _ := s.mediaLocks.LoadOrStore("steps_blob:"+id, &sync.Mutex{})
	ml := lockVal.(*sync.Mutex)
	ml.Lock()
	defer ml.Unlock()

	if existing, err := s.store.ListSteps(ctx, id, 1); err == nil && len(existing) > 0 {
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
		return nil, false
	}
	if sha256HexBytes(raw) != blobSHA {
		return nil, false
	}
	plain, err := gunzipBounded(raw, maxHydratedBlobUncompressedBytes)
	if err != nil || len(plain) == 0 {
		return nil, false
	}
	var steps []domain.StepEvent
	if err := json.Unmarshal(plain, &steps); err != nil || len(steps) == 0 {
		return nil, false
	}
	for i := range steps {
		steps[i].TaskID = id
	}
	if rep, ok := any(s.store).(taskStepsSyncReplacer); ok {
		_ = rep.ReplaceTaskStepsFromSync(ctx, id, steps)
	} else {
		for _, st := range steps {
			_, _ = s.store.AppendStep(ctx, st)
		}
	}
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
		lockVal, _ := s.mediaLocks.LoadOrStore(lockKey, &sync.Mutex{})
		ml := lockVal.(*sync.Mutex)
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
	if info, err := os.Stat(destPath); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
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

	dlCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		dlCtx, cancel = context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
	}
	plain, err := downloadFn(dlCtx, blobSHA)
	if err != nil || len(plain) == 0 {
		return m, false
	}
	if sha256HexBytes(plain) != blobSHA {
		return m, false
	}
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
