package app

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"starhelm/internal/buildinfo"
	"starhelm/internal/codereview"
	"starhelm/internal/connect"
	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/store"
	synceng "starhelm/internal/sync"
	"starhelm/internal/updater"
)

const (
	// Keep direct inline peer.attachBytes payloads safely below connectproto.MaxHTTPBodyBytes (4 MiB)
	// after double base64 wrapping (dataBase64 + EncryptedHTTPEnvelope.CiphertextB64 ≈ 1.78x).
	maxPeerDirectAttachBytes = 2 * 1024 * 1024
	// Larger attachments (2..20 MiB) are offloaded via Sync Space content-addressed encrypted blobs.
	maxPeerBlobAttachBytes = 20 * 1024 * 1024
)

type remoteScreenPersistEntry struct {
	writeMu     sync.Mutex
	lastSeq     uint64
	lastToken   uint64
	lastHash    [32]byte
	hasHash     bool
	lastIndexed bool
	lastUsedAt  time.Time
}

// remoteTaskOwner describes a remote same-space desktop peer that owns/executes a task.
type remoteTaskOwner struct {
	TaskID      string
	SyncKey     string
	OwnerHostID string
	OwnerName   string
	Task        *domain.Task
}

func (s *Service) currentConnectManager() *connect.Manager {
	s.codeReviewMu.Lock()
	mgr := s.connect
	s.codeReviewMu.Unlock()
	return mgr
}

func (s *Service) currentSelfHostID(ctx context.Context) string {
	s.codeReviewMu.Lock()
	syncEng := s.syncEngine
	connMgr := s.connect
	s.codeReviewMu.Unlock()
	if syncEng != nil {
		if hid := strings.TrimSpace(syncEng.SelfHostID()); hid != "" {
			return hid
		}
	}
	if connMgr != nil {
		if hid := strings.TrimSpace(connMgr.SelfHostID(ctx)); hid != "" {
			return hid
		}
	}
	return ""
}

func (s *Service) currentSelfHostName(ctx context.Context) string {
	s.codeReviewMu.Lock()
	syncEng := s.syncEngine
	connMgr := s.connect
	s.codeReviewMu.Unlock()
	if st := s.currentSyncStatus(ctx); st != nil {
		if hn := strings.TrimSpace(st.HostName); hn != "" {
			return hn
		}
	}
	if syncEng != nil {
		if hn := strings.TrimSpace(syncEng.SelfHostName()); hn != "" {
			return hn
		}
	}
	if connMgr != nil {
		if hn := strings.TrimSpace(connMgr.SelfHostName(ctx)); hn != "" {
			return hn
		}
	}
	if s.store != nil {
		if cfg, err := s.store.LoadSettings(ctx); err == nil {
			if hn := strings.TrimSpace(cfg.EffectiveConnectConfig().HostName); hn != "" {
				return hn
			}
		}
	}
	return ""
}

func fallbackNonEmpty(primary, fallback string) string {
	if strings.TrimSpace(primary) != "" {
		return strings.TrimSpace(primary)
	}
	return strings.TrimSpace(fallback)
}

// resolveTargetHostIdentity resolves a user/MCP-supplied target host identifier (which may be a
// canonical hostId OR a human-readable hostName, case-insensitive) to (canonicalHostID, hostName, isSelf).
func (s *Service) resolveTargetHostIdentity(ctx context.Context, rawTarget string) (hostID, hostName string, isSelf bool) {
	target := strings.TrimSpace(rawTarget)
	if target == "" {
		return "", "", false
	}
	selfHostID := s.currentSelfHostID(ctx)
	selfHostName := s.currentSelfHostName(ctx)
	if (selfHostID != "" && strings.EqualFold(target, selfHostID)) ||
		(selfHostName != "" && strings.EqualFold(target, selfHostName)) {
		return selfHostID, fallbackNonEmpty(selfHostName, selfHostID), true
	}
	if st := s.currentSyncStatus(ctx); st != nil {
		// Pass 1: exact/case-insensitive match by HostID.
		for _, p := range st.Peers {
			hid := strings.TrimSpace(p.HostID)
			if hid != "" && strings.EqualFold(hid, target) {
				if selfHostID != "" && strings.EqualFold(hid, selfHostID) {
					return selfHostID, fallbackNonEmpty(p.HostName, selfHostName), true
				}
				return hid, fallbackNonEmpty(p.HostName, hid), false
			}
		}
		for _, mem := range st.Members {
			hid := strings.TrimSpace(mem.HostID)
			if hid != "" && strings.EqualFold(hid, target) {
				disp := fallbackNonEmpty(mem.CustomName, mem.HostName)
				if selfHostID != "" && strings.EqualFold(hid, selfHostID) {
					return selfHostID, fallbackNonEmpty(disp, selfHostName), true
				}
				return hid, fallbackNonEmpty(disp, hid), false
			}
		}
		// Pass 2: case-insensitive match by custom alias or HostName.
		for aliasHostID, aliasName := range st.MemberAliases {
			hid := strings.TrimSpace(aliasHostID)
			an := strings.TrimSpace(aliasName)
			if hid != "" && an != "" && strings.EqualFold(an, target) {
				if selfHostID != "" && strings.EqualFold(hid, selfHostID) {
					return selfHostID, an, true
				}
				return hid, an, false
			}
		}
		for _, p := range st.Peers {
			hid := strings.TrimSpace(p.HostID)
			hn := strings.TrimSpace(p.HostName)
			if hid != "" && hn != "" && strings.EqualFold(hn, target) {
				if selfHostID != "" && strings.EqualFold(hid, selfHostID) {
					return selfHostID, hn, true
				}
				return hid, hn, false
			}
		}
		for _, mem := range st.Members {
			hid := strings.TrimSpace(mem.HostID)
			cn := strings.TrimSpace(mem.CustomName)
			hn := strings.TrimSpace(mem.HostName)
			if hid != "" && ((cn != "" && strings.EqualFold(cn, target)) || (hn != "" && strings.EqualFold(hn, target))) {
				disp := fallbackNonEmpty(cn, hn)
				if selfHostID != "" && strings.EqualFold(hid, selfHostID) {
					return selfHostID, disp, true
				}
				return hid, disp, false
			}
		}
	}
	if s.store != nil {
		if peers, err := s.store.ListPairedPeersByRole(ctx, connect.PeerRoleDesktopPeer); err == nil {
			for _, p := range peers {
				hid := strings.TrimSpace(p.HostID)
				if hid != "" && strings.EqualFold(hid, target) {
					if selfHostID != "" && strings.EqualFold(hid, selfHostID) {
						return selfHostID, fallbackNonEmpty(p.Name, selfHostName), true
					}
					return hid, fallbackNonEmpty(p.Name, hid), false
				}
			}
			for _, p := range peers {
				hid := strings.TrimSpace(p.HostID)
				hn := strings.TrimSpace(p.Name)
				if hid != "" && hn != "" && strings.EqualFold(hn, target) {
					if selfHostID != "" && strings.EqualFold(hid, selfHostID) {
						return selfHostID, hn, true
					}
					return hid, hn, false
				}
			}
		}
	}
	name := target
	if connMgr := s.currentConnectManager(); connMgr != nil {
		if hn := strings.TrimSpace(connMgr.PeerHostName(ctx, target)); hn != "" {
			name = hn
		}
	}
	return target, name, false
}

// resolveRepoCanonicalIDForPath returns explicitCanonicalID when provided, otherwise resolves the
// canonical repository ID for a local repoPath via local_repo_mappings or git remote detection.
func (s *Service) resolveRepoCanonicalIDForPath(ctx context.Context, explicitCanonicalID, repoPath string) string {
	if cid := strings.TrimSpace(explicitCanonicalID); cid != "" {
		return cid
	}
	rp := strings.TrimSpace(repoPath)
	if rp == "" || rp == "__noncode__" {
		return ""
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
		gCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if cid, _, _, err := synceng.DetectGitRepoIdentity(gCtx, clean); err == nil && strings.TrimSpace(cid) != "" {
			return strings.TrimSpace(cid)
		}
	}
	return ""
}

// resolveLocalRepoPathByCanonicalID resolves a cross-host canonical repo ID to a local directory path.
func (s *Service) resolveLocalRepoPathByCanonicalID(ctx context.Context, canonicalID string) string {
	cid := strings.TrimSpace(canonicalID)
	if cid == "" || s == nil || s.store == nil {
		return ""
	}
	if mappings, err := s.store.ListLocalRepoMappings(ctx); err == nil {
		for _, m := range mappings {
			if strings.EqualFold(strings.TrimSpace(m.RepoCanonicalID), cid) {
				lp := strings.TrimSpace(m.LocalPath)
				if lp != "" {
					if info, err := os.Stat(lp); err == nil && info.IsDir() {
						return filepath.Clean(lp)
					}
				}
			}
		}
	}
	if cfg, err := s.store.LoadSettings(ctx); err == nil {
		for _, r := range cfg.Repos {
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
			detected, _, _, dErr := synceng.DetectGitRepoIdentity(gCtx, clean)
			cancel()
			if dErr == nil && strings.EqualFold(strings.TrimSpace(detected), cid) {
				return clean
			}
		}
	}
	return ""
}

// pushHotOpsToPeer best-effort flushes pending local SyncOps directly to targetHostID
// so freshly created tasks or schedule mutations arrive on the peer before follow-up RPCs.
func (s *Service) pushHotOpsToPeer(ctx context.Context, targetHostID string) {
	if s == nil || s.store == nil || strings.TrimSpace(targetHostID) == "" {
		return
	}
	connMgr := s.currentConnectManager()
	if connMgr == nil {
		return
	}
	pending, err := s.store.ListPendingSyncOps(ctx, 500)
	if err != nil || len(pending) == 0 {
		return
	}
	pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, _ = connMgr.PushHotOpsToPeer(pCtx, targetHostID, pending)
}

// syncSpaceMaintenanceEngine decouples app RPC handlers from sync.Engine space maintenance methods.
type syncSpaceMaintenanceEngine interface {
	GetSpaceUsageBreakdown(ctx context.Context) (map[string]any, error)
	CompactAndGCNow(ctx context.Context) (map[string]any, error)
}

// snapshotCompactor decouples peer.compactSnapshot from sync.Engine.CompactSnapshotOnly.
type snapshotCompactor interface {
	CompactSnapshotOnly(ctx context.Context) (map[string]any, error)
}

func compactSnapshotWithEngine(ctx context.Context, eng any) (map[string]any, error) {
	compactor, ok := eng.(snapshotCompactor)
	if !ok {
		return nil, errors.New("当前同步引擎暂不支持快照压缩")
	}
	report, err := compactor.CompactSnapshotOnly(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]any, len(report)+1)
	for k, v := range report {
		out[k] = v
	}
	out["ok"] = true
	return out, nil
}

// ensureTasksAndAttachmentsSyncedToPeer synchronously flushes pending local sync ops to targetHostID,
// pushes locally staged attachments <= 2MB via peer.attachBytes, uploads > 2MB attachments (up to 20MB)
// and un-uploaded SourceMedia blobs via Sync Space encrypted blob storage, and flushes any stamped
// BlobSHA256 metadata ops before remote dispatch.
func (s *Service) ensureTasksAndAttachmentsSyncedToPeer(ctx context.Context, targetHostID string, taskIDs, syncKeys []string) {
	if s == nil || strings.TrimSpace(targetHostID) == "" {
		return
	}
	s.pushHotOpsToPeer(ctx, targetHostID)
	if s.store == nil || len(taskIDs) == 0 {
		return
	}
	// Keep direct peer.attachBytes pushes safely below connectproto.MaxHTTPBodyBytes (4MB)
	// after double base64 wrapping (dataBase64 + EncryptedHTTPEnvelope.CiphertextB64 ≈ 1.78x).
	// Larger attachments (2MB..20MB) and SourceMedia files are synchronized via Sync Space
	// content-addressed encrypted blobs before Host B runs PrepareWorkspace / preparePromptTaskMedia.
	const maxDirectPushAttachmentBytes = 2 * 1024 * 1024
	const maxBlobSyncBytes = 20 * 1024 * 1024
	const totalAttachmentPushTimeout = 20 * time.Second
	attCtx, attCancel := context.WithTimeout(ctx, totalAttachmentPushTimeout)
	defer attCancel()

	syncEng := s.currentSyncEngine()
	canUploadBlob := syncEng != nil && syncEng.IsEnabled()
	needPostPushOps := false

	seenTask := make(map[string]bool, len(taskIDs))
	for i, rawID := range taskIDs {
		if attCtx.Err() != nil {
			break
		}
		tid := strings.TrimSpace(rawID)
		if tid == "" || seenTask[tid] {
			continue
		}
		seenTask[tid] = true
		sk := ""
		if i < len(syncKeys) {
			sk = strings.TrimSpace(syncKeys[i])
		}
		if sk == "" {
			sk = s.resolveTaskSyncKey(attCtx, tid, nil)
		}

		if atts, err := s.store.ListAttachments(attCtx, tid); err == nil && len(atts) > 0 {
			for _, att := range atts {
				if attCtx.Err() != nil {
					break
				}
				p := strings.TrimSpace(att.StoredPath)
				if p == "" {
					continue
				}
				info, stErr := os.Stat(p)
				if stErr != nil || info.IsDir() || info.Size() <= 0 || info.Size() > maxBlobSyncBytes {
					continue
				}
				if info.Size() <= maxDirectPushAttachmentBytes {
					data, rErr := os.ReadFile(p)
					if rErr != nil || len(data) == 0 || int64(len(data)) > maxDirectPushAttachmentBytes {
						continue
					}
					blobSHA := strings.TrimSpace(att.BlobSHA256)
					if blobSHA == "" {
						sum := sha256.Sum256(data)
						blobSHA = hex.EncodeToString(sum[:])
					}
					_, callErr := s.callRemoteOwnerAction(attCtx, targetHostID, "peer.attachBytes", map[string]any{
						"taskId":     tid,
						"syncKey":    sk,
						"name":       att.Name,
						"mimeType":   att.MimeType,
						"dataBase64": base64.StdEncoding.EncodeToString(data),
						"blobSha256": blobSHA,
						"deliverNow": false,
					}, totalAttachmentPushTimeout)
					if callErr != nil {
						// Abort remaining attachment pushes to this peer only on genuine timeout/unreachable
						// transport errors (never abort small follow-up attachments on a per-file 4xx rejection).
						if attCtx.Err() != nil || isPeerUnreachable(callErr) || errors.Is(callErr, context.DeadlineExceeded) || errors.Is(callErr, context.Canceled) {
							return
						}
					}
					continue
				}
				// > 2MB (up to 20MB): synchronously upload encrypted blob so Host B's EnsureAttachmentAvailable finds it immediately.
				if !canUploadBlob {
					continue
				}
				data, rErr := os.ReadFile(p)
				if rErr != nil || len(data) == 0 || int64(len(data)) > maxBlobSyncBytes {
					continue
				}
				sum := sha256.Sum256(data)
				computedSHA := hex.EncodeToString(sum[:])
				if uErr := syncEng.UploadBlob(attCtx, computedSHA, data); uErr == nil {
					if !strings.EqualFold(strings.TrimSpace(att.BlobSHA256), computedSHA) {
						att.BlobSHA256 = computedSHA
						if att.SizeBytes <= 0 {
							att.SizeBytes = int64(len(data))
						}
						if sErr := s.store.SaveAttachment(attCtx, att); sErr == nil {
							needPostPushOps = true
						}
					}
				}
			}
		}

		// Ensure local SourceMedia files (<= 20MB) have their encrypted blobs uploaded & BlobSHA256 stamped
		// so Host B's preparePromptTaskMedia -> hydrateSourceMediaFromBlob materializes them reliably.
		if canUploadBlob && attCtx.Err() == nil {
			if tk, tErr := s.store.GetTaskMeta(attCtx, tid); tErr == nil && tk != nil && len(tk.SourceMedia) > 0 {
				stampedByIdx := make(map[int]string)
				for idx, sm := range tk.SourceMedia {
					if attCtx.Err() != nil {
						break
					}
					lp := strings.TrimSpace(sm.LocalPath)
					if lp == "" {
						continue
					}
					info, stErr := os.Stat(lp)
					if stErr != nil || info.IsDir() || info.Size() <= 0 || info.Size() > maxBlobSyncBytes {
						continue
					}
					data, rErr := os.ReadFile(lp)
					if rErr != nil || len(data) == 0 || int64(len(data)) > maxBlobSyncBytes {
						continue
					}
					sum := sha256.Sum256(data)
					computedSHA := hex.EncodeToString(sum[:])
					if uErr := syncEng.UploadBlob(attCtx, computedSHA, data); uErr == nil {
						if !strings.EqualFold(strings.TrimSpace(sm.BlobSHA256), computedSHA) {
							stampedByIdx[idx] = computedSHA
						}
					}
				}
				if len(stampedByIdx) > 0 {
					_, uErr := s.store.UpdateTaskQuiet(attCtx, tid, func(cur *domain.Task) (bool, error) {
						changed := false
						for idx, sha := range stampedByIdx {
							if idx >= 0 && idx < len(cur.SourceMedia) {
								if !strings.EqualFold(strings.TrimSpace(cur.SourceMedia[idx].BlobSHA256), sha) {
									cur.SourceMedia[idx].BlobSHA256 = sha
									changed = true
								}
							}
						}
						return changed, nil
					})
					if uErr == nil {
						needPostPushOps = true
					}
				}
			}
		}
	}
	if needPostPushOps {
		s.pushHotOpsToPeer(attCtx, targetHostID)
	}
}

var inlineLocalPathRe = regexp.MustCompile(
	`"((?:[A-Za-z]:[\\/]|/(?:Users|home|tmp|var|opt|private|Volumes|mnt|root)/)[^"\r\n]+)"` +
		`|'((?:[A-Za-z]:[\\/]|/(?:Users|home|tmp|var|opt|private|Volumes|mnt|root)/)[^'\r\n]+)'` +
		"|" + "`((?:[A-Za-z]:[\\\\/]|/(?:Users|home|tmp|var|opt|private|Volumes|mnt|root)/)[^`\\r\\n]+)`" +
		`|([A-Za-z]:[\\/][^\s"'` + "`" + `<>\r\n|*?，。；：！？（）【】「」『』、]+)` +
		`|(/(?:Users|home|tmp|var|opt|private|Volumes|mnt|root)/[^\s"'` + "`" + `<>\r\n|*?，。；：！？（）【】「」『』、]+)`,
)

type inlinePathCandidate struct {
	fullStart int
	fullEnd   int
	pathStart int
	pathEnd   int
	rawPath   string
	quoted    bool
}

var inlineURLSpanRe = regexp.MustCompile(`(?i)\b(?:https?|file)://[^\s"'` + "`" + `<>\r\n，。；：！？（）【】「」『』、]+`)

func isWithinSpans(spans [][]int, start int) bool {
	for _, sp := range spans {
		if len(sp) >= 2 && start >= sp[0] && start < sp[1] {
			return true
		}
	}
	return false
}

func extractInlineLocalFileCandidates(text string) []inlinePathCandidate {
	matches := inlineLocalPathRe.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return nil
	}
	var urlSpans [][]int
	if strings.Contains(text, "://") {
		urlSpans = inlineURLSpanRe.FindAllStringIndex(text, -1)
	}
	out := make([]inlinePathCandidate, 0, len(matches))
	for _, m := range matches {
		if len(m) < 12 {
			continue
		}
		var (
			pStart, pEnd int
			quoted       bool
			isPosix      bool
			isWindows    bool
		)
		switch {
		case m[2] >= 0 && m[3] >= 0:
			pStart, pEnd, quoted = m[2], m[3], true
		case m[4] >= 0 && m[5] >= 0:
			pStart, pEnd, quoted = m[4], m[5], true
		case m[6] >= 0 && m[7] >= 0:
			pStart, pEnd, quoted = m[6], m[7], true
		case m[8] >= 0 && m[9] >= 0:
			pStart, pEnd, isWindows = m[8], m[9], true
		case m[10] >= 0 && m[11] >= 0:
			pStart, pEnd, isPosix = m[10], m[11], true
		default:
			continue
		}
		if !quoted {
			if len(urlSpans) > 0 && isWithinSpans(urlSpans, m[0]) {
				continue
			}
			if isWindows && m[0] > 0 {
				prev := text[m[0]-1]
				if (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9') || prev == '_' || prev == '/' || prev == '\\' || prev == ':' {
					continue
				}
			}
			if isPosix && m[0] > 0 {
				prev := text[m[0]-1]
				if (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9') || prev == '_' || prev == '/' || prev == '.' || prev == '-' {
					continue
				}
				if m[0] >= 2 && text[m[0]-2:m[0]] == ":/" {
					continue
				}
			}
		}
		out = append(out, inlinePathCandidate{
			fullStart: m[0],
			fullEnd:   m[1],
			pathStart: pStart,
			pathEnd:   pEnd,
			rawPath:   text[pStart:pEnd],
			quoted:    quoted,
		})
	}
	return out
}

func resolveBestEffortRealPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	cleaned := filepath.Clean(p)
	if abs, err := filepath.Abs(cleaned); err == nil {
		cleaned = abs
	}
	if realPath, err := filepath.EvalSymlinks(cleaned); err == nil && strings.TrimSpace(realPath) != "" {
		if absReal, aErr := filepath.Abs(filepath.Clean(realPath)); aErr == nil {
			return absReal
		}
		return filepath.Clean(realPath)
	}
	return cleaned
}

func resolveExistingInlineCandidateFile(cand inlinePathCandidate) (absPath string, info os.FileInfo, pathEnd int, fullEnd int, ok bool) {
	raw := cand.rawPath
	pEnd := cand.pathEnd
	fEnd := cand.fullEnd
	const trimPunct = ".,;:!?)]}"
	for attempt := 0; attempt < 6; attempt++ {
		trimmed := strings.TrimSpace(raw)
		if trimmed != "" && !isUNCPath(trimmed) {
			cleaned := filepath.Clean(trimmed)
			if fi, err := os.Stat(cleaned); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
				if abs, aErr := filepath.Abs(cleaned); aErr == nil && !isUNCPath(abs) {
					if realPath, rErr := filepath.EvalSymlinks(abs); rErr == nil && isUNCPath(strings.TrimSpace(realPath)) {
						return "", nil, 0, 0, false
					}
					return abs, fi, pEnd, fEnd, true
				}
			}
		}
		if cand.quoted || len(raw) <= 3 {
			break
		}
		last := raw[len(raw)-1]
		if !strings.ContainsRune(trimPunct, rune(last)) {
			break
		}
		raw = raw[:len(raw)-1]
		pEnd--
		fEnd--
	}
	return "", nil, 0, 0, false
}

func isPathInsideDir(filePath, dirPath string) bool {
	dirPath = strings.TrimSpace(dirPath)
	if dirPath == "" || dirPath == "__noncode__" {
		return false
	}
	absDir := resolveBestEffortRealPath(dirPath)
	absFile := resolveBestEffortRealPath(filePath)
	if absDir == "" || absFile == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		d := strings.TrimRight(strings.ToLower(filepath.ToSlash(absDir)), "/")
		f := strings.ToLower(filepath.ToSlash(absFile))
		if d == "" {
			return false
		}
		return f == d || strings.HasPrefix(f, d+"/")
	}
	rel, err := filepath.Rel(absDir, absFile)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func hasGitDirSegment(filePath string) bool {
	slashed := strings.ToLower(filepath.ToSlash(filepath.Clean(filePath)))
	return strings.Contains(slashed, "/.git/") || strings.HasSuffix(slashed, "/.git")
}

func isInsideGitDir(filePath string) bool {
	if hasGitDirSegment(filePath) {
		return true
	}
	if resolved := resolveBestEffortRealPath(filePath); resolved != "" && resolved != filePath {
		return hasGitDirSegment(resolved)
	}
	return false
}

func hasBlockedSystemExecutableExt(filePath string) bool {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(filePath))) {
	case ".exe", ".dll", ".sys":
		return true
	default:
		return false
	}
}

func isInlineBlockedSystemExecutable(filePath string) bool {
	if hasBlockedSystemExecutableExt(filePath) {
		return true
	}
	if resolved := resolveBestEffortRealPath(filePath); resolved != "" && resolved != filePath {
		return hasBlockedSystemExecutableExt(resolved)
	}
	return false
}

func extractStoredPathFromPeerAttachResp(data any) string {
	mp, ok := data.(map[string]any)
	if !ok || mp == nil {
		return ""
	}
	if sp, ok := mp["storedPath"].(string); ok && strings.TrimSpace(sp) != "" {
		return strings.TrimSpace(sp)
	}
	switch att := mp["attachment"].(type) {
	case map[string]any:
		if sp, ok := att["storedPath"].(string); ok && strings.TrimSpace(sp) != "" {
			return strings.TrimSpace(sp)
		}
	case domain.Attachment:
		if strings.TrimSpace(att.StoredPath) != "" {
			return strings.TrimSpace(att.StoredPath)
		}
	case *domain.Attachment:
		if att != nil && strings.TrimSpace(att.StoredPath) != "" {
			return strings.TrimSpace(att.StoredPath)
		}
	}
	return ""
}

func (s *Service) resolveLocalRepoPathForInlineRewrite(ctx context.Context, explicitRepoPath, explicitCanonicalID, taskID string) string {
	rp := strings.TrimSpace(explicitRepoPath)
	if rp == "__noncode__" {
		return ""
	}
	if rp != "" {
		return rp
	}
	cid := strings.TrimSpace(explicitCanonicalID)
	var tk *domain.Task
	if s != nil && s.store != nil && strings.TrimSpace(taskID) != "" {
		if loaded, err := s.store.GetTaskMeta(ctx, taskID); err == nil && loaded != nil {
			tk = loaded
			trp := strings.TrimSpace(tk.RepoPath)
			if trp == "__noncode__" {
				return ""
			}
			if trp != "" {
				return trp
			}
			if cid == "" && tk.ScheduledDispatch != nil {
				cid = strings.TrimSpace(tk.ScheduledDispatch.RepoCanonicalID)
			}
			if cid == "" {
				sk := s.resolveTaskSyncKey(ctx, taskID, tk)
				if sk != "" {
					if runs, rErr := s.store.ListTaskRunsBySyncKey(ctx, sk); rErr == nil {
						for _, run := range runs {
							if rcid := strings.TrimSpace(run.RepoCanonicalID); rcid != "" {
								cid = rcid
								break
							}
						}
					}
				}
			}
		}
	}
	if s != nil && s.store != nil {
		if mappings, mErr := s.store.ListLocalRepoMappings(ctx); mErr == nil {
			if cid != "" {
				for _, mp := range mappings {
					if strings.EqualFold(strings.TrimSpace(mp.RepoCanonicalID), cid) && strings.TrimSpace(mp.LocalPath) != "" {
						return strings.TrimSpace(mp.LocalPath)
					}
				}
			}
			if tk != nil {
				label := strings.TrimSpace(tk.RepoLabel)
				if label != "" {
					matched := ""
					matchCount := 0
					for _, mp := range mappings {
						if strings.EqualFold(strings.TrimSpace(mp.RepoName), label) && strings.TrimSpace(mp.LocalPath) != "" {
							matched = strings.TrimSpace(mp.LocalPath)
							matchCount++
						}
					}
					if matchCount == 1 {
						return matched
					}
				}
			}
		}
	}
	return ""
}

// stageInlinePromptPathsForRemotePeer scans text for Host A local file paths outside localRepoPath,
// transfers valid files (<= 2MB via peer.attachBytes; > 2MB up to 20MB via Sync Space encrypted blobs),
// and rewrites the prompt text so Host B's agent receives valid Host B paths or synced attachment hints.
func (s *Service) stageInlinePromptPathsForRemotePeer(
	ctx context.Context,
	targetHostID, primaryTaskID, primarySyncKey, text, localRepoPath string,
) (rewrittenText string, transferred int) {
	if s == nil || strings.TrimSpace(targetHostID) == "" || strings.TrimSpace(text) == "" {
		return text, 0
	}
	candidates := extractInlineLocalFileCandidates(text)
	if len(candidates) == 0 {
		return text, 0
	}

	const maxInlineFilesPerDispatch = 12
	const maxDirectPushAttachmentBytes = 2 * 1024 * 1024
	const maxBlobSyncBytes = 20 * 1024 * 1024
	const inlineTransferTimeout = 25 * time.Second

	opCtx, opCancel := context.WithTimeout(ctx, inlineTransferTimeout)
	defer opCancel()

	primaryTaskID = strings.TrimSpace(primaryTaskID)
	primarySyncKey = strings.TrimSpace(primarySyncKey)
	if primarySyncKey == "" && primaryTaskID != "" {
		primarySyncKey = s.resolveTaskSyncKey(opCtx, primaryTaskID, nil)
	}

	type transferResult struct {
		ok         bool
		storedPath string
		hintName   string
	}
	type textEdit struct {
		start       int
		end         int
		replacement string
	}

	cache := make(map[string]transferResult)
	uniqueProcessed := 0
	var edits []textEdit
	needPushHotOps := false
	syncEng := s.currentSyncEngine()
	canUploadBlob := syncEng != nil && syncEng.IsEnabled()

	for _, cand := range candidates {
		if opCtx.Err() != nil {
			break
		}
		absPath, info, pEnd, fEnd, ok := resolveExistingInlineCandidateFile(cand)
		if !ok || info == nil || info.Size() <= 0 || info.Size() > maxBlobSyncBytes {
			continue
		}
		if isPathInsideDir(absPath, localRepoPath) || isInsideGitDir(absPath) || isInlineBlockedSystemExecutable(absPath) {
			continue
		}
		cacheKey := resolveBestEffortRealPath(absPath)
		if cacheKey == "" {
			cacheKey = absPath
		}
		if runtime.GOOS == "windows" {
			cacheKey = strings.ToLower(cacheKey)
		}
		res, seen := cache[cacheKey]
		if !seen {
			if uniqueProcessed >= maxInlineFilesPerDispatch {
				continue
			}
			uniqueProcessed++
			data, rErr := os.ReadFile(absPath)
			if rErr != nil || len(data) == 0 || int64(len(data)) > maxBlobSyncBytes {
				cache[cacheKey] = transferResult{}
				continue
			}
			sum := sha256.Sum256(data)
			blobSHA := hex.EncodeToString(sum[:])
			name := filepath.Base(absPath)
			mt := mime.TypeByExtension(strings.ToLower(filepath.Ext(absPath)))
			if mt == "" {
				mt = "application/octet-stream"
			}

			if int64(len(data)) <= maxDirectPushAttachmentBytes {
				resp, callErr := s.callRemoteOwnerAction(opCtx, targetHostID, "peer.attachBytes", map[string]any{
					"taskId":     primaryTaskID,
					"syncKey":    primarySyncKey,
					"name":       name,
					"mimeType":   mt,
					"dataBase64": base64.StdEncoding.EncodeToString(data),
					"blobSha256": blobSHA,
					"deliverNow": false,
				}, inlineTransferTimeout)
				if callErr != nil {
					cache[cacheKey] = transferResult{}
					if opCtx.Err() != nil || isPeerUnreachable(callErr) || errors.Is(callErr, context.DeadlineExceeded) || errors.Is(callErr, context.Canceled) {
						break
					}
					continue
				}
				if resp.OK {
					sp := extractStoredPathFromPeerAttachResp(resp.Data)
					if sp != "" {
						res = transferResult{ok: true, storedPath: sp}
					} else {
						res = transferResult{ok: true, hintName: name}
					}
					transferred++
				}
			} else if canUploadBlob {
				if uErr := syncEng.UploadBlob(opCtx, blobSHA, data); uErr == nil {
					if primaryTaskID != "" && s.store != nil {
						alreadyHas := false
						if existing, lErr := s.store.ListAttachments(opCtx, primaryTaskID); lErr == nil {
							for _, ex := range existing {
								if strings.EqualFold(strings.TrimSpace(ex.BlobSHA256), blobSHA) {
									alreadyHas = true
									break
								}
							}
						}
						if !alreadyHas {
							if s.sched != nil {
								att, aErr := s.sched.AttachFileWithMode(opCtx, primaryTaskID, absPath, false)
								if aErr == nil && !strings.EqualFold(strings.TrimSpace(att.BlobSHA256), blobSHA) && s.store != nil {
									att.BlobSHA256 = blobSHA
									_ = s.store.SaveAttachment(opCtx, att)
								}
							} else {
								_ = s.store.SaveAttachment(opCtx, domain.Attachment{
									ID:         "att_" + blobSHA[:12],
									TaskID:     primaryTaskID,
									Name:       name,
									StoredPath: absPath,
									SizeBytes:  int64(len(data)),
									MimeType:   mt,
									BlobSHA256: blobSHA,
									CreatedAt:  time.Now().UTC(),
								})
							}
						}
						needPushHotOps = true
					}
					res = transferResult{ok: true, hintName: name}
					transferred++
				}
			}
			cache[cacheKey] = res
		}
		if !res.ok {
			continue
		}
		if res.storedPath != "" {
			rep := res.storedPath
			if !cand.quoted && strings.ContainsAny(rep, " \t") {
				rep = `"` + rep + `"`
			}
			edits = append(edits, textEdit{
				start:       cand.pathStart,
				end:         pEnd,
				replacement: rep,
			})
		} else if res.hintName != "" {
			edits = append(edits, textEdit{
				start:       fEnd,
				end:         fEnd,
				replacement: fmt.Sprintf(" (已跨端同步为附件: %s)", res.hintName),
			})
		}
	}

	if needPushHotOps {
		s.pushHotOpsToPeer(opCtx, targetHostID)
	}
	if len(edits) == 0 {
		return text, transferred
	}
	sort.Slice(edits, func(i, j int) bool {
		return edits[i].start > edits[j].start
	})
	out := text
	for _, ed := range edits {
		if ed.start < 0 || ed.end > len(out) || ed.start > ed.end {
			continue
		}
		out = out[:ed.start] + ed.replacement + out[ed.end:]
	}
	return out, transferred
}

// stageDispatchInlinePromptPathsForRemotePeer rewrites inline local paths inside req.ExtraNotes
// (and, when not replacing notes, inside stored task ExtraNotes) before building a remote dispatch payload.
func (s *Service) stageDispatchInlinePromptPathsForRemotePeer(
	ctx context.Context,
	req *domain.DispatchRequest,
	targetHostID string,
	taskIDs, syncKeys []string,
) {
	if s == nil || req == nil || strings.TrimSpace(targetHostID) == "" {
		return
	}
	primaryTID := ""
	primarySK := ""
	if len(taskIDs) > 0 {
		primaryTID = strings.TrimSpace(taskIDs[0])
	}
	if len(syncKeys) > 0 {
		primarySK = strings.TrimSpace(syncKeys[0])
	}
	localRepo := s.resolveLocalRepoPathForInlineRewrite(ctx, req.RepoPath, req.RepoCanonicalID, primaryTID)
	if strings.TrimSpace(req.ExtraNotes) != "" {
		if rewritten, n := s.stageInlinePromptPathsForRemotePeer(ctx, targetHostID, primaryTID, primarySK, req.ExtraNotes, localRepo); n > 0 {
			req.ExtraNotes = rewritten
		}
	}
	if !req.ReplaceExtraNotes && s.store != nil {
		seen := make(map[string]bool, len(taskIDs))
		needPushRewrittenNotes := false
		var batchMergeNotes []string
		for i, rawID := range taskIDs {
			tid := strings.TrimSpace(rawID)
			if tid == "" || seen[tid] {
				continue
			}
			seen[tid] = true
			tk, err := s.store.GetTaskMeta(ctx, tid)
			if err != nil || tk == nil || strings.TrimSpace(tk.ExtraNotes) == "" {
				continue
			}
			sk := ""
			if i < len(syncKeys) {
				sk = strings.TrimSpace(syncKeys[i])
			}
			taskRepo := s.resolveLocalRepoPathForInlineRewrite(ctx, req.RepoPath, req.RepoCanonicalID, tid)
			rewritten, n := s.stageInlinePromptPathsForRemotePeer(ctx, targetHostID, tid, sk, tk.ExtraNotes, taskRepo)
			if n > 0 && rewritten != tk.ExtraNotes {
				if len(taskIDs) == 1 {
					curReqNotes := strings.TrimSpace(req.ExtraNotes)
					if curReqNotes == "" {
						req.ExtraNotes = rewritten
						req.ReplaceExtraNotes = true
					} else if curReqNotes != strings.TrimSpace(rewritten) {
						req.ExtraNotes = strings.TrimSpace(rewritten) + "\n" + curReqNotes
						req.ReplaceExtraNotes = true
					}
				} else {
					origNotes := tk.ExtraNotes
					notesUpdated := false
					if _, uErr := s.store.UpdateTask(ctx, tid, func(cur *domain.Task) (bool, error) {
						if cur == nil || cur.ExtraNotes == rewritten || cur.ExtraNotes != origNotes {
							return false, nil
						}
						cur.ExtraNotes = rewritten
						notesUpdated = true
						return true, nil
					}); uErr == nil && notesUpdated {
						needPushRewrittenNotes = true
					}
					if strings.EqualFold(strings.TrimSpace(req.Strategy), "merge") {
						batchMergeNotes = append(batchMergeNotes, strings.TrimSpace(rewritten))
					}
				}
			}
		}
		if len(batchMergeNotes) > 0 {
			joined := strings.Join(batchMergeNotes, "\n")
			curReqNotes := strings.TrimSpace(req.ExtraNotes)
			if curReqNotes == "" {
				req.ExtraNotes = joined
			} else if !strings.Contains(curReqNotes, joined) {
				req.ExtraNotes = joined + "\n" + curReqNotes
			}
		}
		if needPushRewrittenNotes {
			s.pushHotOpsToPeer(ctx, targetHostID)
		}
	}
}

func decodeAttachmentBase64(raw string) ([]byte, error) {
	clean := strings.TrimSpace(raw)
	if idx := strings.Index(clean, ";base64,"); idx >= 0 {
		clean = clean[idx+len(";base64,"):]
	} else if idx := strings.Index(clean, ","); idx >= 0 && strings.HasPrefix(strings.ToLower(clean[:idx]), "data:") {
		clean = clean[idx+1:]
	}
	clean = strings.TrimSpace(clean)
	if clean == "" {
		return nil, nil
	}
	b, err := base64.StdEncoding.DecodeString(clean)
	if err != nil {
		b, err = base64.RawStdEncoding.DecodeString(clean)
	}
	return b, err
}

func isValidSHA256Hex(s string) bool {
	if len(s) != 64 {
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

func (s *Service) downloadVerifiedAttachmentBlob(ctx context.Context, blobSHA string, expectedSize int64) ([]byte, error) {
	cleanSHA := strings.ToLower(strings.TrimSpace(blobSHA))
	if !isValidSHA256Hex(cleanSHA) {
		return nil, errors.New("附件 blobSha256 格式无效")
	}
	if expectedSize > maxPeerBlobAttachBytes {
		return nil, fmt.Errorf("附件大小超过跨机传输 20MB 上限（%.1f MB）", float64(expectedSize)/(1024*1024))
	}
	syncEng := s.currentSyncEngine()
	if syncEng == nil || !syncEng.IsEnabled() {
		return nil, errors.New("同步空间未启用，无法下载跨机中转大附件")
	}
	dlCtx, dlCancel := context.WithTimeout(ctx, 30*time.Second)
	defer dlCancel()
	data, err := syncEng.DownloadBlob(dlCtx, cleanSHA)
	if err != nil {
		return nil, fmt.Errorf("从同步空间下载附件失败：%w", err)
	}
	if len(data) == 0 {
		return nil, errors.New("从同步空间下载的附件内容为空")
	}
	if int64(len(data)) > maxPeerBlobAttachBytes {
		return nil, fmt.Errorf("从同步空间下载的附件超过 20MB 上限（当前 %.1f MB）", float64(len(data))/(1024*1024))
	}
	if expectedSize > 0 && int64(len(data)) != expectedSize {
		return nil, fmt.Errorf("附件大小校验失败：期望 %d 字节，实际 %d 字节", expectedSize, len(data))
	}
	sum := sha256.Sum256(data)
	gotSHA := hex.EncodeToString(sum[:])
	if !strings.EqualFold(gotSHA, cleanSHA) {
		return nil, fmt.Errorf("附件 SHA-256 校验失败：期望 %s，实际 %s", cleanSHA, gotSHA)
	}
	return data, nil
}

// dedupeOrMaterializeLocalAttachment checks whether taskID already has a matching attachment
// (by non-empty BlobSHA256 or Name+SizeBytes) so peer.attachBytes / attachBytes never creates duplicates.
// If the DB record exists from CRDT sync but its local file is missing, it materializes the bytes onto disk.
func (s *Service) dedupeOrMaterializeLocalAttachment(
	ctx context.Context,
	taskID, name, mimeType, dataBase64, blobSHA string,
	deliverNow bool,
) (domain.Attachment, bool, error) {
	var decoded []byte
	if strings.TrimSpace(dataBase64) != "" {
		if b, dErr := decodeAttachmentBase64(dataBase64); dErr == nil {
			decoded = b
		}
	}
	return s.dedupeOrMaterializeLocalAttachmentBytes(ctx, taskID, name, mimeType, decoded, blobSHA, deliverNow)
}

func (s *Service) dedupeOrMaterializeLocalAttachmentBytes(
	ctx context.Context,
	taskID, name, mimeType string,
	decoded []byte,
	blobSHA string,
	deliverNow bool,
) (domain.Attachment, bool, error) {
	if s == nil || s.store == nil || deliverNow || strings.TrimSpace(taskID) == "" {
		return domain.Attachment{}, false, nil
	}
	existing, err := s.store.ListAttachments(ctx, taskID)
	if err != nil || len(existing) == 0 {
		return domain.Attachment{}, false, nil
	}
	rawSize := int64(len(decoded))
	reqSHA := strings.ToLower(strings.TrimSpace(blobSHA))
	if reqSHA == "" && len(decoded) > 0 {
		sum := sha256.Sum256(decoded)
		reqSHA = hex.EncodeToString(sum[:])
	}
	cleanName := strings.TrimSpace(name)
	for _, ex := range existing {
		exSHA := strings.TrimSpace(ex.BlobSHA256)
		shaMatch := reqSHA != "" && exSHA != "" && strings.EqualFold(exSHA, reqSHA)
		nameSizeMatch := (reqSHA == "" || exSHA == "") && cleanName != "" && strings.EqualFold(strings.TrimSpace(ex.Name), cleanName) && rawSize > 0 && ex.SizeBytes == rawSize
		if !shaMatch && !nameSizeMatch {
			continue
		}
		if p := strings.TrimSpace(ex.StoredPath); p != "" {
			if info, stErr := os.Stat(p); stErr == nil && info.Mode().IsRegular() && info.Size() > 0 {
				return ex, true, nil
			}
		}
		if len(decoded) > 0 && s.sched != nil {
			mat, mErr := s.sched.MaterializeAttachmentBytes(ctx, ex, decoded)
			if mErr != nil {
				return domain.Attachment{}, false, mErr
			}
			return mat, true, nil
		}
		if len(decoded) == 0 {
			// Local file is missing and caller hasn't supplied bytes yet (e.g. blobSha256-only request);
			// return false so caller downloads & verifies the blob first.
			return domain.Attachment{}, false, nil
		}
		return ex, true, nil
	}
	return domain.Attachment{}, false, nil
}

// mirrorRemoteMergedBatchLocally saves a remote peer's newly merged batch task into this host's store
// under OriginRemoteSync (clearing remote machine-specific paths/sessions and remapping subtasks to local IDs)
// and quietly archives this host's merged source tasks so the UI reflects the batch immediately.
func (s *Service) mirrorRemoteMergedBatchLocally(
	ctx context.Context,
	rawTask any,
	localTaskIDs, syncKeys []string,
	targetHostID, targetHostName string,
) (*domain.Task, bool) {
	if s == nil || s.store == nil || rawTask == nil || strings.TrimSpace(targetHostID) == "" {
		return nil, false
	}
	var batch domain.Task
	switch v := rawTask.(type) {
	case *domain.Task:
		if v == nil {
			return nil, false
		}
		batch = *v
	case domain.Task:
		batch = v
	default:
		b, err := json.Marshal(rawTask)
		if err != nil {
			return nil, false
		}
		if err := json.Unmarshal(b, &batch); err != nil {
			return nil, false
		}
	}
	batch.ID = strings.TrimSpace(batch.ID)
	if batch.ID == "" {
		return nil, false
	}
	if sk := strings.TrimSpace(batch.SyncKey); sk != "" {
		if existingID, err := s.store.ResolveTaskIDBySyncKey(ctx, sk); err == nil && strings.TrimSpace(existingID) != "" {
			batch.ID = strings.TrimSpace(existingID)
		}
	}
	// Strip remote machine-specific execution paths and session identifiers.
	batch.RepoPath = ""
	batch.WorkspacePath = ""
	batch.SessionID = ""
	batch.ActiveRunID = ""
	batch.OrcaSessionID = ""
	batch.OrcaPaneKey = ""
	batch.OwnerHostID = targetHostID
	batch.OwnerHostName = fallbackNonEmpty(targetHostName, targetHostID)
	batch.TargetHostID = targetHostID
	if batch.Source == "" {
		batch.Source = domain.SourceLocal
	}
	now := time.Now().UTC()
	if batch.CreatedAt.IsZero() {
		batch.CreatedAt = now
	}
	if batch.UpdatedAt.IsZero() {
		batch.UpdatedAt = now
	}

	// Build lookup tables for remapping remote subtask IDs to local task IDs.
	localSet := make(map[string]bool, len(localTaskIDs))
	localTitles := make(map[string]string, len(localTaskIDs))
	cleanLocalIDs := make([]string, 0, len(localTaskIDs))
	for _, rawID := range localTaskIDs {
		tid := strings.TrimSpace(rawID)
		if tid == "" || localSet[tid] {
			continue
		}
		localSet[tid] = true
		cleanLocalIDs = append(cleanLocalIDs, tid)
		if meta, err := s.store.GetTaskMeta(ctx, tid); err == nil && meta != nil {
			localTitles[tid] = strings.TrimSpace(meta.Title)
		}
	}
	usedLocal := make(map[string]bool, len(cleanLocalIDs))
	for i := range batch.Subtasks {
		subID := strings.TrimSpace(batch.Subtasks[i].TaskID)
		if localSet[subID] {
			usedLocal[subID] = true
			continue
		}
		if subID != "" {
			if resolved, err := s.store.ResolveTaskIDBySyncKey(ctx, subID); err == nil && strings.TrimSpace(resolved) != "" {
				batch.Subtasks[i].TaskID = strings.TrimSpace(resolved)
				usedLocal[batch.Subtasks[i].TaskID] = true
				continue
			}
		}
		if i < len(syncKeys) && strings.TrimSpace(syncKeys[i]) != "" {
			if resolved, err := s.store.ResolveTaskIDBySyncKey(ctx, strings.TrimSpace(syncKeys[i])); err == nil && strings.TrimSpace(resolved) != "" && !usedLocal[strings.TrimSpace(resolved)] {
				batch.Subtasks[i].TaskID = strings.TrimSpace(resolved)
				usedLocal[batch.Subtasks[i].TaskID] = true
				continue
			}
		}
		subTitle := strings.TrimSpace(batch.Subtasks[i].Title)
		matched := false
		if subTitle != "" {
			for _, lid := range cleanLocalIDs {
				if !usedLocal[lid] && localTitles[lid] == subTitle {
					batch.Subtasks[i].TaskID = lid
					usedLocal[lid] = true
					matched = true
					break
				}
			}
		}
		if !matched && i < len(cleanLocalIDs) && !usedLocal[cleanLocalIDs[i]] {
			batch.Subtasks[i].TaskID = cleanLocalIDs[i]
			usedLocal[cleanLocalIDs[i]] = true
		}
	}

	rCtx := store.WithWriteOrigin(ctx, store.OriginRemoteSync)
	if err := s.store.SaveTask(rCtx, batch); err != nil {
		return nil, false
	}
	for _, tid := range cleanLocalIDs {
		if tid == batch.ID {
			continue
		}
		_, _ = s.store.UpdateTaskQuiet(rCtx, tid, func(cur *domain.Task) (bool, error) {
			changed := false
			if cur.Status != domain.StatusArchived {
				cur.Status = domain.StatusArchived
				changed = true
			}
			if cur.ParentBatchID != batch.ID {
				cur.ParentBatchID = batch.ID
				changed = true
			}
			return changed, nil
		})
	}
	s.triggerFastPeerSyncPull()
	s.emitStateChanged()
	if saved, err := s.store.GetTaskMeta(ctx, batch.ID); err == nil && saved != nil {
		return saved, true
	}
	return &batch, true
}

// stampLocalTasksAfterRemoteDispatch immediately updates local task ownership & dispatch status
// via UpdateTaskQuiet after a remote peer accepts dispatch, so the UI immediately renders the
// remote host badge & live terminal without waiting for the next sync cycle.
func (s *Service) stampLocalTasksAfterRemoteDispatch(
	ctx context.Context,
	taskIDs []string,
	strategy string,
	targetHostID, targetHostName string,
	stationID domain.StationID,
	respData any,
) {
	if s == nil || s.store == nil || len(taskIDs) == 0 || strings.TrimSpace(targetHostID) == "" {
		return
	}
	var remoteStatus domain.TaskStatus
	var remotePhase string
	var remoteStation domain.StationID
	var tMap map[string]any
	if mp, ok := respData.(map[string]any); ok && mp != nil {
		if sub, ok := mp["task"].(map[string]any); ok && sub != nil {
			tMap = sub
		} else {
			tMap = mp
		}
	}
	if tMap != nil {
		if st, ok := tMap["st"].(string); ok && strings.TrimSpace(st) != "" {
			remoteStatus = domain.TaskStatus(strings.TrimSpace(st))
		} else if st, ok := tMap["status"].(string); ok && strings.TrimSpace(st) != "" {
			remoteStatus = domain.TaskStatus(strings.TrimSpace(st))
		}
		if ph, ok := tMap["phase"].(string); ok {
			remotePhase = strings.TrimSpace(ph)
		}
		if sid, ok := tMap["bay"].(string); ok && strings.TrimSpace(sid) != "" {
			remoteStation = domain.StationID(strings.TrimSpace(sid))
		} else if sid, ok := tMap["stationId"].(string); ok && strings.TrimSpace(sid) != "" {
			remoteStation = domain.StationID(strings.TrimSpace(sid))
		}
	}
	effStation := stationID
	if effStation == "" {
		effStation = remoteStation
	}
	effName := fallbackNonEmpty(targetHostName, targetHostID)
	isMultiSplit := strings.EqualFold(strings.TrimSpace(strategy), "split") && len(taskIDs) > 1
	seen := make(map[string]bool, len(taskIDs))
	anyChanged := false
	for idx, rawID := range taskIDs {
		tid := strings.TrimSpace(rawID)
		if tid == "" || seen[tid] {
			continue
		}
		seen[tid] = true
		useRemoteStatus := !isMultiSplit || idx == 0
		_, _ = s.store.UpdateTaskQuiet(ctx, tid, func(cur *domain.Task) (bool, error) {
			changed := false
			if cur.OwnerHostID != targetHostID {
				cur.OwnerHostID = targetHostID
				changed = true
			}
			if cur.OwnerHostName != effName {
				cur.OwnerHostName = effName
				changed = true
			}
			if cur.TargetHostID != targetHostID {
				cur.TargetHostID = targetHostID
				changed = true
			}
			if effStation != "" && cur.StationID != effStation {
				cur.StationID = effStation
				changed = true
			}
			if !useRemoteStatus {
				if cur.Status != domain.StatusQueued {
					cur.Status = domain.StatusQueued
					changed = true
				}
			} else if remoteStatus == domain.StatusRunning || remoteStatus == domain.StatusQueued {
				if cur.Status != remoteStatus {
					cur.Status = remoteStatus
					changed = true
				}
			} else if cur.Status == domain.StatusInbox ||
				cur.Status == domain.StatusShelved ||
				cur.Status == domain.StatusFailed ||
				cur.Status == domain.StatusPaused ||
				cur.Status == domain.StatusCancelled {
				cur.Status = domain.StatusQueued
				changed = true
			}
			if useRemoteStatus && remotePhase != "" && cur.Phase != remotePhase {
				cur.Phase = remotePhase
				changed = true
			}
			if changed {
				anyChanged = true
			}
			return changed, nil
		})
	}
	s.triggerFastPeerSyncPull()
	if anyChanged {
		s.emitStateChanged()
	}
}

func (s *Service) resolveTaskSyncKey(ctx context.Context, taskID string, task *domain.Task) string {
	if task != nil && strings.TrimSpace(task.SyncKey) != "" {
		return strings.TrimSpace(task.SyncKey)
	}
	if s.store != nil && strings.TrimSpace(taskID) != "" {
		if sk, err := s.store.ResolveSyncKeyByTaskID(ctx, strings.TrimSpace(taskID)); err == nil && strings.TrimSpace(sk) != "" {
			return strings.TrimSpace(sk)
		}
	}
	return ""
}

// resolveRemoteTaskOwner checks whether taskID is currently owned/executed by a different desktop host
// in the Sync Space. Returns (nil, false) for local tasks, unowned tasks, incoming peer RPCs (to prevent
// forwarding loops), or when Connect peer transport is not configured.
func (s *Service) resolveRemoteTaskOwner(ctx context.Context, taskID string) (*remoteTaskOwner, bool) {
	if connect.IsIncomingPeerRPC(ctx) {
		return nil, false
	}
	connMgr := s.currentConnectManager()
	if connMgr == nil || s.store == nil {
		return nil, false
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, false
	}
	task, err := s.store.GetTaskMeta(ctx, taskID)
	if err != nil || task == nil {
		return nil, false
	}
	ownerHostID := strings.TrimSpace(task.OwnerHostID)
	if ownerHostID == "" {
		return nil, false
	}
	selfHostID := s.currentSelfHostID(ctx)
	if selfHostID == "" || strings.EqualFold(ownerHostID, selfHostID) {
		return nil, false
	}
	ownerName := strings.TrimSpace(task.OwnerHostName)
	if ownerName == "" {
		ownerName = strings.TrimSpace(connMgr.PeerHostName(ctx, ownerHostID))
	}
	if ownerName == "" {
		ownerName = ownerHostID
	}
	return &remoteTaskOwner{
		TaskID:      taskID,
		SyncKey:     s.resolveTaskSyncKey(ctx, taskID, task),
		OwnerHostID: ownerHostID,
		OwnerName:   ownerName,
		Task:        task,
	}, true
}

const (
	remoteDiscoverMissTTL        = 5 * time.Minute
	remoteDiscoverMissMaxEntries = 512
)

func taskHasExecutionIndicator(task *domain.Task) bool {
	if task == nil {
		return false
	}
	return strings.TrimSpace(string(task.StationID)) != "" ||
		task.ElapsedSec > 0 ||
		strings.TrimSpace(task.ScreenBlobSHA256) != "" ||
		task.StartedAt != nil
}

func remoteDiscoverMissKey(taskID string, updatedAt time.Time, peerIDs []string) string {
	norm := make([]string, 0, len(peerIDs))
	for _, id := range peerIDs {
		if s := strings.ToLower(strings.TrimSpace(id)); s != "" {
			norm = append(norm, s)
		}
	}
	sort.Strings(norm)
	return taskID + "|" + updatedAt.UTC().Format(time.RFC3339Nano) + "|" + strings.Join(norm, ",")
}

func (s *Service) isRemoteDiscoverMissed(key string, now time.Time) bool {
	s.remoteDiscoverMissMu.Lock()
	defer s.remoteDiscoverMissMu.Unlock()
	if len(s.remoteDiscoverMiss) == 0 {
		return false
	}
	exp, ok := s.remoteDiscoverMiss[key]
	if !ok {
		return false
	}
	if now.After(exp) {
		delete(s.remoteDiscoverMiss, key)
		return false
	}
	return true
}

func (s *Service) recordRemoteDiscoverMiss(key string, now time.Time) {
	s.remoteDiscoverMissMu.Lock()
	defer s.remoteDiscoverMissMu.Unlock()
	if s.remoteDiscoverMiss == nil {
		s.remoteDiscoverMiss = make(map[string]time.Time, 32)
	}
	if len(s.remoteDiscoverMiss) >= remoteDiscoverMissMaxEntries {
		for k, exp := range s.remoteDiscoverMiss {
			if now.After(exp) {
				delete(s.remoteDiscoverMiss, k)
			}
		}
		for len(s.remoteDiscoverMiss) >= remoteDiscoverMissMaxEntries {
			var oldestK string
			var oldestExp time.Time
			for k, exp := range s.remoteDiscoverMiss {
				if oldestK == "" || exp.Before(oldestExp) {
					oldestK = k
					oldestExp = exp
				}
			}
			if oldestK == "" {
				break
			}
			delete(s.remoteDiscoverMiss, oldestK)
		}
	}
	s.remoteDiscoverMiss[key] = now.Add(remoteDiscoverMissTTL)
}

// resolveOrDiscoverRemoteTaskOwner resolves the remote owner host for taskID.
// If task.OwnerHostID is empty on a legacy non-inbox task with no local execution artifacts or
// screen on this machine, it probes online same-space desktop peers (2.5s timeout) via
// mobile.getTaskScreen; on hit (non-empty screen or live==true), it persists OwnerHostID/OwnerHostName
// via UpdateTaskQuiet, caches the screen locally, emits state:changed, and returns the discovered owner.
func (s *Service) resolveOrDiscoverRemoteTaskOwner(ctx context.Context, taskID string) (*remoteTaskOwner, bool) {
	owner, ok, _ := s.resolveOrDiscoverRemoteTaskOwnerDetailed(ctx, taskID)
	return owner, ok
}

// resolveOrDiscoverRemoteTaskOwnerDetailed additionally reports probedPeers=true when online peers
// were probed (or a recent negative-cache miss prevented redundant re-probing), so callers like
// getTaskScreen never trigger a second sequential peer probe in the same request.
func (s *Service) resolveOrDiscoverRemoteTaskOwnerDetailed(ctx context.Context, taskID string) (owner *remoteTaskOwner, foundRemote bool, probedPeers bool) {
	if remote, ok := s.resolveRemoteTaskOwner(ctx, taskID); ok {
		return remote, true, false
	}
	if connect.IsIncomingPeerRPC(ctx) || connect.IsIncomingConnectRPC(ctx) {
		return nil, false, false
	}
	connMgr := s.currentConnectManager()
	if connMgr == nil || s.store == nil {
		return nil, false, false
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, false, false
	}
	task, err := s.store.GetTaskMeta(ctx, taskID)
	if err != nil || task == nil {
		return nil, false, false
	}
	if strings.TrimSpace(task.OwnerHostID) != "" {
		return nil, false, false
	}
	hasExec := taskHasExecutionIndicator(task)
	eligible := strings.TrimSpace(string(task.StationID)) != "" ||
		task.Status == domain.StatusRunning ||
		task.Status == domain.StatusNeedsMe ||
		task.Status == domain.StatusReview ||
		task.Status == domain.StatusPaused ||
		task.Status == domain.StatusFailed ||
		task.Status == domain.StatusShelved ||
		((task.Status == domain.StatusDone || task.Status == domain.StatusCancelled) && hasExec)
	if !eligible {
		return nil, false, false
	}
	if strings.TrimSpace(task.SessionID) != "" ||
		strings.TrimSpace(task.OrcaSessionID) != "" ||
		strings.TrimSpace(task.OrcaPaneKey) != "" ||
		strings.TrimSpace(task.WorkspacePath) != "" {
		return nil, false, false
	}
	if scr, sErr := s.store.GetTaskScreen(ctx, taskID); sErr == nil && strings.TrimSpace(scr) != "" {
		return nil, false, false
	}

	peerIDs := s.onlineDesktopPeerHostIDs(ctx)
	if len(peerIDs) == 0 {
		return nil, false, false
	}
	missKey := remoteDiscoverMissKey(taskID, task.UpdatedAt, peerIDs)
	if s.isRemoteDiscoverMissed(missKey, time.Now().UTC()) {
		return nil, false, true
	}
	syncKey := s.resolveTaskSyncKey(ctx, taskID, task)
	payload := map[string]any{
		"taskId": taskID,
	}
	if syncKey != "" {
		payload["syncKey"] = syncKey
	}

	type discoverHit struct {
		hostID string
		screen string
		seq    uint64
		live   bool
	}
	fetchToken := s.remoteScreenFetchCounter.Add(1)
	pCtx, pCancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer pCancel()

	hitCh := make(chan discoverHit, 1)
	var probeErrs atomic.Int32
	var wg sync.WaitGroup
	for _, hid := range peerIDs {
		wg.Add(1)
		go func(targetHostID string) {
			defer wg.Done()
			resp, callErr := connMgr.CallPeerAction(pCtx, targetHostID, "mobile.getTaskScreen", payload, "")
			if callErr != nil || !resp.OK {
				probeErrs.Add(1)
				return
			}
			mp, ok := resp.Data.(map[string]any)
			if !ok || mp == nil {
				return
			}
			scr, _ := mp["screen"].(string)
			live, _ := mp["live"].(bool)
			if strings.TrimSpace(scr) == "" && !live {
				return
			}
			select {
			case hitCh <- discoverHit{hostID: targetHostID, screen: scr, seq: extractUint64Field(mp, "seq"), live: live}:
				pCancel()
			default:
			}
		}(hid)
	}
	doneCh := make(chan struct{})
	go func() {
		wg.Wait()
		close(doneCh)
	}()

	var hit discoverHit
	var found bool
	select {
	case hit = <-hitCh:
		found = true
	case <-doneCh:
		select {
		case hit = <-hitCh:
			found = true
		default:
		}
	case <-pCtx.Done():
		select {
		case hit = <-hitCh:
			found = true
		default:
		}
	}
	if !found {
		// Only record a negative cache entry when EVERY online peer answered cleanly without
		// error/timeout, so transient disconnects or 2.5s timeouts never poison the cache.
		if ctx.Err() == nil && pCtx.Err() == nil && probeErrs.Load() == 0 {
			s.recordRemoteDiscoverMiss(missKey, time.Now().UTC())
		}
		return nil, false, true
	}

	ownerName := strings.TrimSpace(connMgr.PeerHostName(ctx, hit.hostID))
	if ownerName == "" {
		ownerName = hit.hostID
	}
	_, _ = s.store.UpdateTaskQuiet(context.Background(), taskID, func(cur *domain.Task) (bool, error) {
		if strings.TrimSpace(cur.OwnerHostID) != "" {
			return false, nil
		}
		cur.OwnerHostID = hit.hostID
		cur.OwnerHostName = ownerName
		return true, nil
	})
	if strings.TrimSpace(hit.screen) != "" {
		live := hit.live
		if !live && task != nil && (task.Status == domain.StatusRunning || task.Status == domain.StatusNeedsMe) {
			live = true
		}
		s.persistRemoteTaskScreen(taskID, hit.screen, hit.seq, fetchToken, live)
	}
	s.emitStateChanged()

	taskCopy := *task
	taskCopy.OwnerHostID = hit.hostID
	taskCopy.OwnerHostName = ownerName
	return &remoteTaskOwner{
		TaskID:      taskID,
		SyncKey:     syncKey,
		OwnerHostID: hit.hostID,
		OwnerName:   ownerName,
		Task:        &taskCopy,
	}, true, true
}

// callRemoteOwnerAction forwards an RPC action to the remote owner host over E2EE Connect PeerClient
// with a unique clientRequestID so transient PeerClient session-refresh retries remain strictly idempotent.
func (s *Service) callRemoteOwnerAction(
	ctx context.Context,
	targetHostID string,
	action string,
	payload map[string]any,
	timeout time.Duration,
) (connectproto.MobileRPCResponse, error) {
	if s != nil && s.callRemoteOwnerActionFn != nil {
		return s.callRemoteOwnerActionFn(ctx, targetHostID, action, payload, timeout)
	}
	connMgr := s.currentConnectManager()
	if connMgr == nil {
		return connectproto.MobileRPCResponse{}, &connect.PeerUnreachableError{
			HostID:   targetHostID,
			HostName: targetHostID,
			Reason:   "no_identity",
		}
	}
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	rCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	clientReqID := ""
	if tok, err := connectproto.RandomToken(12); err == nil && tok != "" {
		clientReqID = "peer-" + tok
	} else {
		clientReqID = fmt.Sprintf("peer-%d", time.Now().UnixNano())
	}
	resp, err := connMgr.CallPeerAction(rCtx, targetHostID, action, payload, clientReqID)
	if err != nil {
		return connectproto.MobileRPCResponse{}, err
	}
	if !resp.OK {
		msg := strings.TrimSpace(resp.Error)
		if msg == "" {
			msg = fmt.Sprintf("远端主机执行 %s 失败（%s）", action, strings.TrimSpace(resp.Code))
		}
		return resp, errors.New(msg)
	}
	return resp, nil
}

// normalizeRemoteTaskForLocalUI rewrites a remote host's returned task object so its id matches
// the local host's taskId and never leaks the remote host's local absolute workspacePath/repoPath into local UI state.
func (s *Service) normalizeRemoteTaskForLocalUI(ctx context.Context, localTaskID string, rawTask any) any {
	localTaskID = strings.TrimSpace(localTaskID)
	if rawTask == nil || localTaskID == "" {
		return rawTask
	}
	var localMeta *domain.Task
	if s.store != nil {
		if tk, err := s.store.GetTaskMeta(ctx, localTaskID); err == nil && tk != nil {
			localMeta = tk
		}
	}
	switch v := rawTask.(type) {
	case map[string]any:
		cp := make(map[string]any, len(v))
		for k, val := range v {
			cp[k] = val
		}
		cp["id"] = localTaskID
		if localMeta != nil {
			if strings.TrimSpace(localMeta.WorkspacePath) != "" {
				cp["workspacePath"] = localMeta.WorkspacePath
			} else {
				delete(cp, "workspacePath")
			}
			if strings.TrimSpace(localMeta.RepoPath) != "" {
				cp["repoPath"] = localMeta.RepoPath
			} else {
				delete(cp, "repoPath")
			}
		} else {
			delete(cp, "workspacePath")
			delete(cp, "repoPath")
		}
		return cp
	case *domain.Task:
		if v == nil {
			return nil
		}
		cp := *v
		cp.ID = localTaskID
		if localMeta != nil {
			cp.WorkspacePath = localMeta.WorkspacePath
			cp.RepoPath = localMeta.RepoPath
		} else {
			cp.WorkspacePath = ""
			cp.RepoPath = ""
		}
		return &cp
	case domain.Task:
		v.ID = localTaskID
		if localMeta != nil {
			v.WorkspacePath = localMeta.WorkspacePath
			v.RepoPath = localMeta.RepoPath
		} else {
			v.WorkspacePath = ""
			v.RepoPath = ""
		}
		return v
	default:
		return rawTask
	}
}

// getRemoteTaskScreen fetches live terminal output from the remote owner host, falling back cleanly
// to the local persisted screen snapshot with remoteReachable=false when the owner host is offline.
func extractUint64Field(mp map[string]any, key string) uint64 {
	if mp == nil {
		return 0
	}
	switch v := mp[key].(type) {
	case float64:
		if v > 0 {
			return uint64(v)
		}
	case uint64:
		return v
	case int64:
		if v > 0 {
			return uint64(v)
		}
	case int:
		if v > 0 {
			return uint64(v)
		}
	case json.Number:
		if n, err := v.Int64(); err == nil && n > 0 {
			return uint64(n)
		}
	}
	return 0
}

func (s *Service) getRemoteScreenPersistEntry(taskID string) *remoteScreenPersistEntry {
	now := time.Now()
	s.remoteScreenPersistMu.Lock()
	defer s.remoteScreenPersistMu.Unlock()
	if s.remoteScreenPersistState == nil {
		s.remoteScreenPersistState = make(map[string]*remoteScreenPersistEntry)
	}
	if len(s.remoteScreenPersistState) > 512 {
		cutoff := now.Add(-1 * time.Hour)
		for k, e := range s.remoteScreenPersistState {
			if k != taskID && e.lastUsedAt.Before(cutoff) {
				delete(s.remoteScreenPersistState, k)
			}
		}
	}
	entry := s.remoteScreenPersistState[taskID]
	if entry == nil {
		entry = &remoteScreenPersistEntry{}
		s.remoteScreenPersistState[taskID] = entry
	}
	entry.lastUsedAt = now
	return entry
}

// persistRemoteTaskScreen persists a remote peer's screen snapshot monotonically per task so a
// slower/older response with a smaller seq (or earlier fetch token) can never overwrite newer
// persisted screen content, and indexes FTS when the task is no longer live.
func (s *Service) persistRemoteTaskScreen(taskID, screen string, seq, fetchToken uint64, live bool) bool {
	taskID = strings.TrimSpace(taskID)
	if s == nil || s.store == nil || taskID == "" || strings.TrimSpace(screen) == "" {
		return false
	}
	entry := s.getRemoteScreenPersistEntry(taskID)
	entry.writeMu.Lock()
	defer entry.writeMu.Unlock()

	if seq > 0 && entry.lastSeq > 0 {
		if seq < entry.lastSeq {
			return false
		}
		if seq == entry.lastSeq && fetchToken > 0 && entry.lastToken > 0 && fetchToken < entry.lastToken {
			return false
		}
	} else {
		if fetchToken > 0 && entry.lastToken > 0 && fetchToken < entry.lastToken {
			return false
		}
		if seq == 0 && entry.lastSeq > 0 && (fetchToken == 0 || fetchToken < entry.lastToken) {
			return false
		}
	}

	screenHash := sha256.Sum256([]byte(screen))
	sameHash := entry.hasHash && entry.lastHash == screenHash
	needFTS := !live
	if sameHash && (!needFTS || entry.lastIndexed) {
		if seq > entry.lastSeq {
			entry.lastSeq = seq
		}
		if fetchToken > entry.lastToken {
			entry.lastToken = fetchToken
		}
		return false
	}

	baseCtx := context.Background()
	if s.shutdownCtx != nil {
		baseCtx = s.shutdownCtx
	}
	if baseCtx.Err() != nil {
		return false
	}
	pCtx, cancel := context.WithTimeout(baseCtx, 10*time.Second)
	defer cancel()

	if !sameHash {
		if err := s.store.SaveTaskScreen(pCtx, taskID, screen); err != nil {
			return false
		}
		entry.lastHash = screenHash
		entry.hasHash = true
		entry.lastIndexed = false
	}
	if seq > entry.lastSeq {
		entry.lastSeq = seq
	}
	if fetchToken > entry.lastToken {
		entry.lastToken = fetchToken
	}
	if needFTS && !entry.lastIndexed {
		if err := s.store.IndexTaskScreenFTS(pCtx, taskID); err == nil {
			entry.lastIndexed = true
		}
	}
	return true
}

func (s *Service) persistRemoteTaskScreenAsync(taskID, screen string, seq, fetchToken uint64, live bool) {
	taskID = strings.TrimSpace(taskID)
	if s == nil || s.store == nil || taskID == "" || strings.TrimSpace(screen) == "" {
		return
	}
	if s.shutdownCtx != nil && s.shutdownCtx.Err() != nil {
		return
	}
	s.remoteScreenPersistWG.Add(1)
	go func() {
		defer s.remoteScreenPersistWG.Done()
		s.persistRemoteTaskScreen(taskID, screen, seq, fetchToken, live)
	}()
}

func isRemoteScreenStreamEligible(tk *domain.Task) bool {
	if tk == nil {
		return true
	}
	switch tk.Status {
	case domain.StatusInbox, domain.StatusDone, domain.StatusCancelled, domain.StatusArchived:
		return false
	default:
		return true
	}
}

func (s *Service) stopRemoteScreenStream() {
	if connMgr := s.currentConnectManager(); connMgr != nil {
		connMgr.StopRemoteTaskScreenWatch()
	}
}

func (s *Service) ensureRemoteScreenStream(ctx context.Context, remote *remoteTaskOwner) {
	if s == nil || remote == nil || strings.TrimSpace(remote.OwnerHostID) == "" || strings.TrimSpace(remote.TaskID) == "" {
		return
	}
	if !isRemoteScreenStreamEligible(remote.Task) {
		s.stopRemoteScreenStream()
		return
	}
	connMgr := s.currentConnectManager()
	if connMgr == nil {
		return
	}
	localTaskID := strings.TrimSpace(remote.TaskID)
	syncKey := strings.TrimSpace(remote.SyncKey)
	connMgr.WatchRemoteTaskScreen(ctx, remote.OwnerHostID, localTaskID, localTaskID, syncKey, func(tid string, payload map[string]any) {
		if s.ctrl != nil {
			s.ctrl.PushEvent("task:screen", payload)
		}
		// Debounced persistence of full remote frames to local SQLite (at most once every 3s)
		// so offline fallback stays fresh without adding SQLite write latency to 30ms live frames.
		isDelta, _ := payload["delta"].(bool)
		isDockOnly, _ := payload["dockOnly"].(bool)
		scr, _ := payload["screen"].(string)
		if !isDelta && !isDockOnly && strings.TrimSpace(scr) != "" && s.store != nil {
			now := time.Now()
			shouldPersist := false
			s.remoteScreenPersistMu.Lock()
			if s.remoteStreamPersistAt == nil {
				s.remoteStreamPersistAt = make(map[string]time.Time)
			}
			if now.Sub(s.remoteStreamPersistAt[tid]) >= 3*time.Second {
				s.remoteStreamPersistAt[tid] = now
				shouldPersist = true
			}
			s.remoteScreenPersistMu.Unlock()
			if shouldPersist {
				seq := extractUint64Field(payload, "seq")
				fetchToken := s.remoteScreenFetchCounter.Add(1)
				s.persistRemoteTaskScreenAsync(tid, scr, seq, fetchToken, true)
			}
		}
	})
	connMgr.PokeRemoteTaskScreenWatch(localTaskID)
}

func (s *Service) syncRemoteScreenStreamForFocus(ctx context.Context, taskID string) {
	tid := strings.TrimSpace(taskID)
	if tid == "" {
		s.stopRemoteScreenStream()
		return
	}
	if remote, ok := s.resolveRemoteTaskOwner(ctx, tid); ok && isRemoteScreenStreamEligible(remote.Task) {
		s.ensureRemoteScreenStream(ctx, remote)
		return
	}
	s.stopRemoteScreenStream()
}

func (s *Service) getRemoteTaskScreen(ctx context.Context, remote *remoteTaskOwner, sinceSeqArg ...uint64) map[string]any {
	var sinceSeq uint64
	if len(sinceSeqArg) > 0 {
		sinceSeq = sinceSeqArg[0]
	}
	s.ensureRemoteScreenStream(ctx, remote)
	rCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	fetchToken := s.remoteScreenFetchCounter.Add(1)
	connMgr := s.currentConnectManager()
	payload := map[string]any{
		"taskId": remote.TaskID,
	}
	if remote.SyncKey != "" {
		payload["syncKey"] = remote.SyncKey
	}
	if sinceSeq > 0 {
		payload["sinceSeq"] = sinceSeq
	}

	resp, err := connMgr.CallPeerAction(rCtx, remote.OwnerHostID, "mobile.getTaskScreen", payload, "")
	streamActive := connMgr != nil && connMgr.RemoteScreenStreamActive(remote.TaskID)
	if err == nil && resp.OK {
		screen := ""
		dockScreen := ""
		var seq uint64
		live := false
		unchanged := false
		if mp, ok := resp.Data.(map[string]any); ok {
			if sv, ok := mp["screen"].(string); ok {
				screen = sv
			}
			if dv, ok := mp["dockScreen"].(string); ok {
				dockScreen = dv
			}
			seq = extractUint64Field(mp, "seq")
			if lv, ok := mp["live"].(bool); ok {
				live = lv
			}
			if uv, ok := mp["unchanged"].(bool); ok {
				unchanged = uv
			}
		}
		if !live && remote.Task != nil && (remote.Task.Status == domain.StatusRunning || remote.Task.Status == domain.StatusNeedsMe) {
			live = true
		}
		if !unchanged && s.store != nil && strings.TrimSpace(screen) != "" && strings.TrimSpace(remote.TaskID) != "" {
			s.persistRemoteTaskScreenAsync(remote.TaskID, screen, seq, fetchToken, live)
		}
		out := map[string]any{
			"taskId":             remote.TaskID,
			"screen":             screen,
			"dockScreen":         dockScreen,
			"seq":                seq,
			"live":               live,
			"remoteHostId":       remote.OwnerHostID,
			"remoteHostName":     remote.OwnerName,
			"remoteReachable":    true,
			"remoteError":        "",
			"remoteStreamActive": streamActive,
		}
		if unchanged {
			out["unchanged"] = true
		}
		return out
	}

	// Owner host offline or unreachable: cleanly fall back to local persisted snapshot.
	scr, seq := s.sched.GetLiveOrStoredScreenWithSeq(ctx, remote.TaskID)
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	} else if !resp.OK {
		errMsg = strings.TrimSpace(resp.Error)
		if errMsg == "" {
			errMsg = fmt.Sprintf("执行机「%s」暂时无法返回实时画面", remote.OwnerName)
		}
	}
	return map[string]any{
		"taskId":             remote.TaskID,
		"screen":             scr,
		"dockScreen":         "",
		"seq":                seq,
		"live":               false,
		"remoteHostId":       remote.OwnerHostID,
		"remoteHostName":     remote.OwnerName,
		"remoteReachable":    false,
		"remoteError":        errMsg,
		"remoteStreamActive": false,
	}
}

// isKnownOfflineDesktopPeer reports true when SyncStatus explicitly lists targetHostID as offline
// or Connect-disabled, allowing terminal actions (e.g. reviewAccept) to fall back locally in 0ms
// instead of blocking for the full RPC timeout against a sleeping/powered-off peer.
func (s *Service) isKnownOfflineDesktopPeer(ctx context.Context, targetHostID string) bool {
	hid := strings.TrimSpace(targetHostID)
	if s == nil || hid == "" {
		return false
	}
	st := s.currentSyncStatus(ctx)
	if st == nil || !st.Enabled || len(st.Peers) == 0 {
		return false
	}
	for _, p := range st.Peers {
		if strings.EqualFold(strings.TrimSpace(p.HostID), hid) {
			if !p.Online || (p.ConnectEnabled != nil && !*p.ConnectEnabled) {
				return true
			}
			return false
		}
	}
	return false
}

// onlineDesktopPeerHostIDs returns deduplicated hostIds of online same-space desktop peers (excluding self).
func (s *Service) onlineDesktopPeerHostIDs(ctx context.Context) []string {
	connMgr := s.currentConnectManager()
	if connMgr == nil {
		return nil
	}
	selfID := s.currentSelfHostID(ctx)
	seen := make(map[string]bool)
	var out []string
	addHost := func(rawID string) {
		hid := strings.TrimSpace(rawID)
		if hid == "" {
			return
		}
		if selfID != "" && strings.EqualFold(hid, selfID) {
			return
		}
		key := strings.ToLower(hid)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, hid)
	}
	if st := s.currentSyncStatus(ctx); st != nil {
		for _, p := range st.Peers {
			if !p.Online {
				continue
			}
			if p.ConnectEnabled != nil && !*p.ConnectEnabled {
				continue
			}
			role := strings.TrimSpace(p.Role)
			if role != "" && role != domain.SyncRoleDesktopAdmin {
				continue
			}
			addHost(p.HostID)
		}
		return out
	}
	if s.store != nil {
		if peers, err := s.store.ListPairedPeersByRole(ctx, connect.PeerRoleDesktopPeer); err == nil {
			for _, p := range peers {
				addHost(p.HostID)
			}
		}
	}
	return out
}

// callAnyOnlineDesktopPeer tries preferredHostID first (if non-empty and not self), then all other
// online same-space desktop peers until one returns resp.OK && resp.Data != nil.
func (s *Service) callAnyOnlineDesktopPeer(
	ctx context.Context,
	preferredHostID string,
	action string,
	payload map[string]any,
	timeout time.Duration,
) (string, connectproto.MobileRPCResponse, error) {
	if connect.IsIncomingPeerRPC(ctx) {
		return "", connectproto.MobileRPCResponse{}, errors.New("incoming peer rpc cannot recurse")
	}
	if s.currentConnectManager() == nil {
		return "", connectproto.MobileRPCResponse{}, errors.New("connect manager unavailable")
	}
	selfID := s.currentSelfHostID(ctx)
	seen := make(map[string]bool)
	var candidates []string
	addCandidate := func(rawID string) {
		hid := strings.TrimSpace(rawID)
		if hid == "" {
			return
		}
		if selfID != "" && strings.EqualFold(hid, selfID) {
			return
		}
		key := strings.ToLower(hid)
		if seen[key] {
			return
		}
		seen[key] = true
		candidates = append(candidates, hid)
	}
	addCandidate(preferredHostID)
	for _, hid := range s.onlineDesktopPeerHostIDs(ctx) {
		addCandidate(hid)
	}
	if len(candidates) == 0 {
		return "", connectproto.MobileRPCResponse{}, errors.New("no online desktop peers")
	}
	var lastErr error
	for _, hid := range candidates {
		resp, err := s.callRemoteOwnerAction(ctx, hid, action, payload, timeout)
		if err == nil && resp.OK && resp.Data != nil {
			return hid, resp, nil
		}
		if err != nil {
			lastErr = err
		} else if !resp.OK {
			lastErr = errors.New(strings.TrimSpace(resp.Error))
		}
	}
	if lastErr == nil {
		lastErr = errors.New("all online desktop peers returned empty data")
	}
	return "", connectproto.MobileRPCResponse{}, lastErr
}

// peerFallbackPreferredAndSyncKey returns the remote owner hostId (if any) and syncKey for a task.
func (s *Service) peerFallbackPreferredAndSyncKey(ctx context.Context, taskID string) (string, string) {
	if remote, ok := s.resolveRemoteTaskOwner(ctx, taskID); ok && remote != nil {
		return remote.OwnerHostID, remote.SyncKey
	}
	return "", s.resolveTaskSyncKey(ctx, taskID, nil)
}

// fetchScreenFromOnlinePeers queries online same-space desktop peers in parallel (3s timeout) for
// a task's terminal screen when local screen is empty and ownerHostId is unset/local.
func (s *Service) fetchScreenFromOnlinePeers(ctx context.Context, tid string, tk *domain.Task) (map[string]any, bool) {
	if connect.IsIncomingPeerRPC(ctx) || connect.IsIncomingConnectRPC(ctx) {
		return nil, false
	}
	connMgr := s.currentConnectManager()
	if connMgr == nil {
		return nil, false
	}
	peerIDs := s.onlineDesktopPeerHostIDs(ctx)
	if len(peerIDs) == 0 {
		return nil, false
	}
	payload := map[string]any{
		"taskId": tid,
	}
	if sk := s.resolveTaskSyncKey(ctx, tid, tk); sk != "" {
		payload["syncKey"] = sk
	}

	type peerScreenHit struct {
		hostID     string
		screen     string
		dockScreen string
		seq        uint64
		live       bool
	}
	pCtx, pCancel := context.WithTimeout(ctx, 3*time.Second)
	defer pCancel()

	fetchToken := s.remoteScreenFetchCounter.Add(1)
	hitCh := make(chan peerScreenHit, 1)
	var wg sync.WaitGroup
	for _, hid := range peerIDs {
		wg.Add(1)
		go func(targetHostID string) {
			defer wg.Done()
			resp, err := connMgr.CallPeerAction(pCtx, targetHostID, "mobile.getTaskScreen", payload, "")
			if err != nil || !resp.OK {
				return
			}
			mp, ok := resp.Data.(map[string]any)
			if !ok || mp == nil {
				return
			}
			scr, _ := mp["screen"].(string)
			if strings.TrimSpace(scr) == "" {
				return
			}
			dockScr, _ := mp["dockScreen"].(string)
			seq := extractUint64Field(mp, "seq")
			live, _ := mp["live"].(bool)
			select {
			case hitCh <- peerScreenHit{
				hostID:     targetHostID,
				screen:     scr,
				dockScreen: dockScr,
				seq:        seq,
				live:       live,
			}:
				pCancel()
			default:
			}
		}(hid)
	}
	doneCh := make(chan struct{})
	go func() {
		wg.Wait()
		close(doneCh)
	}()

	var hit peerScreenHit
	var found bool
	select {
	case hit = <-hitCh:
		found = true
	case <-doneCh:
		select {
		case hit = <-hitCh:
			found = true
		default:
		}
	case <-pCtx.Done():
		select {
		case hit = <-hitCh:
			found = true
		default:
		}
	}
	if !found {
		return nil, false
	}

	hostName := strings.TrimSpace(connMgr.PeerHostName(ctx, hit.hostID))
	if hostName == "" {
		hostName = hit.hostID
	}
	if !hit.live && tk != nil && (tk.Status == domain.StatusRunning || tk.Status == domain.StatusNeedsMe) {
		hit.live = true
	}
	if s.store != nil {
		s.persistRemoteTaskScreen(tid, hit.screen, hit.seq, fetchToken, hit.live)
	}
	return map[string]any{
		"taskId":          tid,
		"screen":          hit.screen,
		"dockScreen":      hit.dockScreen,
		"seq":             hit.seq,
		"live":            hit.live,
		"remoteHostId":    hit.hostID,
		"remoteHostName":  hostName,
		"remoteReachable": true,
		"remoteError":     "",
	}, true
}

func decodeDataURLBytes(dataURL string) ([]byte, string, error) {
	s := strings.TrimSpace(dataURL)
	if !strings.HasPrefix(s, "data:") {
		return nil, "", errors.New("invalid dataUrl")
	}
	comma := strings.IndexByte(s, ',')
	if comma < 0 {
		return nil, "", errors.New("malformed dataUrl")
	}
	header := s[len("data:"):comma]
	b64Part := strings.TrimSpace(s[comma+1:])
	if !strings.Contains(strings.ToLower(header), ";base64") {
		return nil, "", errors.New("dataUrl is not base64")
	}
	mimeType := strings.TrimSpace(strings.SplitN(header, ";", 2)[0])
	raw, err := base64.StdEncoding.DecodeString(b64Part)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(b64Part)
		if err != nil {
			return nil, mimeType, err
		}
	}
	return raw, mimeType, nil
}

func sanitizeCacheSegment(in, fallback string) string {
	s := strings.TrimSpace(in)
	if s == "" {
		return fallback
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|' || r < 32:
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.Trim(strings.TrimSpace(b.String()), ".")
	if out == "" || out == "." || out == ".." {
		return fallback
	}
	if len(out) > 120 {
		ext := filepath.Ext(out)
		if len(ext) > 16 {
			ext = ""
		}
		out = out[:100] + ext
	}
	return out
}

func extForMimeType(mt string) string {
	mt = strings.ToLower(strings.TrimSpace(strings.SplitN(mt, ";", 2)[0]))
	switch mt {
	case "image/png":
		return ".png"
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "image/svg+xml":
		return ".svg"
	case "image/bmp":
		return ".bmp"
	case "application/pdf":
		return ".pdf"
	case "text/html":
		return ".html"
	case "text/markdown":
		return ".md"
	case "text/plain":
		return ".txt"
	default:
		if exts, err := mime.ExtensionsByType(mt); err == nil && len(exts) > 0 {
			return exts[0]
		}
		return ""
	}
}

type sourceMediaBytesSaver interface {
	SaveCachedSourceMediaBytes(ctx context.Context, taskID, mediaID, name, mimeType string, data []byte) (string, error)
}

// cacheRemoteSourceMediaFromResp decodes a remote peer's previewSourceMedia response and saves
// the bytes into local source_media cache + updates task.SourceMedia[i].LocalPath for offline reuse.
func (s *Service) cacheRemoteSourceMediaFromResp(ctx context.Context, taskID, mediaID string, data any, overwriteLocalPath bool) (string, string, error) {
	mp, ok := data.(map[string]any)
	if !ok || mp == nil {
		return "", "", errors.New("empty peer media response")
	}
	dataURL, _ := mp["dataUrl"].(string)
	name, _ := mp["name"].(string)
	mimeType, _ := mp["mimeType"].(string)
	rawBytes, urlMime, err := decodeDataURLBytes(dataURL)
	if err != nil || len(rawBytes) == 0 {
		if err == nil {
			err = errors.New("empty decoded media bytes")
		}
		return "", name, err
	}
	if strings.TrimSpace(mimeType) == "" {
		mimeType = urlMime
	}
	name = strings.TrimRight(strings.TrimSpace(name), ". ")
	if name == "" {
		name = sanitizeCacheSegment(mediaID, "media")
	}
	if filepath.Ext(name) == "" {
		if ext := extForMimeType(mimeType); ext != "" {
			name += ext
		}
	}
	if isBlockedExecutablePath(name) || isBlockedExecutableExt(filepath.Ext(strings.TrimRight(name, ". "))) {
		return "", name, errors.New("安全限制：禁止缓存远端可执行程序或脚本（" + filepath.Base(name) + "）")
	}

	// Prefer scheduler's helper if available via interface check (keeps cross-package compilation decoupled).
	if s.sched != nil {
		if saver, ok := any(s.sched).(sourceMediaBytesSaver); ok && saver != nil {
			if p, sErr := saver.SaveCachedSourceMediaBytes(ctx, taskID, mediaID, name, mimeType, rawBytes); sErr == nil && strings.TrimSpace(p) != "" {
				return p, name, nil
			}
		}
	}

	if s.store == nil || strings.TrimSpace(s.store.RootDir()) == "" {
		return "", name, errors.New("local store unavailable")
	}
	safeTask := sanitizeCacheSegment(taskID, "_shared")
	dir := filepath.Join(s.store.RootDir(), "tasks", safeTask, "source_media")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", name, err
	}
	safeMid := sanitizeCacheSegment(mediaID, "med")
	safeName := sanitizeCacheSegment(filepath.Base(name), safeMid)
	if !strings.HasPrefix(safeName, safeMid+"_") {
		safeName = safeMid + "_" + safeName
	}
	localPath := filepath.Join(dir, safeName)
	if err := os.WriteFile(localPath, rawBytes, 0o644); err != nil {
		return "", name, err
	}

	if strings.TrimSpace(taskID) != "" {
		normTarget := strings.TrimSpace(mediaID)
		_, _ = s.store.UpdateTask(ctx, taskID, func(cur *domain.Task) (bool, error) {
			changed := false
			for i := range cur.SourceMedia {
				sm := &cur.SourceMedia[i]
				if sm.ID == normTarget || sm.RemoteID == normTarget || sm.RemoteURL == normTarget {
					existingOK := false
					if strings.TrimSpace(sm.LocalPath) != "" {
						if fi, stErr := os.Stat(sm.LocalPath); stErr == nil && !fi.IsDir() && fi.Size() > 0 {
							existingOK = true
						}
					}
					if overwriteLocalPath || !existingOK {
						sm.LocalPath = localPath
						if int64(len(rawBytes)) > 0 {
							sm.SizeBytes = int64(len(rawBytes))
						}
						if strings.TrimSpace(mimeType) != "" {
							sm.MimeType = mimeType
						}
						changed = true
					}
					break
				}
			}
			return changed, nil
		})
	}
	return localPath, name, nil
}

// canonicalRemoteFileCacheKey produces a stable path key for remote_cache filenames so that
// repeated clicks on the same remote file (even when formatted differently across agent turns,
// e.g. D:\a\b.html vs D:/a/b.html vs file:///D:/a/b.html vs relative b.html) ALWAYS map to the
// exact same local file path and overwrite in place when the agent modifies the file.
func canonicalRemoteFileCacheKey(remoteLocalPath, origPath string) string {
	raw := strings.TrimSpace(remoteLocalPath)
	if raw == "" {
		raw = strings.TrimSpace(origPath)
	}
	if cleaned := cleanLocalFileRef(raw); cleaned != "" {
		raw = cleaned
	}
	raw = strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if raw == "" {
		return ""
	}
	// Preserve Windows drive root cleanly when running path.Clean (e.g. D:/a/b -> d:/a/b).
	if len(raw) >= 2 && ((raw[0] >= 'A' && raw[0] <= 'Z') || (raw[0] >= 'a' && raw[0] <= 'z')) && raw[1] == ':' {
		drive := strings.ToLower(raw[:2])
		rest := raw[2:]
		if rest == "" {
			return drive + "/"
		}
		if !strings.HasPrefix(rest, "/") {
			rest = "/" + rest
		}
		return drive + strings.ToLower(path.Clean(rest))
	}
	return path.Clean(raw)
}

func isPathUnderRootDir(rootDir, targetPath string) bool {
	rootDir = strings.TrimSpace(rootDir)
	targetPath = cleanLocalFileRef(targetPath)
	if rootDir == "" || targetPath == "" || !filepath.IsAbs(targetPath) {
		return false
	}
	absRoot, err1 := filepath.Abs(rootDir)
	absTarget, err2 := filepath.Abs(targetPath)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// materializeRemoteLocalFile writes a safe non-executable remote previewLocalFile payload into
// tasks/<taskId>/remote_cache/ so desktop.OpenLocalFile can open it seamlessly on this machine.
func (s *Service) materializeRemoteLocalFile(ctx context.Context, taskID, origPath string, data any) (string, string, error) {
	mp, ok := data.(map[string]any)
	if !ok || mp == nil {
		return "", "", errors.New("empty peer file response")
	}
	remoteLocalPath, _ := mp["localPath"].(string)
	name, _ := mp["name"].(string)
	if strings.TrimSpace(name) == "" {
		if strings.TrimSpace(remoteLocalPath) != "" {
			name = filepath.Base(strings.TrimSpace(remoteLocalPath))
		} else {
			name = filepath.Base(strings.TrimSpace(origPath))
		}
	}
	name = sanitizeCacheSegment(filepath.Base(name), "remote_file")
	name = strings.TrimRight(name, ". ")
	if name == "" {
		name = "remote_file"
	}
	if isBlockedExecutablePath(name) || isBlockedExecutableExt(filepath.Ext(strings.TrimRight(name, ". "))) {
		return "", name, errors.New("安全限制：禁止直接运行远端来源的可执行程序或脚本（" + name + "）")
	}

	var rawBytes []byte
	if dataURL, ok := mp["dataUrl"].(string); ok && strings.TrimSpace(dataURL) != "" {
		b, _, err := decodeDataURLBytes(dataURL)
		if err != nil {
			return "", name, err
		}
		rawBytes = b
	} else if content, ok := mp["content"].(string); ok {
		rawBytes = []byte(content)
	} else {
		return "", name, errors.New("远端文件不支持跨机直接打开")
	}

	if s.store == nil || strings.TrimSpace(s.store.RootDir()) == "" {
		return "", name, errors.New("local store unavailable")
	}
	safeTask := sanitizeCacheSegment(taskID, "_shared")
	dir := filepath.Join(s.store.RootDir(), "tasks", safeTask, "remote_cache")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", name, err
	}
	cacheKey := canonicalRemoteFileCacheKey(remoteLocalPath, origPath)
	if cacheKey == "" {
		cacheKey = strings.ToLower(name)
	}
	sum := sha256.Sum256([]byte(cacheKey))
	prefix := hex.EncodeToString(sum[:4])
	localPath := filepath.Join(dir, prefix+"_"+name)
	if err := os.WriteFile(localPath, rawBytes, 0o644); err != nil {
		return "", name, err
	}
	return localPath, name, nil
}

// findExistingRemoteCacheFile returns a previously materialized deterministic remote_cache copy
// for (taskID, origPath) so files opened while the owner host was online remain accessible offline.
func (s *Service) findExistingRemoteCacheFile(taskID, origPath string) string {
	if s == nil || s.store == nil || strings.TrimSpace(s.store.RootDir()) == "" || strings.TrimSpace(origPath) == "" {
		return ""
	}
	cleaned := cleanLocalFileRef(origPath)
	if cleaned == "" {
		cleaned = strings.TrimSpace(origPath)
	}
	name := sanitizeCacheSegment(filepath.Base(cleaned), "")
	name = strings.TrimRight(name, ". ")
	if name == "" {
		return ""
	}
	safeTask := sanitizeCacheSegment(taskID, "_shared")
	dir := filepath.Join(s.store.RootDir(), "tasks", safeTask, "remote_cache")
	cacheKey := canonicalRemoteFileCacheKey("", cleaned)
	if cacheKey == "" {
		cacheKey = strings.ToLower(name)
	}
	sum := sha256.Sum256([]byte(cacheKey))
	prefix := hex.EncodeToString(sum[:4])
	cand := filepath.Join(dir, prefix+"_"+name)
	if fi, err := os.Stat(cand); err == nil && !fi.IsDir() && fi.Size() > 0 {
		return cand
	}
	return ""
}

// resolveRemoteDispatchTarget determines whether a dispatch request should be forwarded in-place
// to a remote owner host (or explicit targetHostId), returning target info and per-task syncKeys.
// Mixed-ownership batches (local + remote or multiple distinct remote owners) return an explicit
// Chinese error instead of silently falling back to local execution.
func (s *Service) resolveRemoteDispatchTarget(ctx context.Context, req domain.DispatchRequest, forceLocal bool) (hostID, hostName string, syncKeys []string, ok bool, err error) {
	if forceLocal || connect.IsIncomingPeerRPC(ctx) || len(req.TaskIDs) == 0 {
		return "", "", nil, false, nil
	}
	connMgr := s.currentConnectManager()
	if connMgr == nil || s.store == nil {
		return "", "", nil, false, nil
	}
	selfHostID := s.currentSelfHostID(ctx)
	if selfHostID == "" {
		return "", "", nil, false, nil
	}
	explicitTarget := strings.TrimSpace(req.TargetHostID)
	resolvedExplicitName := ""
	if explicitTarget != "" {
		resID, resName, isSelf := s.resolveTargetHostIdentity(ctx, explicitTarget)
		if isSelf {
			return "", "", nil, false, nil
		}
		if resID != "" {
			explicitTarget = resID
			resolvedExplicitName = resName
		}
	}

	syncKeys = make([]string, len(req.TaskIDs))
	remoteOwners := make(map[string]string) // lower(hostId) -> canonical hostId
	remoteNames := make(map[string]string)  // lower(hostId) -> ownerHostName
	hasLocalOrUnowned := false
	commonOwner := ""
	commonName := ""

	for i, tid := range req.TaskIDs {
		tid = strings.TrimSpace(tid)
		if tid == "" {
			hasLocalOrUnowned = true
			continue
		}
		tk, gErr := s.store.GetTaskMeta(ctx, tid)
		if gErr != nil || tk == nil {
			hasLocalOrUnowned = true
			continue
		}
		syncKeys[i] = s.resolveTaskSyncKey(ctx, tid, tk)
		owner := strings.TrimSpace(tk.OwnerHostID)
		if owner == "" || strings.EqualFold(owner, selfHostID) {
			hasLocalOrUnowned = true
			continue
		}
		lk := strings.ToLower(owner)
		if _, exists := remoteOwners[lk]; !exists {
			remoteOwners[lk] = owner
			if strings.TrimSpace(tk.OwnerHostName) != "" {
				remoteNames[lk] = strings.TrimSpace(tk.OwnerHostName)
			}
		}
	}

	if len(remoteOwners) == 1 {
		for lk, canon := range remoteOwners {
			commonOwner = canon
			commonName = remoteNames[lk]
		}
	}

	if explicitTarget == "" {
		if len(remoteOwners) > 1 || (len(remoteOwners) == 1 && hasLocalOrUnowned) {
			return "", "", nil, false, errors.New("批量派发包含归属不同主机的任务，无法作为单批次混派；请先点击「接管到本机」统一归属，或按归属主机分开派发。")
		}
		if len(remoteOwners) == 0 {
			if polID, polName, polRemote := s.resolvePolicyDispatchTarget(ctx, syncKeys); polRemote && polID != "" {
				return polID, polName, syncKeys, true, nil
			}
			return "", "", nil, false, nil
		}
		target := commonOwner
		name := commonName
		if name == "" {
			name = strings.TrimSpace(connMgr.PeerHostName(ctx, target))
		}
		if name == "" {
			name = target
		}
		return target, name, syncKeys, true, nil
	}

	// Explicit remote targetHostId: verify it does not conflict with a different existing remote owner.
	for _, canon := range remoteOwners {
		if !strings.EqualFold(canon, explicitTarget) {
			return "", "", nil, false, fmt.Errorf("所选任务包含归属其他主机（%s）的任务，与目标主机冲突；请先点击「接管到本机」或按主机分开派发。", canon)
		}
	}
	name := resolvedExplicitName
	if name == "" && commonOwner != "" && strings.EqualFold(explicitTarget, commonOwner) {
		name = commonName
	}
	if name == "" || strings.EqualFold(name, explicitTarget) {
		if hn := strings.TrimSpace(connMgr.PeerHostName(ctx, explicitTarget)); hn != "" {
			name = hn
		}
	}
	if name == "" {
		name = explicitTarget
	}
	return explicitTarget, name, syncKeys, true, nil
}

// resolvePolicyDispatchTarget consults the space-wide Sync execution policy (ordered / round_robin /
// random / least_busy) when a dispatch request did not explicitly specify a target host or forceLocal.
// It returns a reachable online remote desktop host when the policy selects another host, or ("", "", false)
// to execute locally (including when mode is "auto" or no preferred remote host is reachable).
func (s *Service) resolvePolicyDispatchTarget(ctx context.Context, syncKeys []string) (hostID, hostName string, isRemote bool) {
	workKey := ""
	for _, sk := range syncKeys {
		if sTrim := strings.TrimSpace(sk); sTrim != "" {
			workKey = "task:" + sTrim
			break
		}
	}
	return s.resolvePolicyTargetForWorkKey(ctx, workKey)
}

// resolvePolicyTargetForWorkKey consults the space-wide Sync execution policy (ordered / round_robin /
// random / least_busy) for an arbitrary workKey (e.g. "task:<syncKey>" or "auto:<syncKey>:<seq>").
// Returns a reachable online remote desktop host when the policy selects another host, or ("", "", false)
// to execute locally.
func (s *Service) resolvePolicyTargetForWorkKey(ctx context.Context, workKey string) (hostID, hostName string, isRemote bool) {
	if s == nil {
		return "", "", false
	}
	st := s.currentSyncStatus(ctx)
	if st == nil || !st.Enabled {
		return "", "", false
	}
	selfHostID := strings.TrimSpace(s.currentSelfHostID(ctx))
	if selfHostID == "" {
		selfHostID = strings.TrimSpace(st.HostID)
	}
	if selfHostID == "" {
		return "", "", false
	}
	rawMode := strings.TrimSpace(st.ExecMode)
	mode := domain.NormalizeSyncExecMode(rawMode)
	if rawMode == "" && strings.TrimSpace(st.PreferredExecHostID) != "" {
		mode = domain.SyncExecModeOrdered
	}
	if mode == domain.SyncExecModeAuto {
		return "", "", false
	}

	peerByLower := make(map[string]domain.SyncPeerProfile, len(st.Peers))
	for _, p := range st.Peers {
		if hid := strings.TrimSpace(p.HostID); hid != "" {
			peerByLower[strings.ToLower(hid)] = p
		}
	}
	isReachableRemote := func(hid string) (string, string, bool) {
		clean := strings.TrimSpace(hid)
		if clean == "" || strings.EqualFold(clean, selfHostID) {
			return "", "", false
		}
		p, ok := peerByLower[strings.ToLower(clean)]
		if !ok || !p.Online {
			return "", "", false
		}
		if p.ConnectEnabled != nil && !*p.ConnectEnabled {
			return "", "", false
		}
		if strings.EqualFold(strings.TrimSpace(p.Role), domain.SyncRoleMobileClient) {
			return "", "", false
		}
		canon := fallbackNonEmpty(strings.TrimSpace(p.HostID), clean)
		name := ""
		if st.MemberAliases != nil {
			for k, v := range st.MemberAliases {
				if strings.EqualFold(strings.TrimSpace(k), canon) && strings.TrimSpace(v) != "" {
					name = strings.TrimSpace(v)
					break
				}
			}
		}
		if name == "" {
			name = fallbackNonEmpty(strings.TrimSpace(p.HostName), canon)
		}
		return canon, name, true
	}

	if mode == domain.SyncExecModeOrdered {
		order := st.ExecHostOrder
		if len(order) == 0 && strings.TrimSpace(st.PreferredExecHostID) != "" {
			order = []string{strings.TrimSpace(st.PreferredExecHostID)}
		}
		for _, raw := range order {
			cand := strings.TrimSpace(raw)
			if cand == "" {
				continue
			}
			if strings.EqualFold(cand, selfHostID) {
				return "", "", false
			}
			if rid, rname, ok := isReachableRemote(cand); ok {
				return rid, rname, true
			}
		}
	}

	workKey = strings.TrimSpace(workKey)
	chosen := ""
	if eng := s.currentSyncEngine(); eng != nil {
		if target, deferExec := eng.SelectExecHostForWork(ctx, workKey); deferExec && target != "" {
			chosen = target
		} else if !deferExec && target != "" {
			return "", "", false
		}
	}
	if chosen == "" {
		chosen = strings.TrimSpace(st.ActiveExecHostID)
	}
	if rid, rname, ok := isReachableRemote(chosen); ok {
		return rid, rname, true
	}
	return "", "", false
}

func (s *Service) buildRemoteDispatchPayload(ctx context.Context, req domain.DispatchRequest, targetHostID string, syncKeys []string) map[string]any {
	payload := map[string]any{
		"taskIds":           req.TaskIDs,
		"syncKeys":          syncKeys,
		"stationId":         req.StationID,
		"strategy":          req.Strategy,
		"isCodeTask":        req.IsCodeTask,
		"mode":              req.PermissionMode,
		"model":             req.Model,
		"effort":            req.Effort,
		"sandbox":           req.Sandbox,
		"subAgent":          req.SubAgent,
		"extraNotes":        req.ExtraNotes,
		"replaceExtraNotes": req.ReplaceExtraNotes,
		"attachmentIds":     req.AttachmentIDs,
		"autoDispatchOnDep": req.AutoDispatchOnDep,
		"autoCrossReview":   req.AutoCrossReview,
		"useWorktree":       req.UseWorktree,
		"targetHostId":      targetHostID,
	}
	// Never overwrite the remote host's repository path with this host's local absolute filesystem path;
	// only pass the sentinel "__noncode__" when explicitly dispatching as a non-code task.
	// Otherwise resolve and pass repoCanonicalId so the target host maps to its own local repo clone.
	if strings.TrimSpace(req.RepoPath) == "__noncode__" {
		payload["repoPath"] = "__noncode__"
	} else if repoCID := s.resolveRepoCanonicalIDForPath(ctx, req.RepoCanonicalID, req.RepoPath); repoCID != "" {
		payload["repoCanonicalId"] = repoCID
	}
	if depID := strings.TrimSpace(req.DependsOnTaskID); depID != "" {
		payload["dependsOnTaskId"] = depID
		if depSK := s.resolveTaskSyncKey(ctx, depID, nil); depSK != "" {
			payload["dependsOnSyncKey"] = depSK
		}
	}
	if len(req.ReferenceTaskIDs) > 0 {
		payload["referenceTaskIds"] = req.ReferenceTaskIDs
		refSKs := make([]string, len(req.ReferenceTaskIDs))
		hasAnyRefSK := false
		for i, rid := range req.ReferenceTaskIDs {
			if rsk := s.resolveTaskSyncKey(ctx, rid, nil); rsk != "" {
				refSKs[i] = rsk
				hasAnyRefSK = true
			}
		}
		if hasAnyRefSK {
			payload["referenceSyncKeys"] = refSKs
		}
	}
	if len(req.TaskIDs) == 1 {
		payload["taskId"] = req.TaskIDs[0]
		if len(syncKeys) == 1 && syncKeys[0] != "" {
			payload["syncKey"] = syncKeys[0]
		}
	}
	return payload
}

func isPeerUnreachable(err error) bool {
	if err == nil {
		return false
	}
	var unreach *connect.PeerUnreachableError
	return errors.As(err, &unreach)
}

func normalizeRemoteTaskIDField(raw any, localTaskID string) any {
	localTaskID = strings.TrimSpace(localTaskID)
	if raw == nil || localTaskID == "" {
		return raw
	}
	if mp, ok := raw.(map[string]any); ok {
		cp := make(map[string]any, len(mp))
		for k, v := range mp {
			cp[k] = v
		}
		if _, has := cp["taskId"]; has {
			cp["taskId"] = localTaskID
		}
		return cp
	}
	return raw
}

// hydrateRemoteActiveCheckpoint fetches an active checkpoint from the remote owner host when a
// remote-owned needs_me task does not yet have ActiveCheckpoint hydrated locally. Offline/errors
// are silently ignored so getTaskDetail still returns the local detail cleanly.
func (s *Service) hydrateRemoteActiveCheckpoint(ctx context.Context, remote *remoteTaskOwner, tk *domain.Task) {
	if remote == nil || tk == nil || tk.ActiveCheckpoint != nil || tk.Status != domain.StatusNeedsMe {
		return
	}
	payload := map[string]any{
		"taskId":  remote.TaskID,
		"syncKey": remote.SyncKey,
	}
	resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "mobile.getTaskDetail", payload, 6*time.Second)
	if err != nil || !resp.OK || resp.Data == nil {
		return
	}
	mp, ok := resp.Data.(map[string]any)
	if !ok {
		return
	}
	var rawCP any
	if taskObj, ok := mp["task"].(map[string]any); ok && taskObj != nil {
		rawCP = taskObj["activeCheckpoint"]
	}
	if rawCP == nil {
		rawCP = mp["activeCheckpoint"]
	}
	if rawCP == nil {
		return
	}
	encoded, err := json.Marshal(rawCP)
	if err != nil {
		return
	}
	var cp domain.Checkpoint
	if err := json.Unmarshal(encoded, &cp); err != nil {
		return
	}
	if strings.TrimSpace(cp.ID) == "" && strings.TrimSpace(cp.Title) == "" && strings.TrimSpace(cp.Prompt) == "" {
		return
	}
	cp.TaskID = tk.ID
	tk.ActiveCheckpoint = &cp
}

// bestEffortAbortRemoteActiveTask notifies a remote owner host to abort an active
// (running / needs_me / queued) agent run with a short 3s timeout before closing,
// shelving, archiving, or deleting the task locally. Failures never block the local operation.
// Returns true when a remote abort RPC was sent and succeeded.
func (s *Service) bestEffortAbortRemoteActiveTask(ctx context.Context, taskID string) bool {
	remote, ok := s.resolveRemoteTaskOwner(ctx, taskID)
	if !ok || remote == nil || remote.Task == nil {
		return false
	}
	switch remote.Task.Status {
	case domain.StatusRunning, domain.StatusNeedsMe, domain.StatusQueued:
	default:
		return false
	}
	payload := map[string]any{
		"taskId":  remote.TaskID,
		"syncKey": remote.SyncKey,
	}
	resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "mobile.abortTask", payload, 3*time.Second)
	return err == nil && resp.OK
}

// markRemoteAbortedLocally clears a stale local running/needs_me/queued status after the
// remote owner host confirmed mobile.abortTask, so local ArchiveTask / DeleteTaskWithOptions
// does not fail on a stale pre-sync status guard.
func (s *Service) markRemoteAbortedLocally(ctx context.Context, taskID string) {
	if s.store == nil || strings.TrimSpace(taskID) == "" {
		return
	}
	_, _ = s.store.UpdateTask(ctx, strings.TrimSpace(taskID), func(cur *domain.Task) (bool, error) {
		switch cur.Status {
		case domain.StatusRunning, domain.StatusNeedsMe, domain.StatusQueued:
			cur.Status = domain.StatusCancelled
			cur.UpdatedAt = time.Now().UTC()
			return true, nil
		default:
			return false, nil
		}
	})
}

func (s *Service) bestEffortAbortRemoteActiveTasks(ctx context.Context, taskIDs []string) []string {
	if len(taskIDs) == 0 || connect.IsIncomingPeerRPC(ctx) {
		return nil
	}
	seen := make(map[string]struct{}, len(taskIDs))
	uniq := make([]string, 0, len(taskIDs))
	for _, id := range taskIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		uniq = append(uniq, id)
	}
	if len(uniq) == 0 {
		return nil
	}
	if len(uniq) == 1 {
		if s.bestEffortAbortRemoteActiveTask(ctx, uniq[0]) {
			return []string{uniq[0]}
		}
		return nil
	}
	bCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		aborted []string
	)
	for _, id := range uniq {
		tid := id
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s.bestEffortAbortRemoteActiveTask(bCtx, tid) {
				mu.Lock()
				aborted = append(aborted, tid)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return aborted
}

func (s *Service) handleRemoteRefreshTaskGitChanges(ctx context.Context, remote *remoteTaskOwner, forceRefresh, lean bool) (any, error) {
	payload := map[string]any{
		"taskId":       remote.TaskID,
		"syncKey":      remote.SyncKey,
		"forceRefresh": forceRefresh,
		"lean":         lean,
	}
	resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.refreshTaskGitChanges", payload, 20*time.Second)
	if err != nil {
		return nil, err
	}
	var files any
	branch := ""
	var remoteTask any
	if mp, ok := resp.Data.(map[string]any); ok {
		files = mp["files"]
		if bv, ok := mp["branch"].(string); ok {
			branch = bv
		}
		remoteTask = mp["task"]
	}
	if lean {
		var tk any
		if remoteTask != nil {
			tk = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, remoteTask)
		} else if localTk, gErr := s.store.GetTask(ctx, remote.TaskID); gErr == nil && localTk != nil {
			tk = localTk
		}
		return map[string]any{
			"files":          files,
			"branch":         branch,
			"task":           tk,
			"stateVersion":   s.sched.CurrentStateVersion(),
			"remoteHostId":   remote.OwnerHostID,
			"remoteHostName": remote.OwnerName,
		}, nil
	}
	snap, _ := s.sched.Snapshot(ctx)
	return map[string]any{
		"files":          files,
		"branch":         branch,
		"snapshot":       snap,
		"remoteHostId":   remote.OwnerHostID,
		"remoteHostName": remote.OwnerName,
	}, nil
}

func (s *Service) handleRemoteTaskDevOpsStatus(ctx context.Context, remote *remoteTaskOwner, forceRefresh, filesOnly, lean bool) (any, bool, error) {
	payload := map[string]any{
		"taskId":       remote.TaskID,
		"syncKey":      remote.SyncKey,
		"forceRefresh": forceRefresh,
		"filesOnly":    filesOnly,
		"lean":         lean,
	}
	timeout := 25 * time.Second
	if filesOnly {
		timeout = 20 * time.Second
	}
	resp, err := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.getTaskDevOpsStatus", payload, timeout)
	if err == nil {
		if filesOnly {
			var files any
			branch := ""
			var remoteTask any
			if mp, ok := resp.Data.(map[string]any); ok {
				files = mp["files"]
				if bv, ok := mp["branch"].(string); ok {
					branch = bv
				}
				remoteTask = mp["task"]
			}
			if lean {
				var tk any
				if remoteTask != nil {
					tk = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, remoteTask)
				} else if localTk, gErr := s.store.GetTask(ctx, remote.TaskID); gErr == nil && localTk != nil {
					tk = localTk
				}
				return map[string]any{
					"files":           files,
					"branch":          branch,
					"task":            tk,
					"stateVersion":    s.sched.CurrentStateVersion(),
					"remoteHostId":    remote.OwnerHostID,
					"remoteHostName":  remote.OwnerName,
					"remoteReachable": true,
				}, true, nil
			}
			snap, _ := s.sched.Snapshot(ctx)
			return map[string]any{
				"files":           files,
				"branch":          branch,
				"snapshot":        snap,
				"remoteHostId":    remote.OwnerHostID,
				"remoteHostName":  remote.OwnerName,
				"remoteReachable": true,
			}, true, nil
		}

		var devOps any
		var remoteTask any
		if mp, ok := resp.Data.(map[string]any); ok {
			devOps = mp["devOps"]
			remoteTask = mp["task"]
		}
		if lean {
			var tk any
			if remoteTask != nil {
				tk = s.normalizeRemoteTaskForLocalUI(ctx, remote.TaskID, remoteTask)
			} else if localTk, gErr := s.store.GetTask(ctx, remote.TaskID); gErr == nil && localTk != nil {
				tk = localTk
			}
			return map[string]any{
				"devOps":          devOps,
				"task":            tk,
				"stateVersion":    s.sched.CurrentStateVersion(),
				"remoteHostId":    remote.OwnerHostID,
				"remoteHostName":  remote.OwnerName,
				"remoteReachable": true,
			}, true, nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{
			"devOps":          devOps,
			"snapshot":        snap,
			"remoteHostId":    remote.OwnerHostID,
			"remoteHostName":  remote.OwnerName,
			"remoteReachable": true,
		}, true, nil
	}

	if !isPeerUnreachable(err) {
		return nil, true, err
	}

	// Owner host offline/unreachable: graceful degradation while strictly preserving synced Files.
	if filesOnly {
		var tk *domain.Task
		if s.store != nil {
			tk, _ = s.store.GetTask(ctx, remote.TaskID)
		}
		if tk == nil {
			tk = remote.Task
		}
		var files []domain.FileChange
		branch := ""
		if tk != nil {
			files = append([]domain.FileChange(nil), tk.Files...)
			branch = strings.TrimSpace(tk.BranchName)
		}
		if lean {
			return map[string]any{
				"files":           files,
				"branch":          branch,
				"task":            tk,
				"stateVersion":    s.sched.CurrentStateVersion(),
				"remoteHostId":    remote.OwnerHostID,
				"remoteHostName":  remote.OwnerName,
				"remoteReachable": false,
				"remoteError":     err.Error(),
			}, true, nil
		}
		snap, _ := s.sched.Snapshot(ctx)
		return map[string]any{
			"files":           files,
			"branch":          branch,
			"snapshot":        snap,
			"remoteHostId":    remote.OwnerHostID,
			"remoteHostName":  remote.OwnerName,
			"remoteReachable": false,
			"remoteError":     err.Error(),
		}, true, nil
	}

	// FilesOnly == false: fall back to local Yunxiao MR/pipeline query, but preserve synced Files.
	var preservedFiles []domain.FileChange
	if s.store != nil {
		if existing, gErr := s.store.GetTask(ctx, remote.TaskID); gErr == nil && existing != nil && len(existing.Files) > 0 {
			preservedFiles = append([]domain.FileChange(nil), existing.Files...)
		}
	}
	st, dErr := s.sched.GetTaskDevOpsStatus(ctx, remote.TaskID, forceRefresh)
	if len(preservedFiles) > 0 && s.store != nil {
		_, _ = s.store.UpdateTask(ctx, remote.TaskID, func(cur *domain.Task) (bool, error) {
			if len(cur.Files) == len(preservedFiles) {
				same := true
				for i := range preservedFiles {
					if cur.Files[i] != preservedFiles[i] {
						same = false
						break
					}
				}
				if same {
					return false, nil
				}
			}
			cur.Files = append([]domain.FileChange(nil), preservedFiles...)
			return true, nil
		})
	}
	if dErr != nil {
		return nil, true, dErr
	}
	if lean {
		var tk *domain.Task
		if s.store != nil {
			tk, _ = s.store.GetTask(ctx, remote.TaskID)
		}
		return map[string]any{
			"devOps":          st,
			"task":            tk,
			"stateVersion":    s.sched.CurrentStateVersion(),
			"remoteHostId":    remote.OwnerHostID,
			"remoteHostName":  remote.OwnerName,
			"remoteReachable": false,
			"remoteError":     err.Error(),
		}, true, nil
	}
	snap, _ := s.sched.Snapshot(ctx)
	return map[string]any{
		"devOps":          st,
		"snapshot":        snap,
		"remoteHostId":    remote.OwnerHostID,
		"remoteHostName":  remote.OwnerName,
		"remoteReachable": false,
		"remoteError":     err.Error(),
	}, true, nil
}

// tryForwardRunAutomationNow forwards manual execution of an automation rule over peer.runAutomationNow
// either when the rule is explicitly pinned to a remote host (rule.RunOnHostID), or when rule.RunOnHostID
// is empty and the space-wide Sync execution policy (ordered / round_robin / random / least_busy) selects
// a reachable remote desktop host. Returns handled=false when the rule should execute locally.
func (s *Service) tryForwardRunAutomationNow(ctx context.Context, ruleID, triggerReason, eventContext string) (any, bool, error) {
	if connect.IsIncomingPeerRPC(ctx) || s.store == nil || strings.TrimSpace(ruleID) == "" {
		return nil, false, nil
	}
	rule, err := s.store.GetAutomation(ctx, ruleID)
	if err != nil || rule == nil {
		return nil, false, nil
	}
	rawTargetHost := strings.TrimSpace(rule.RunOnHostID)
	var targetHostID, resolvedHostName string
	pinned := rawTargetHost != ""
	if pinned {
		var isSelf bool
		targetHostID, resolvedHostName, isSelf = s.resolveTargetHostIdentity(ctx, rawTargetHost)
		if isSelf || targetHostID == "" {
			return nil, false, nil
		}
	} else {
		ruleSyncKey := store.ComputeAutomationSyncKey(*rule)
		workKey := fmt.Sprintf("auto:%s:%d", ruleSyncKey, s.manualAutoRunSeq.Add(1))
		var isRemote bool
		targetHostID, resolvedHostName, isRemote = s.resolvePolicyTargetForWorkKey(ctx, workKey)
		if !isRemote || targetHostID == "" {
			return nil, false, nil
		}
	}
	connMgr := s.currentConnectManager()
	hostName := fallbackNonEmpty(resolvedHostName, targetHostID)
	if connMgr != nil && (hostName == "" || strings.EqualFold(hostName, targetHostID)) {
		if hn := strings.TrimSpace(connMgr.PeerHostName(ctx, targetHostID)); hn != "" {
			hostName = hn
		}
	}
	if connMgr == nil {
		if !pinned {
			return nil, false, nil
		}
		return nil, true, fmt.Errorf("该规则绑定在「%s」执行，当前离线", hostName)
	}
	payload := map[string]any{
		"id": rule.ID,
	}
	if sk := strings.TrimSpace(rule.SyncKey); sk != "" {
		payload["syncKey"] = sk
	}
	if tr := strings.TrimSpace(triggerReason); tr != "" {
		payload["triggerReason"] = tr
	}
	if ec := strings.TrimSpace(eventContext); ec != "" {
		payload["eventContext"] = ec
	}
	s.pushHotOpsToPeer(ctx, targetHostID)
	resp, callErr := s.callRemoteOwnerAction(ctx, targetHostID, "peer.runAutomationNow", payload, 35*time.Second)
	if callErr != nil {
		if errors.Is(callErr, connect.ErrPeerTargetIsSelf) {
			return nil, false, nil
		}
		var unreach *connect.PeerUnreachableError
		if errors.As(callErr, &unreach) {
			if !pinned {
				return nil, false, nil
			}
			if unreach.Reason == "connect_disabled" {
				return nil, true, fmt.Errorf("该规则绑定在「%s」执行，目标主机未开启移动直连（StarHelm Connect）", hostName)
			}
			return nil, true, fmt.Errorf("该规则绑定在「%s」执行，当前离线或未开启直连", hostName)
		}
		return nil, true, callErr
	}
	s.triggerFastPeerSyncPull()
	return resp.Data, true, nil
}

// tryForwardPolicyCodeReview forwards manual Code Review operations (triggerCodeReview, rerunCodeReview,
// generateCodeReviewBrief) to the space-wide Sync execution policy target host when online & reachable.
// Unreachable policy targets fall back cleanly to local execution; real remote errors are propagated.
func (s *Service) tryForwardPolicyCodeReview(
	ctx context.Context,
	mgr *codereview.Manager,
	mobileAction string,
	workKey string,
	payload map[string]any,
	timeout time.Duration,
) (any, bool, error) {
	if connect.IsIncomingPeerRPC(ctx) || mgr == nil {
		return nil, false, nil
	}
	targetHostID, hostName, isRemote := s.resolvePolicyTargetForWorkKey(ctx, workKey)
	if !isRemote || targetHostID == "" {
		return nil, false, nil
	}
	if s.currentConnectManager() == nil {
		return nil, false, nil
	}
	fwd := make(map[string]any, len(payload)+1)
	for k, v := range payload {
		fwd[k] = v
	}
	// Request lean list payload from peer since we rebuild the full local list after mirroring the item.
	fwd["lean"] = true
	s.pushHotOpsToPeer(ctx, targetHostID)
	resp, callErr := s.callRemoteOwnerAction(ctx, targetHostID, mobileAction, fwd, timeout)
	if callErr != nil {
		if errors.Is(callErr, connect.ErrPeerTargetIsSelf) || isPeerUnreachable(callErr) {
			return nil, false, nil
		}
		return nil, true, callErr
	}
	var itemObj any
	if mp, ok := resp.Data.(map[string]any); ok {
		itemObj = mp["item"]
	}
	if itemObj != nil && s.store != nil {
		if rawItem, mErr := json.Marshal(itemObj); mErr == nil {
			var remoteItem domain.CodeReviewItem
			if uErr := json.Unmarshal(rawItem, &remoteItem); uErr == nil && strings.TrimSpace(remoteItem.ID) != "" {
				// Preserve local CodeReviewItem.ID for the same MR so mirroring never creates duplicate rows!
				if strings.TrimSpace(remoteItem.LocalID) != "" {
					if existingLocal, _ := s.store.GetCodeReviewByMR(ctx, remoteItem.RepoID, remoteItem.RepoName, remoteItem.LocalID); existingLocal != nil && strings.TrimSpace(existingLocal.ID) != "" {
						remoteItem.ID = existingLocal.ID
					}
				}
				if strings.TrimSpace(remoteItem.ReviewerHostID) == "" {
					remoteItem.ReviewerHostID = targetHostID
				}
				_ = s.store.UpsertCodeReview(store.WithWriteOrigin(ctx, store.OriginRemoteSync), remoteItem)
				itemObj = &remoteItem
			}
		}
	}
	s.triggerFastPeerSyncPull()
	items, stats, _ := mgr.ListReviews(ctx)
	return map[string]any{
		"item":           itemObj,
		"items":          items,
		"stats":          stats,
		"remoteHostId":   targetHostID,
		"remoteHostName": fallbackNonEmpty(hostName, targetHostID),
	}, true, nil
}

// buildRemoteSplitPayload clones a split RPC JSON payload for cross-host forwarding, stripping local
// filesystem repo paths in favor of repoCanonicalId/repoCanonicalIds and attaching task syncKeys.
func (s *Service) buildRemoteSplitPayload(ctx context.Context, raw json.RawMessage, taskID string, taskIDs, mergedTaskIDs []string, repoPath string, repoPaths []string) map[string]any {
	fwd := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &fwd)
	}
	if strings.TrimSpace(taskID) != "" {
		if sk := s.resolveTaskSyncKey(ctx, taskID, nil); sk != "" {
			fwd["syncKey"] = sk
		}
	}
	if len(taskIDs) > 0 {
		sks := make([]string, len(taskIDs))
		hasSK := false
		for i, tid := range taskIDs {
			if sk := s.resolveTaskSyncKey(ctx, tid, nil); sk != "" {
				sks[i] = sk
				hasSK = true
			}
		}
		if hasSK {
			fwd["taskSyncKeys"] = sks
		}
	}
	if len(mergedTaskIDs) > 0 {
		sks := make([]string, len(mergedTaskIDs))
		hasSK := false
		for i, tid := range mergedTaskIDs {
			if sk := s.resolveTaskSyncKey(ctx, tid, nil); sk != "" {
				sks[i] = sk
				hasSK = true
			}
		}
		if hasSK {
			fwd["mergedTaskSyncKeys"] = sks
		}
	}
	delete(fwd, "repoPath")
	delete(fwd, "repoPaths")
	if cid := s.resolveRepoCanonicalIDForPath(ctx, "", repoPath); cid != "" {
		fwd["repoCanonicalId"] = cid
	}
	if len(repoPaths) > 0 {
		cids := make([]string, 0, len(repoPaths))
		for _, rp := range repoPaths {
			if cid := s.resolveRepoCanonicalIDForPath(ctx, "", rp); cid != "" {
				cids = append(cids, cid)
			}
		}
		if len(cids) > 0 {
			fwd["repoCanonicalIds"] = cids
		}
	}
	return fwd
}

// resolveLocalSplitRepoPaths maps incoming repoCanonicalId / repoCanonicalIds onto this host's local clones.
func (s *Service) resolveLocalSplitRepoPaths(ctx context.Context, repoPath, repoCanonicalID string, repoPaths, repoCanonicalIDs []string) (string, []string) {
	outPath := strings.TrimSpace(repoPath)
	if outPath == "" && strings.TrimSpace(repoCanonicalID) != "" {
		outPath = s.resolveLocalRepoPathByCanonicalID(ctx, repoCanonicalID)
	}
	outPaths := repoPaths
	if len(outPaths) == 0 && len(repoCanonicalIDs) > 0 {
		resolved := make([]string, 0, len(repoCanonicalIDs))
		for _, cid := range repoCanonicalIDs {
			if lp := s.resolveLocalRepoPathByCanonicalID(ctx, cid); lp != "" {
				resolved = append(resolved, lp)
			}
		}
		if len(resolved) > 0 {
			outPaths = resolved
		}
	}
	return outPath, outPaths
}

// tryForwardPolicySplitJobAction forwards startSplitJob / retrySplitJob to the Sync execution policy host
// (or an existing remote owner host when retrying a failed remote job), mirroring the returned job locally.
func (s *Service) tryForwardPolicySplitJobAction(
	ctx context.Context,
	mobileAction string,
	localTaskID string,
	workKey string,
	preferredRemoteHostID string,
	fwdPayload map[string]any,
	timeout time.Duration,
) (any, bool, error) {
	if connect.IsIncomingPeerRPC(ctx) || s.currentConnectManager() == nil {
		return nil, false, nil
	}
	var targetHostID, hostName string
	if strings.TrimSpace(preferredRemoteHostID) != "" {
		resID, resName, isSelf := s.resolveTargetHostIdentity(ctx, preferredRemoteHostID)
		if !isSelf && resID != "" {
			targetHostID = resID
			hostName = fallbackNonEmpty(resName, resID)
		}
	}
	if targetHostID == "" {
		polID, polName, polRemote := s.resolvePolicyTargetForWorkKey(ctx, workKey)
		if !polRemote || polID == "" {
			return nil, false, nil
		}
		targetHostID = polID
		hostName = fallbackNonEmpty(polName, polID)
	}
	s.pushHotOpsToPeer(ctx, targetHostID)
	resp, callErr := s.callRemoteOwnerAction(ctx, targetHostID, mobileAction, fwdPayload, timeout)
	if callErr != nil {
		if errors.Is(callErr, connect.ErrPeerTargetIsSelf) || isPeerUnreachable(callErr) {
			return nil, false, nil
		}
		return nil, true, callErr
	}
	var jobObj any
	if mp, ok := resp.Data.(map[string]any); ok {
		jobObj = mp["job"]
	}
	if jobObj != nil {
		if rawJob, mErr := json.Marshal(jobObj); mErr == nil {
			var remoteJob domain.SplitJob
			if uErr := json.Unmarshal(rawJob, &remoteJob); uErr == nil {
				remoteJob.TaskID = localTaskID
				if strings.TrimSpace(remoteJob.OwnerHostID) == "" {
					remoteJob.OwnerHostID = targetHostID
				}
				if strings.TrimSpace(remoteJob.TaskSyncKey) == "" {
					remoteJob.TaskSyncKey = s.resolveTaskSyncKey(ctx, localTaskID, nil)
				}
				s.sched.MirrorRemoteSplitJob(remoteJob)
				jobObj = remoteJob
			}
		}
	}
	s.triggerFastPeerSyncPull()
	return map[string]any{
		"job":            jobObj,
		"jobs":           s.sched.ListSplitJobSummaries(),
		"remoteHostId":   targetHostID,
		"remoteHostName": fallbackNonEmpty(hostName, targetHostID),
	}, true, nil
}

// mirrorRemoteCreatedTaskLocally persists a task created on a remote peer (e.g. createReleaseDeployTask,
// resumeReleaseDeploy, createReleaseRollback) into local SQLite with OriginRemoteSync so the immediately
// returned Snapshot already contains taskObj.ID and UI modals (like openDispatchModal) can open on frame 0.
func (s *Service) mirrorRemoteCreatedTaskLocally(ctx context.Context, taskObj any, targetHostID, targetHostName string) any {
	if taskObj == nil || s.store == nil {
		return taskObj
	}
	rawTask, mErr := json.Marshal(taskObj)
	if mErr != nil {
		return taskObj
	}
	var remoteTask domain.Task
	if uErr := json.Unmarshal(rawTask, &remoteTask); uErr != nil || strings.TrimSpace(remoteTask.ID) == "" {
		return taskObj
	}
	localID := ""
	if sk := strings.TrimSpace(remoteTask.SyncKey); sk != "" {
		if resolvedID, rErr := s.store.ResolveTaskIDBySyncKey(ctx, sk); rErr == nil && resolvedID != "" {
			localID = resolvedID
		}
	}
	if localID == "" {
		if existing, gErr := s.store.GetTaskMeta(ctx, remoteTask.ID); gErr == nil && existing != nil {
			localID = existing.ID
		}
	}
	remoteDisplayName := fallbackNonEmpty(targetHostName, targetHostID)
	if localID != "" {
		if existing, gErr := s.store.GetTask(ctx, localID); gErr == nil && existing != nil {
			if existing.OwnerHostID == "" {
				existing.OwnerHostID = targetHostID
				existing.OwnerHostName = remoteDisplayName
			}
			if existing.TargetHostID == "" {
				existing.TargetHostID = targetHostID
			}
			_ = s.store.SaveTask(store.WithWriteOrigin(ctx, store.OriginRemoteSync), *existing)
			return existing
		}
		if tMap, ok := taskObj.(map[string]any); ok {
			tMap["id"] = localID
		}
		return taskObj
	}
	if remoteTask.Source == "" {
		remoteTask.Source = domain.SourceLocal
	}
	if remoteTask.Status == "" {
		remoteTask.Status = domain.StatusInbox
	}
	if strings.TrimSpace(remoteTask.ExternalID) == "" {
		remoteTask.ExternalID = remoteTask.ID
	}
	remoteTask.OwnerHostID = targetHostID
	remoteTask.OwnerHostName = remoteDisplayName
	remoteTask.TargetHostID = targetHostID
	remoteTask.RepoPath = ""
	remoteTask.WorkspacePath = ""
	remoteTask.SessionID = ""
	remoteTask.ActiveRunID = ""
	if err := s.store.SaveTask(store.WithWriteOrigin(ctx, store.OriginRemoteSync), remoteTask); err == nil {
		if saved, gErr := s.store.GetTask(ctx, remoteTask.ID); gErr == nil && saved != nil {
			taskObj = saved
		}
		if s.sched != nil {
			s.sched.BumpStateVersion()
		}
	}
	return taskObj
}

// triggerRemoteAutomation forwards an event-triggered automation pinned to a remote host
// via peer.runAutomationNow, flushing hot ops first so rule edits and triggering task state are visible.
func (s *Service) triggerRemoteAutomation(ctx context.Context, rawTargetHost, ruleID, syncKey, reason string) error {
	if s == nil || connect.IsIncomingPeerRPC(ctx) || strings.TrimSpace(rawTargetHost) == "" {
		return errors.New("remote automation target unavailable")
	}
	targetHostID, _, isSelf := s.resolveTargetHostIdentity(ctx, rawTargetHost)
	if isSelf || targetHostID == "" {
		return errors.New("remote automation target resolved to self or empty")
	}
	if s.currentConnectManager() == nil {
		return errors.New("connect manager unavailable")
	}
	triggerReason := strings.TrimSpace(reason)
	eventContext := ""
	if idx := strings.IndexByte(triggerReason, '\n'); idx >= 0 {
		eventContext = strings.TrimSpace(triggerReason[idx+1:])
		triggerReason = strings.TrimSpace(triggerReason[:idx])
	}
	payload := map[string]any{
		"id": strings.TrimSpace(ruleID),
	}
	if sk := strings.TrimSpace(syncKey); sk != "" {
		payload["syncKey"] = sk
	}
	if triggerReason != "" {
		payload["triggerReason"] = triggerReason
	}
	if eventContext != "" {
		payload["eventContext"] = eventContext
	}
	s.pushHotOpsToPeer(ctx, targetHostID)
	_, err := s.callRemoteOwnerAction(ctx, targetHostID, "peer.runAutomationNow", payload, 35*time.Second)
	return err
}

func isRemoteTaskActiveOrDeliver(remote *remoteTaskOwner, deliverNow bool) bool {
	if remote == nil || remote.Task == nil {
		return false
	}
	if deliverNow {
		return true
	}
	switch remote.Task.Status {
	case domain.StatusRunning, domain.StatusNeedsMe, domain.StatusQueued, domain.StatusPaused, domain.StatusReview:
		return true
	default:
		return false
	}
}

func (s *Service) currentSyncEngine() *synceng.Engine {
	s.codeReviewMu.Lock()
	eng := s.syncEngine
	s.codeReviewMu.Unlock()
	return eng
}

func (s *Service) currentSyncStatus(ctx context.Context) *domain.SyncStatus {
	if s.syncStatusFn != nil {
		return s.syncStatusFn(ctx)
	}
	if eng := s.currentSyncEngine(); eng != nil {
		return eng.Status(ctx)
	}
	if connMgr := s.currentConnectManager(); connMgr != nil {
		return connMgr.SyncStatus(ctx)
	}
	return nil
}

// pushAttachmentBytesToRemotePeer sends attachment bytes to a remote owner peer via peer.attachBytes.
// Payloads <= 2 MiB are sent inline via dataBase64; payloads in (2 MiB, 20 MiB] are uploaded to
// Sync Space encrypted blob storage first and referenced via blobSha256 + sizeBytes (omitting dataBase64).
func (s *Service) pushAttachmentBytesToRemotePeer(
	ctx context.Context,
	targetHostID, taskID, syncKey, name, mimeType string,
	data []byte,
	blobSHA string,
	deliverNow bool,
	timeout time.Duration,
) (connectproto.MobileRPCResponse, string, error) {
	displayName := fallbackNonEmpty(strings.TrimSpace(name), "附件")
	size := int64(len(data))
	if size == 0 {
		return connectproto.MobileRPCResponse{}, "", fmt.Errorf("文件「%s」内容为空", displayName)
	}
	if size > maxPeerBlobAttachBytes {
		return connectproto.MobileRPCResponse{}, "", fmt.Errorf(
			"文件「%s」（%.1f MB）超过跨机传输 20MB 上限，请先点击「接管到本机」或使用较小文件",
			displayName, float64(size)/(1024*1024),
		)
	}
	sum := sha256.Sum256(data)
	computedSHA := hex.EncodeToString(sum[:])
	if size <= maxPeerDirectAttachBytes {
		resp, err := s.callRemoteOwnerAction(ctx, targetHostID, "peer.attachBytes", map[string]any{
			"taskId":     taskID,
			"syncKey":    syncKey,
			"name":       name,
			"mimeType":   mimeType,
			"dataBase64": base64.StdEncoding.EncodeToString(data),
			"blobSha256": computedSHA,
			"sizeBytes":  size,
			"deliverNow": deliverNow,
		}, timeout)
		return resp, computedSHA, err
	}

	syncEng := s.currentSyncEngine()
	if syncEng == nil || !syncEng.IsEnabled() {
		return connectproto.MobileRPCResponse{}, "", fmt.Errorf(
			"文件「%s」（%.1f MB）超过跨机直传 2MB 上限；开启同步空间后支持最大 20MB 跨机传输，或先点击「接管到本机」后再附加",
			displayName, float64(size)/(1024*1024),
		)
	}
	uploadTimeout := timeout
	if uploadTimeout < 30*time.Second {
		uploadTimeout = 30 * time.Second
	}
	upCtx, upCancel := context.WithTimeout(ctx, uploadTimeout)
	defer upCancel()
	if uErr := syncEng.UploadBlob(upCtx, computedSHA, data); uErr != nil {
		return connectproto.MobileRPCResponse{}, "", fmt.Errorf(
			"文件「%s」（%.1f MB）超过跨机直传 2MB 上限，同步空间中转上传失败（同步空间支持最大 20MB）：%w",
			displayName, float64(size)/(1024*1024), uErr,
		)
	}
	resp, err := s.callRemoteOwnerAction(ctx, targetHostID, "peer.attachBytes", map[string]any{
		"taskId":     taskID,
		"syncKey":    syncKey,
		"name":       name,
		"mimeType":   mimeType,
		"blobSha256": computedSHA,
		"sizeBytes":  size,
		"deliverNow": deliverNow,
	}, timeout)
	return resp, computedSHA, err
}

func (s *Service) forwardLocalFileToRemotePeer(ctx context.Context, remote *remoteTaskOwner, localPath string, deliverNow bool) (any, error) {
	fi, err := os.Stat(localPath)
	if err != nil {
		return nil, err
	}
	if fi.IsDir() {
		return nil, errors.New("不能附加目录")
	}
	displayName := filepath.Base(localPath)
	if fi.Size() <= 0 {
		return nil, fmt.Errorf("文件「%s」内容为空", displayName)
	}
	if fi.Size() > maxPeerBlobAttachBytes {
		return nil, fmt.Errorf("文件「%s」（%.1f MB）超过跨机传输 20MB 上限，请先点击「接管到本机」或使用较小文件", displayName, float64(fi.Size())/(1024*1024))
	}
	if fi.Size() > maxPeerDirectAttachBytes {
		if syncEng := s.currentSyncEngine(); syncEng == nil || !syncEng.IsEnabled() {
			return nil, fmt.Errorf("文件「%s」（%.1f MB）超过跨机直传 2MB 上限；开启同步空间后支持最大 20MB 跨机传输，或先点击「接管到本机」后再附加", displayName, float64(fi.Size())/(1024*1024))
		}
	}
	data, err := os.ReadFile(localPath)
	if err != nil {
		return nil, err
	}
	ext := strings.ToLower(filepath.Ext(localPath))
	mt := mime.TypeByExtension(ext)
	if mt == "" {
		mt = "application/octet-stream"
	}
	resp, _, err := s.pushAttachmentBytesToRemotePeer(ctx, remote.OwnerHostID, remote.TaskID, remote.SyncKey, displayName, mt, data, "", deliverNow, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if mp, ok := resp.Data.(map[string]any); ok {
		return mp["attachment"], nil
	}
	return resp.Data, nil
}

// bestEffortPeerHandoffPrepare coordinates with an online remote owner host via peer.handoffPrepare
// (20s timeout) so the owner pauses any active turn and uploads the freshest workspace delta right
// before this host executes HandoffTaskToLocal.
// Returns (prepared, ownerOnline, err): when ownerOnline is true and err != nil, the caller should
// abort handoff (unless forceWithoutDelta is explicitly set) rather than silently stranding Peer B's
// uncommitted work. Offline owners return (false, false, nil) so offline handoff with existing valid
// delta continues cleanly.
func (s *Service) bestEffortPeerHandoffPrepare(ctx context.Context, taskID string) (prepared bool, ownerOnline bool, err error) {
	remote, ok := s.resolveRemoteTaskOwner(ctx, taskID)
	if !ok || remote == nil {
		return false, false, nil
	}
	// Check sync status to see whether the owner peer is online and reachable via Connect.
	if st := s.currentSyncStatus(ctx); st != nil && len(st.Peers) > 0 {
		for _, p := range st.Peers {
			if strings.EqualFold(strings.TrimSpace(p.HostID), remote.OwnerHostID) {
				if !p.Online || (p.ConnectEnabled != nil && !*p.ConnectEnabled) {
					return false, false, nil
				}
				ownerOnline = true
				break
			}
		}
	}
	payload := map[string]any{
		"taskId":  remote.TaskID,
		"syncKey": remote.SyncKey,
	}
	resp, callErr := s.callRemoteOwnerAction(ctx, remote.OwnerHostID, "peer.handoffPrepare", payload, 20*time.Second)
	if callErr != nil {
		return false, ownerOnline, callErr
	}
	if !resp.OK {
		msg := strings.TrimSpace(resp.Error)
		if msg == "" {
			msg = "peer.handoffPrepare failed"
		}
		return false, true, errors.New(msg)
	}
	// Persist the returned workspace delta projection locally under OriginRemoteSync so HandoffTaskToLocal
	// sees the fresh blob immediately without waiting for the next mailbox poll tick.
	mp, ok := resp.Data.(map[string]any)
	if !ok || s.store == nil {
		return true, true, nil
	}
	blobSHA, _ := mp["blobSHA256"].(string)
	baseCommit, _ := mp["baseCommitSHA"].(string)
	canonRepoID, _ := mp["repoCanonicalId"].(string)
	hCtx, _ := mp["handoffContext"].(string)
	syncKey, _ := mp["syncKey"].(string)
	if strings.TrimSpace(syncKey) == "" {
		syncKey = remote.SyncKey
	}
	if strings.TrimSpace(syncKey) == "" || (strings.TrimSpace(blobSHA) == "" && strings.TrimSpace(hCtx) == "") {
		return true, true, nil
	}
	now := time.Now().UTC()
	runID := ""
	if remote.Task != nil {
		runID = strings.TrimSpace(remote.Task.ActiveRunID)
	}
	if runID == "" {
		runID = "handoff_" + remote.TaskID
	}
	var stationID domain.StationID
	repoName := ""
	branchName := ""
	phase := ""
	if remote.Task != nil {
		stationID = remote.Task.StationID
		repoName = remote.Task.RepoLabel
		branchName = remote.Task.BranchName
		phase = remote.Task.Phase
	}
	rCtx := store.WithWriteOrigin(ctx, store.OriginRemoteSync)
	_ = s.store.UpsertTaskRun(rCtx, domain.TaskRunProjection{
		RunID:           runID,
		SyncKey:         strings.TrimSpace(syncKey),
		OwnerHostID:     remote.OwnerHostID,
		OwnerHostName:   remote.OwnerName,
		Status:          domain.StatusPaused,
		Phase:           phase,
		StationID:       stationID,
		RepoCanonicalID: strings.TrimSpace(canonRepoID),
		RepoName:        repoName,
		BranchName:      branchName,
		BaseCommitSHA:   strings.TrimSpace(baseCommit),
		DeltaBlobSHA256: strings.TrimSpace(blobSHA),
		HandoffContext:  strings.TrimSpace(hCtx),
		HeartbeatAt:     now,
		UpdatedAt:       now,
	})
	return true, true, nil
}

// =========================================================================
// Multi-Host One-Click Update (Check + Peer Direct / Mailbox Fallback + Self)
// =========================================================================

type MultiHostPeerUpdateInfo struct {
	HostID              string     `json:"hostId"`
	HostName            string     `json:"hostName"`
	Role                string     `json:"role"`
	IsSelf              bool       `json:"isSelf"`
	Online              bool       `json:"online"`
	ConnectEnabled      bool       `json:"connectEnabled"`
	AppVersion           string     `json:"appVersion"`
	NeedsUpdate          bool       `json:"needsUpdate"`
	SupportsRemoteUpdate bool       `json:"supportsRemoteUpdate"`
	RemoteUpdateHint     string     `json:"remoteUpdateHint,omitempty"`
	ActiveRuns           int        `json:"activeRuns"`
	LastHeartbeat        *time.Time `json:"lastHeartbeat,omitempty"`
	UpdateState          string     `json:"updateState,omitempty"`
	UpdateProgress       int        `json:"updateProgress,omitempty"`
	UpdateTargetVersion  string     `json:"updateTargetVersion,omitempty"`
	UpdateError          string     `json:"updateError,omitempty"`
	UpdateUpdatedAt      *time.Time `json:"updateUpdatedAt,omitempty"`
}

type MultiHostUpdateCheckResult struct {
	CurrentVersion       string                    `json:"currentVersion"`
	LatestVersion        string                    `json:"latestVersion"`
	ReleaseName          string                    `json:"releaseName,omitempty"`
	ReleaseNotes         string                    `json:"releaseNotes,omitempty"`
	ReleaseURL           string                    `json:"releaseUrl,omitempty"`
	HasUpdate            bool                      `json:"hasUpdate"`
	CheckedAt            time.Time                 `json:"checkedAt"`
	HasAnyUpdate         bool                      `json:"hasAnyUpdate"`
	UpdatableCount       int                       `json:"updatableCount"`
	RemoteUpdatableCount int                       `json:"remoteUpdatableCount"`
	SelfNeedsUpdate      bool                      `json:"selfNeedsUpdate"`
	SyncEnabled          bool                      `json:"syncEnabled"`
	CheckWarning         string                    `json:"checkWarning,omitempty"`
	FromCache            bool                      `json:"fromCache,omitempty"`
	Peers                []MultiHostPeerUpdateInfo `json:"peers"`
}

type MultiHostPeerTriggerResult struct {
	HostID        string     `json:"hostId"`
	HostName      string     `json:"hostName"`
	Accepted      bool       `json:"accepted"`
	Busy          bool       `json:"busy,omitempty"`
	ActiveRuns    int        `json:"activeRuns,omitempty"`
	AlreadyLatest bool       `json:"alreadyLatest,omitempty"`
	Channel       string     `json:"channel,omitempty"` // local | connect | sync_mailbox | unsupported
	Status        string     `json:"status,omitempty"`  // downloading | busy | queued_mailbox | up_to_date | unsupported_version | failed
	TargetVersion string     `json:"targetVersion,omitempty"`
	RequestID     string     `json:"requestId,omitempty"`
	ExpiresAt     *time.Time `json:"expiresAt,omitempty"`
	Message       string     `json:"message,omitempty"`
	Error         string     `json:"error,omitempty"`
}

type MultiHostBatchUpdateResult struct {
	TargetVersion string                       `json:"targetVersion"`
	IncludeSelf   bool                         `json:"includeSelf"`
	AcceptedCount int                          `json:"acceptedCount"`
	BusyCount     int                          `json:"busyCount"`
	FailedCount   int                          `json:"failedCount"`
	MailboxCount  int                          `json:"mailboxCount"`
	Results       []MultiHostPeerTriggerResult `json:"results"`
}

const (
	minRemoteAutoUpdateVersion = "v0.1.223"
	updaterServiceCacheTTL     = 60 * time.Second
)

func peerSupportsRemoteAutoUpdate(appVersion string) (bool, string) {
	ver := strings.TrimSpace(appVersion)
	if ver != "" && updater.CompareVersions(ver, minRemoteAutoUpdateVersion) < 0 {
		return false, "当前版本暂不支持远程自动升级，请先在该电脑手动升级到 v0.1.223+"
	}
	return true, ""
}

func normalizeSemverTag(v string) string {
	s := strings.TrimSpace(v)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	return s
}

func (s *Service) rememberUpdaterCheck(res updater.CheckResult) {
	s.updCacheMu.Lock()
	s.lastUpdCheck = res
	s.lastUpdCheckAt = time.Now()
	s.updCacheMu.Unlock()
}

func (s *Service) lastKnownUpdaterCheck() (updater.CheckResult, bool) {
	s.updCacheMu.RLock()
	if !s.lastUpdCheckAt.IsZero() {
		res := s.lastUpdCheck
		s.updCacheMu.RUnlock()
		return res, true
	}
	s.updCacheMu.RUnlock()
	if s.upd != nil {
		return s.upd.LastCachedCheck()
	}
	return updater.CheckResult{}, false
}

func (s *Service) runUpdaterCheck(ctx context.Context) (updater.CheckResult, error) {
	return s.runUpdaterCheckCached(ctx, true)
}

func (s *Service) runUpdaterCheckCached(ctx context.Context, forceRefresh bool) (updater.CheckResult, error) {
	if s.updCheckFn != nil {
		if !forceRefresh {
			s.updCacheMu.RLock()
			if !s.lastUpdCheckAt.IsZero() && time.Since(s.lastUpdCheckAt) < updaterServiceCacheTTL {
				cached := s.lastUpdCheck
				s.updCacheMu.RUnlock()
				return cached, nil
			}
			s.updCacheMu.RUnlock()
		}
		res, err := s.updCheckFn(ctx)
		if err == nil {
			s.rememberUpdaterCheck(res)
		}
		return res, err
	}
	if s.upd == nil {
		return updater.CheckResult{}, errors.New("更新服务未初始化")
	}
	res, err := s.upd.CheckCached(ctx, forceRefresh)
	if err == nil {
		s.rememberUpdaterCheck(res)
	}
	return res, err
}

func fallbackCheckResultFromPeers(curVer string, st *domain.SyncStatus) updater.CheckResult {
	cur := normalizeSemverTag(curVer)
	best := cur
	consider := func(raw string) {
		v := normalizeSemverTag(raw)
		if v == "" {
			return
		}
		if best == "" || updater.CompareVersions(v, best) > 0 {
			best = v
		}
	}
	if st != nil {
		for _, p := range st.Peers {
			consider(p.AppVersion)
			consider(p.UpdateTargetVersion)
		}
	}
	return updater.CheckResult{
		CurrentVersion: cur,
		LatestVersion:  best,
		HasUpdate:      best != "" && cur != "" && updater.CompareVersions(best, cur) > 0,
	}
}

func (s *Service) runUpdaterDownloadAndInstall(ctx context.Context, onProgress func(updater.ProgressEvent)) (updater.ApplyResult, error) {
	return s.runUpdaterDownloadAndInstallForVersion(ctx, "", onProgress)
}

func (s *Service) runUpdaterDownloadAndInstallForVersion(ctx context.Context, targetVersion string, onProgress func(updater.ProgressEvent)) (updater.ApplyResult, error) {
	if s.updDownloadInstallForVersionFn != nil {
		return s.updDownloadInstallForVersionFn(ctx, targetVersion, onProgress)
	}
	if s.updDownloadInstallFn != nil {
		return s.updDownloadInstallFn(ctx, onProgress)
	}
	if s.upd == nil {
		return updater.ApplyResult{}, errors.New("更新服务未初始化")
	}
	return s.upd.DownloadAndInstallForVersion(ctx, targetVersion, onProgress)
}

func (s *Service) countLocalActiveRuns(ctx context.Context) int {
	if s.store == nil {
		return 0
	}
	tasks, err := listTasksByStatusesFast(ctx, s.store, domain.StatusRunning, domain.StatusNeedsMe)
	if err != nil {
		return 0
	}
	selfID := s.currentSelfHostID(ctx)
	count := 0
	for _, t := range tasks {
		if t.Status != domain.StatusRunning && t.Status != domain.StatusNeedsMe {
			continue
		}
		owner := strings.TrimSpace(t.OwnerHostID)
		if owner != "" && selfID != "" && !strings.EqualFold(owner, selfID) {
			continue
		}
		count++
	}
	return count
}

func (s *Service) reportSelfUpdateProgress(state, targetVersion, errMsg string, progress int) {
	now := time.Now().UTC()
	normState := strings.TrimSpace(state)
	normTarget := strings.TrimSpace(targetVersion)
	normErr := strings.TrimSpace(errMsg)
	s.selfUpdMu.Lock()
	s.selfUpdState = normState
	s.selfUpdProgress = progress
	if normTarget != "" {
		s.selfUpdTargetVer = normTarget
	}
	s.selfUpdError = normErr
	s.selfUpdUpdatedAt = now
	s.selfUpdMu.Unlock()

	if syncEng := s.currentSyncEngine(); syncEng != nil {
		if strings.EqualFold(normState, "restarting") {
			syncEng.SetSelfUpdateProgressState(normState, normTarget, normErr, progress)
			pubCtx, pubCancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = syncEng.PublishProfileNow(pubCtx)
			pubCancel()
		} else {
			syncEng.SetSelfUpdateProgress(normState, normTarget, normErr, progress)
		}
	}
}

func (s *Service) selfUpdateSnapshot() (inFlight bool, state string, progress int, targetVer, errMsg string, updatedAt time.Time) {
	s.selfUpdMu.Lock()
	defer s.selfUpdMu.Unlock()
	return s.selfUpdInFlight, s.selfUpdState, s.selfUpdProgress, s.selfUpdTargetVer, s.selfUpdError, s.selfUpdUpdatedAt
}

// GetSelfUpdateStatus returns this host's current self-update progress and version for peer queries.
func (s *Service) GetSelfUpdateStatus(ctx context.Context) map[string]any {
	inFlight, state, progress, targetVer, errMsg, updatedAt := s.selfUpdateSnapshot()
	activeRuns := s.countLocalActiveRuns(ctx)
	if strings.EqualFold(strings.TrimSpace(state), "busy") && activeRuns == 0 && !inFlight {
		s.reportSelfUpdateProgress("idle", targetVer, "", 0)
		inFlight, state, progress, targetVer, errMsg, updatedAt = s.selfUpdateSnapshot()
	}
	if state == "" {
		state = "idle"
	}
	out := map[string]any{
		"hostId":              s.currentSelfHostID(ctx),
		"appVersion":          buildinfo.Version,
		"inFlight":            inFlight,
		"activeRuns":          activeRuns,
		"updateState":         state,
		"updateProgress":      progress,
		"updateTargetVersion": targetVer,
		"updateError":         errMsg,
	}
	if !updatedAt.IsZero() {
		out["updateUpdatedAt"] = updatedAt
	}
	return out
}

func mapProgressStageToSyncState(stage string) string {
	switch strings.ToLower(strings.TrimSpace(stage)) {
	case "downloading":
		return "downloading"
	case "verifying", "extracting", "installing", "done":
		return "installing"
	case "error":
		return "failed"
	default:
		return "downloading"
	}
}

// StartControlledSelfUpdate triggers an async, mutex-protected self-update on this host.
// When local active runs exist and !force, it declines cleanly with busy=true so the caller can decide.
func (s *Service) StartControlledSelfUpdate(ctx context.Context, targetVersion string, force bool, triggerSource string) map[string]any {
	targetVersion = strings.TrimSpace(targetVersion)
	activeRuns := s.countLocalActiveRuns(ctx)
	if activeRuns > 0 && !force {
		return map[string]any{
			"accepted":   false,
			"busy":       true,
			"activeRuns": activeRuns,
			"status":     "busy",
			"message":    fmt.Sprintf("本机有 %d 个运行中任务，为防中断未自动升级（可选择强制更新）", activeRuns),
		}
	}
	curVer := strings.TrimSpace(buildinfo.Version)
	if targetVersion != "" && !force && curVer != "" && updater.CompareVersions(curVer, targetVersion) >= 0 {
		return map[string]any{
			"accepted":       true,
			"alreadyLatest":  true,
			"status":         "up_to_date",
			"currentVersion": curVer,
			"targetVersion":  targetVersion,
			"message":        fmt.Sprintf("当前版本 v%s 已是最新", strings.TrimPrefix(curVer, "v")),
		}
	}

	s.selfUpdMu.Lock()
	if s.selfUpdInFlight {
		curState := s.selfUpdState
		curProg := s.selfUpdProgress
		curTarget := s.selfUpdTargetVer
		s.selfUpdMu.Unlock()
		return map[string]any{
			"accepted":          true,
			"alreadyInProgress": true,
			"status":            curState,
			"progress":          curProg,
			"targetVersion":     curTarget,
			"message":           "更新已在进行中",
		}
	}
	s.selfUpdInFlight = true
	s.selfUpdState = "downloading"
	s.selfUpdProgress = 5
	s.selfUpdTargetVer = targetVersion
	s.selfUpdError = ""
	s.selfUpdUpdatedAt = time.Now().UTC()
	s.selfUpdMu.Unlock()

	// Synchronously flush initial downloading state to profile.enc before spawning goroutine.
	if syncEng := s.currentSyncEngine(); syncEng != nil {
		syncEng.SetSelfUpdateProgress("downloading", targetVersion, "", 5)
	}
	if s.ctrl != nil {
		s.ctrl.PushEvent("update:progress", updater.ProgressEvent{
			Stage:   "downloading",
			Percent: 5,
			Message: "收到升级指令，正在连接 GitHub 下载更新...",
		})
	}

	go func() {
		defer func() {
			s.selfUpdMu.Lock()
			if s.selfUpdState != "restarting" {
				s.selfUpdInFlight = false
			}
			s.selfUpdMu.Unlock()
		}()

		uCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()

		res, err := s.runUpdaterDownloadAndInstallForVersion(uCtx, targetVersion, func(ev updater.ProgressEvent) {
			pct := ev.Percent
			if pct < 5 && ev.Stage == "downloading" {
				pct = 5
			}
			if pct > 99 && ev.Stage != "done" {
				pct = 99
			}
			s.reportSelfUpdateProgress(mapProgressStageToSyncState(ev.Stage), targetVersion, "", pct)
			if s.ctrl != nil {
				s.ctrl.PushEvent("update:progress", ev)
			}
		})
		if err != nil {
			s.selfUpdMu.Lock()
			s.selfUpdInFlight = false
			s.selfUpdMu.Unlock()
			s.reportSelfUpdateProgress("failed", targetVersion, err.Error(), 0)
			if s.ctrl != nil {
				s.ctrl.PushEvent("update:progress", updater.ProgressEvent{
					Stage:   "error",
					Percent: 0,
					Message: "更新失败：" + err.Error(),
				})
			}
			return
		}
		if res.NeedExit {
			s.reportSelfUpdateProgress("restarting", targetVersion, "", 100)
			if s.ctrl != nil {
				s.ctrl.PushEvent("update:progress", updater.ProgressEvent{
					Stage:   "done",
					Percent: 100,
					Message: "更新就绪，正在重启星舵...",
				})
			}
			if s.updQuitFn != nil {
				s.updQuitFn()
				return
			}
			if s.sched != nil {
				qCtx, qCancel := context.WithTimeout(context.Background(), 6*time.Second)
				s.sched.PrepareQuit(qCtx, true)
				qCancel()
			}
			if s.ctrl != nil {
				s.ctrl.ForceQuit()
			}
			return
		}
		s.selfUpdMu.Lock()
		s.selfUpdInFlight = false
		s.selfUpdMu.Unlock()
		if !res.Started && targetVersion != "" && updater.CompareVersions(buildinfo.Version, targetVersion) < 0 {
			verLabel := strings.TrimPrefix(strings.TrimPrefix(targetVersion, "v"), "V")
			errMsg := fmt.Sprintf("未获取到目标版本 v%s 的安装包，请稍后重试", verLabel)
			s.reportSelfUpdateProgress("failed", targetVersion, errMsg, 0)
			if s.ctrl != nil {
				s.ctrl.PushEvent("update:progress", updater.ProgressEvent{
					Stage:   "error",
					Percent: 0,
					Message: errMsg,
				})
			}
			return
		}
		s.reportSelfUpdateProgress("idle", targetVersion, "", 100)
	}()

	return map[string]any{
		"accepted":      true,
		"busy":          false,
		"status":        "downloading",
		"progress":      5,
		"targetVersion": targetVersion,
		"source":        triggerSource,
		"message":       "已启动下载并安装更新",
	}
}

// HandleRemoteUpdateCommand executes a remote update instruction delivered via the encrypted Sync Mailbox.
func (s *Service) HandleRemoteUpdateCommand(ctx context.Context, cmd domain.RemoteUpdateCommand) {
	if s == nil {
		return
	}
	now := time.Now().UTC()
	if !cmd.ExpiresAt.IsZero() && now.After(cmd.ExpiresAt.UTC()) {
		return
	}
	selfID := s.currentSelfHostID(ctx)
	targetID := strings.TrimSpace(cmd.TargetHostID)
	if selfID != "" && targetID != "" && !strings.EqualFold(targetID, selfID) {
		return
	}
	reqID := strings.TrimSpace(cmd.RequestID)
	if reqID != "" {
		s.selfUpdMu.Lock()
		if s.selfUpdSeenReqIDs == nil {
			s.selfUpdSeenReqIDs = make(map[string]time.Time)
		}
		for k, ts := range s.selfUpdSeenReqIDs {
			if now.Sub(ts) > 2*time.Hour {
				delete(s.selfUpdSeenReqIDs, k)
			}
		}
		if _, dup := s.selfUpdSeenReqIDs[reqID]; dup {
			s.selfUpdMu.Unlock()
			return
		}
		s.selfUpdSeenReqIDs[reqID] = now
		s.selfUpdMu.Unlock()
	}

	res := s.StartControlledSelfUpdate(ctx, cmd.TargetVersion, cmd.Force, "sync_mailbox")
	if busy, _ := res["busy"].(bool); busy {
		msg, _ := res["message"].(string)
		s.reportSelfUpdateProgress("busy", cmd.TargetVersion, msg, 0)
	}
}

func (s *Service) checkMultiHostUpdates(ctx context.Context, pollOnly, forceRefresh bool) (MultiHostUpdateCheckResult, error) {
	syncEng := s.currentSyncEngine()
	connMgr := s.currentConnectManager()
	if syncEng != nil && (pollOnly || forceRefresh) {
		pCtx, pCancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		syncEng.RefreshPeerProfiles(pCtx)
		pCancel()
	}
	st := s.currentSyncStatus(ctx)

	var (
		chk          updater.CheckResult
		checkWarning string
		fromCache    bool
	)
	if pollOnly {
		if cached, ok := s.lastKnownUpdaterCheck(); ok {
			chk = cached
			fromCache = true
		} else {
			chk = fallbackCheckResultFromPeers(buildinfo.Version, st)
			fromCache = true
		}
	} else {
		cCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		var err error
		chk, err = s.runUpdaterCheckCached(cCtx, forceRefresh)
		if err != nil {
			if cached, ok := s.lastKnownUpdaterCheck(); ok {
				chk = cached
				fromCache = true
				checkWarning = err.Error()
			} else {
				fallback := fallbackCheckResultFromPeers(buildinfo.Version, st)
				if fallback.LatestVersion != "" || fallback.CurrentVersion != "" {
					chk = fallback
					fromCache = true
					checkWarning = err.Error()
				} else {
					return MultiHostUpdateCheckResult{}, err
				}
			}
		}
	}

	now := time.Now().UTC()
	curVer := strings.TrimSpace(chk.CurrentVersion)
	if curVer == "" {
		curVer = strings.TrimSpace(buildinfo.Version)
	}
	latestVer := strings.TrimSpace(chk.LatestVersion)

	selfHostID := s.currentSelfHostID(ctx)
	selfHostName := ""
	if st != nil {
		if strings.TrimSpace(st.HostID) != "" {
			selfHostID = strings.TrimSpace(st.HostID)
		}
		selfHostName = strings.TrimSpace(st.HostName)
	}
	if selfHostName == "" {
		if hn, hErr := os.Hostname(); hErr == nil {
			selfHostName = strings.TrimSpace(hn)
		}
	}
	if selfHostName == "" {
		selfHostName = "本机"
	}

	peerByID := make(map[string]domain.SyncPeerProfile)
	if st != nil {
		for _, p := range st.Peers {
			if hid := strings.TrimSpace(p.HostID); hid != "" {
				peerByID[strings.ToLower(hid)] = p
			}
		}
	}

	selfInFlight, selfUpdState, selfUpdProg, selfUpdTarget, selfUpdErr, selfUpdAt := s.selfUpdateSnapshot()
	selfActiveRuns := s.countLocalActiveRuns(ctx)
	if strings.EqualFold(strings.TrimSpace(selfUpdState), "busy") && selfActiveRuns == 0 && !selfInFlight {
		s.reportSelfUpdateProgress("idle", selfUpdTarget, "", 0)
		selfInFlight, selfUpdState, selfUpdProg, selfUpdTarget, selfUpdErr, selfUpdAt = s.selfUpdateSnapshot()
	}
	selfConnectEnabled := s.connectEnabledForSync()

	peers := make([]MultiHostPeerUpdateInfo, 0)
	seen := make(map[string]bool)

	addDesktopEntry := func(hostID, hostName string, isSelf bool, prof *domain.SyncPeerProfile) {
		lk := strings.ToLower(strings.TrimSpace(hostID))
		if lk != "" {
			if seen[lk] {
				return
			}
			seen[lk] = true
		}
		info := MultiHostPeerUpdateInfo{
			HostID:   strings.TrimSpace(hostID),
			HostName: strings.TrimSpace(hostName),
			Role:     domain.SyncRoleDesktopAdmin,
			IsSelf:   isSelf,
		}
		if info.HostName == "" {
			info.HostName = info.HostID
		}
		if isSelf {
			info.Online = true
			info.ConnectEnabled = selfConnectEnabled
			info.AppVersion = curVer
			info.SupportsRemoteUpdate = true
			info.ActiveRuns = selfActiveRuns
			info.UpdateState = selfUpdState
			info.UpdateProgress = selfUpdProg
			info.UpdateTargetVersion = selfUpdTarget
			info.UpdateError = selfUpdErr
			if !selfUpdAt.IsZero() {
				tCopy := selfUpdAt
				info.UpdateUpdatedAt = &tCopy
			}
			if latestVer != "" && curVer != "" {
				info.NeedsUpdate = updater.CompareVersions(curVer, latestVer) < 0
			} else {
				info.NeedsUpdate = chk.HasUpdate
			}
		} else if prof != nil {
			if strings.TrimSpace(prof.HostName) != "" {
				info.HostName = strings.TrimSpace(prof.HostName)
			}
			info.Online = prof.Online
			info.ConnectEnabled = prof.ConnectEnabled != nil && *prof.ConnectEnabled
			info.AppVersion = strings.TrimSpace(prof.AppVersion)
			info.SupportsRemoteUpdate, info.RemoteUpdateHint = peerSupportsRemoteAutoUpdate(info.AppVersion)
			info.ActiveRuns = prof.ActiveRuns
			if !prof.LastHeartbeat.IsZero() {
				tCopy := prof.LastHeartbeat
				info.LastHeartbeat = &tCopy
			}
			info.UpdateState = strings.TrimSpace(prof.UpdateState)
			info.UpdateProgress = prof.UpdateProgress
			info.UpdateTargetVersion = strings.TrimSpace(prof.UpdateTargetVersion)
			info.UpdateError = strings.TrimSpace(prof.UpdateError)
			if !prof.UpdateUpdatedAt.IsZero() {
				tCopy := prof.UpdateUpdatedAt
				info.UpdateUpdatedAt = &tCopy
			}
			if latestVer != "" && info.AppVersion != "" {
				info.NeedsUpdate = updater.CompareVersions(info.AppVersion, latestVer) < 0
			}
		} else {
			info.SupportsRemoteUpdate = true
		}
		peers = append(peers, info)
	}

	if st != nil {
		for _, m := range st.Members {
			if strings.TrimSpace(m.Role) != domain.SyncRoleDesktopAdmin {
				continue
			}
			isSelf := selfHostID != "" && strings.EqualFold(strings.TrimSpace(m.HostID), selfHostID)
			var profPtr *domain.SyncPeerProfile
			if p, ok := peerByID[strings.ToLower(strings.TrimSpace(m.HostID))]; ok {
				pCopy := p
				profPtr = &pCopy
			}
			addDesktopEntry(m.HostID, m.HostName, isSelf, profPtr)
		}
		// Include any desktop peers present in heartbeats even if members list is empty or lags briefly.
		for _, p := range st.Peers {
			if strings.TrimSpace(p.HostID) == "" {
				continue
			}
			if strings.TrimSpace(p.Role) != "" && strings.TrimSpace(p.Role) != domain.SyncRoleDesktopAdmin {
				continue
			}
			isSelf := selfHostID != "" && strings.EqualFold(strings.TrimSpace(p.HostID), selfHostID)
			pCopy := p
			addDesktopEntry(p.HostID, p.HostName, isSelf, &pCopy)
		}
	}
	// Always ensure self is included in the result list.
	if selfHostID == "" || !seen[strings.ToLower(selfHostID)] {
		addDesktopEntry(selfHostID, selfHostName, true, nil)
	}

	activeRunsKnown := make([]bool, len(peers))
	for i := range peers {
		if peers[i].IsSelf {
			activeRunsKnown[i] = true
		}
	}

	// Probe live download/install progress directly from online Connect peers via peer.getSelfUpdateStatus
	// so the progress bar tracks real-time download % (instead of waiting on periodic mailbox profile sync).
	if connMgr != nil && len(peers) > 1 {
		var wg sync.WaitGroup
		for i := range peers {
			p := &peers[i]
			if p.IsSelf || !p.Online || !p.ConnectEnabled || !p.SupportsRemoteUpdate || p.HostID == "" {
				continue
			}
			activeSt := strings.ToLower(strings.TrimSpace(p.UpdateState))
			shouldProbe := pollOnly || forceRefresh || p.NeedsUpdate ||
				activeSt == "downloading" || activeSt == "installing" || activeSt == "restarting" || activeSt == "busy"
			if !shouldProbe {
				continue
			}
			wg.Add(1)
			go func(idx int, hostID string) {
				defer wg.Done()
				qCtx, qCancel := context.WithTimeout(ctx, 2500*time.Millisecond)
				defer qCancel()
				resp, callErr := connMgr.CallPeerAction(qCtx, hostID, "peer.getSelfUpdateStatus", nil, "")
				if callErr != nil || !resp.OK {
					return
				}
				mp, ok := resp.Data.(map[string]any)
				if !ok || mp == nil {
					return
				}
				target := &peers[idx]
				if av, ok := mp["appVersion"].(string); ok && strings.TrimSpace(av) != "" {
					target.AppVersion = strings.TrimSpace(av)
					target.SupportsRemoteUpdate, target.RemoteUpdateHint = peerSupportsRemoteAutoUpdate(target.AppVersion)
					if latestVer != "" {
						target.NeedsUpdate = updater.CompareVersions(target.AppVersion, latestVer) < 0
					}
				}
				if fv, ok := mp["activeRuns"].(float64); ok {
					target.ActiveRuns = int(fv)
					activeRunsKnown[idx] = true
				} else if iv, ok := mp["activeRuns"].(int); ok {
					target.ActiveRuns = iv
					activeRunsKnown[idx] = true
				}
				if us, ok := mp["updateState"].(string); ok && strings.TrimSpace(us) != "" {
					target.UpdateState = strings.TrimSpace(us)
				}
				if fv, ok := mp["updateProgress"].(float64); ok {
					target.UpdateProgress = int(fv)
				} else if iv, ok := mp["updateProgress"].(int); ok {
					target.UpdateProgress = iv
				}
				if tv, ok := mp["updateTargetVersion"].(string); ok && strings.TrimSpace(tv) != "" {
					target.UpdateTargetVersion = strings.TrimSpace(tv)
				}
				if ue, ok := mp["updateError"].(string); ok {
					target.UpdateError = strings.TrimSpace(ue)
				}
				if tsStr, ok := mp["updateUpdatedAt"].(string); ok && strings.TrimSpace(tsStr) != "" {
					if parsed, pErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(tsStr)); pErr == nil {
						target.UpdateUpdatedAt = &parsed
					}
				}
			}(i, p.HostID)
		}
		wg.Wait()
	}

	for i := range peers {
		decayPeerUpdateState(&peers[i], now, activeRunsKnown[i])
	}

	updatableCount := 0
	remoteUpdatableCount := 0
	selfNeedsUpdate := false
	for _, p := range peers {
		if p.NeedsUpdate {
			updatableCount++
			if p.IsSelf {
				selfNeedsUpdate = true
			} else {
				remoteUpdatableCount++
			}
		}
	}

	return MultiHostUpdateCheckResult{
		CurrentVersion:       curVer,
		LatestVersion:        latestVer,
		ReleaseName:          chk.ReleaseName,
		ReleaseNotes:         chk.ReleaseNotes,
		ReleaseURL:           chk.ReleaseURL,
		HasUpdate:            chk.HasUpdate,
		CheckedAt:            now,
		HasAnyUpdate:         updatableCount > 0 || chk.HasUpdate,
		UpdatableCount:       updatableCount,
		RemoteUpdatableCount: remoteUpdatableCount,
		SelfNeedsUpdate:      selfNeedsUpdate,
		SyncEnabled:          (syncEng != nil && syncEng.IsEnabled()) || (st != nil && st.Enabled),
		CheckWarning:         checkWarning,
		FromCache:            fromCache,
		Peers:                peers,
	}, nil
}

const (
	staleUpdateOnlineTTL  = 12 * time.Minute
	staleUpdateOfflineTTL = 3 * time.Minute
	busyUnknownGraceTTL   = 15 * time.Second
)

func decayPeerUpdateState(p *MultiHostPeerUpdateInfo, now time.Time, activeRunsKnown bool) {
	if p == nil {
		return
	}
	switch strings.ToLower(strings.TrimSpace(p.UpdateState)) {
	case "downloading", "installing", "restarting":
		refTime := p.UpdateUpdatedAt
		if refTime == nil && !p.Online {
			refTime = p.LastHeartbeat
		}
		stale := false
		if refTime != nil {
			age := now.Sub(refTime.UTC())
			if p.Online {
				stale = age > staleUpdateOnlineTTL
			} else {
				stale = age > staleUpdateOfflineTTL
			}
		} else if !p.Online {
			stale = true
		}
		if stale {
			p.UpdateState = "idle"
			p.UpdateProgress = 0
		}
	case "busy":
		if p.ActiveRuns == 0 {
			recentUnknown := !activeRunsKnown && p.UpdateUpdatedAt != nil && now.Sub(p.UpdateUpdatedAt.UTC()) <= busyUnknownGraceTTL
			if !recentUnknown {
				p.UpdateState = "idle"
				p.UpdateProgress = 0
				p.UpdateError = ""
			}
		}
	}
}

func (s *Service) resolvePeerDisplayName(ctx context.Context, hostID string) string {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return ""
	}
	if connMgr := s.currentConnectManager(); connMgr != nil {
		if hn := strings.TrimSpace(connMgr.PeerHostName(ctx, hostID)); hn != "" {
			return hn
		}
	}
	if st := s.currentSyncStatus(ctx); st != nil {
		for _, m := range st.Members {
			if strings.EqualFold(strings.TrimSpace(m.HostID), hostID) && strings.TrimSpace(m.HostName) != "" {
				return strings.TrimSpace(m.HostName)
			}
		}
		for _, p := range st.Peers {
			if strings.EqualFold(strings.TrimSpace(p.HostID), hostID) && strings.TrimSpace(p.HostName) != "" {
				return strings.TrimSpace(p.HostName)
			}
		}
	}
	return hostID
}

func (s *Service) triggerOneRemotePeerUpdate(ctx context.Context, targetHostID, targetVersion string, force bool) MultiHostPeerTriggerResult {
	targetHostID = strings.TrimSpace(targetHostID)
	targetVersion = strings.TrimSpace(targetVersion)
	selfHostID := s.currentSelfHostID(ctx)
	if targetHostID == "" || (selfHostID != "" && strings.EqualFold(targetHostID, selfHostID)) {
		hostName := s.resolvePeerDisplayName(ctx, selfHostID)
		if hostName == "" {
			hostName = "本机"
		}
		res := s.StartControlledSelfUpdate(ctx, targetVersion, force, "local")
		accepted, _ := res["accepted"].(bool)
		busy, _ := res["busy"].(bool)
		alreadyLatest, _ := res["alreadyLatest"].(bool)
		activeRuns, _ := res["activeRuns"].(int)
		statusStr, _ := res["status"].(string)
		msg, _ := res["message"].(string)
		return MultiHostPeerTriggerResult{
			HostID:        selfHostID,
			HostName:      hostName,
			Accepted:      accepted,
			Busy:          busy,
			ActiveRuns:    activeRuns,
			AlreadyLatest: alreadyLatest,
			Channel:       "local",
			Status:        statusStr,
			TargetVersion: targetVersion,
			Message:       msg,
		}
	}

	hostName := s.resolvePeerDisplayName(ctx, targetHostID)
	connMgr := s.currentConnectManager()
	syncEng := s.currentSyncEngine()

	// 0. Guard against old remote versions (< v0.1.223) that do not support remote auto-upgrade.
	if st := s.currentSyncStatus(ctx); st != nil {
		for _, p := range st.Peers {
			if strings.EqualFold(strings.TrimSpace(p.HostID), targetHostID) {
				if ok, hint := peerSupportsRemoteAutoUpdate(p.AppVersion); !ok {
					ver := normalizeSemverTag(p.AppVersion)
					return MultiHostPeerTriggerResult{
						HostID:        targetHostID,
						HostName:      hostName,
						Accepted:      false,
						Channel:       "unsupported",
						Status:        "unsupported_version",
						TargetVersion: targetVersion,
						Message:       fmt.Sprintf("「%s」当前版本 v%s：%s", hostName, ver, hint),
					}
				}
				break
			}
		}
	}

	// 1. Prefer low-latency E2EE Connect direct peer action when Connect is configured.
	// Retry once on transient transport errors (e.g. stale idle stream during parallel batch fan-out)
	// so a second user click is never needed to trigger all online hosts.
	var directErr error
	if connMgr != nil {
		for attempt := 0; attempt < 2; attempt++ {
			if attempt > 0 {
				select {
				case <-ctx.Done():
					break
				case <-time.After(600 * time.Millisecond):
				}
				if ctx.Err() != nil {
					break
				}
			}
			reqID := ""
			if tok, rErr := connectproto.RandomToken(10); rErr == nil && tok != "" {
				reqID = "upd-" + tok
			} else {
				reqID = fmt.Sprintf("upd-%d", time.Now().UnixNano())
			}
			rCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			resp, callErr := connMgr.CallPeerAction(rCtx, targetHostID, "peer.triggerSelfUpdate", map[string]any{
				"targetVersion": targetVersion,
				"force":         force,
			}, reqID)
			cancel()
			if callErr == nil {
				if resp.OK {
					mp, _ := resp.Data.(map[string]any)
					accepted, _ := mp["accepted"].(bool)
					busy, _ := mp["busy"].(bool)
					alreadyLatest, _ := mp["alreadyLatest"].(bool)
					activeRuns := 0
					if fv, ok := mp["activeRuns"].(float64); ok {
						activeRuns = int(fv)
					} else if iv, ok := mp["activeRuns"].(int); ok {
						activeRuns = iv
					}
					statusStr, _ := mp["status"].(string)
					msg, _ := mp["message"].(string)
					if busy {
						if msg == "" {
							msg = fmt.Sprintf("「%s」当前有 %d 个运行中任务，可选择强制更新", hostName, activeRuns)
						}
						return MultiHostPeerTriggerResult{
							HostID:        targetHostID,
							HostName:      hostName,
							Accepted:      false,
							Busy:          true,
							ActiveRuns:    activeRuns,
							Channel:       "connect",
							Status:        "busy",
							TargetVersion: targetVersion,
							Message:       msg,
						}
					}
					if statusStr == "" {
						if alreadyLatest {
							statusStr = "up_to_date"
						} else {
							statusStr = "downloading"
						}
					}
					if msg == "" {
						if alreadyLatest {
							msg = "已是最新"
						} else {
							msg = "已通过直连下发升级指令，对方正在下载更新"
						}
					}
					return MultiHostPeerTriggerResult{
						HostID:        targetHostID,
						HostName:      hostName,
						Accepted:      accepted || alreadyLatest,
						AlreadyLatest: alreadyLatest,
						Channel:       "connect",
						Status:        statusStr,
						TargetVersion: targetVersion,
						Message:       msg,
					}
				}
				// Peer answered with an explicit application error (do not silently mask it as unreachable).
				errMsg := strings.TrimSpace(resp.Error)
				if errMsg == "" {
					errMsg = "远端主机拒绝了更新请求"
				}
				return MultiHostPeerTriggerResult{
					HostID:        targetHostID,
					HostName:      hostName,
					Accepted:      false,
					Channel:       "connect",
					Status:        "failed",
					TargetVersion: targetVersion,
					Error:         errMsg,
					Message:       errMsg,
				}
			}
			directErr = callErr
		}
	}

	// 2. Fallback to encrypted Sync Mailbox command when peer Connect is disabled or unreachable.
	if syncEng != nil && syncEng.IsEnabled() {
		cmd, mErr := syncEng.SendRemoteUpdateCommand(ctx, targetHostID, targetVersion, force)
		if mErr == nil {
			exp := cmd.ExpiresAt
			return MultiHostPeerTriggerResult{
				HostID:        targetHostID,
				HostName:      hostName,
				Accepted:      true,
				Channel:       "sync_mailbox",
				Status:        "queued_mailbox",
				TargetVersion: cmd.TargetVersion,
				RequestID:     cmd.RequestID,
				ExpiresAt:     &exp,
				Message:       "对方未开直连，已通过加密同步信箱下发更新指令，将在下次同步自动升级",
			}
		}
		return MultiHostPeerTriggerResult{
			HostID:        targetHostID,
			HostName:      hostName,
			Accepted:      false,
			Channel:       "sync_mailbox",
			Status:        "failed",
			TargetVersion: targetVersion,
			Error:         mErr.Error(),
			Message:       "信箱下发更新指令失败：" + mErr.Error(),
		}
	}

	errText := "远端主机不可达且未开启多端同步空间"
	if directErr != nil {
		errText = directErr.Error()
	}
	return MultiHostPeerTriggerResult{
		HostID:        targetHostID,
		HostName:      hostName,
		Accepted:      false,
		Channel:       "connect",
		Status:        "failed",
		TargetVersion: targetVersion,
		Error:         errText,
		Message:       errText,
	}
}

func (s *Service) triggerMultiHostUpdate(ctx context.Context, hostIDs []string, includeSelf bool, targetVersion string, force bool) (MultiHostBatchUpdateResult, error) {
	targetVersion = strings.TrimSpace(targetVersion)
	selfHostID := s.currentSelfHostID(ctx)

	remoteIDs := make([]string, 0, len(hostIDs))
	seen := make(map[string]bool)
	for _, rawID := range hostIDs {
		hid := strings.TrimSpace(rawID)
		if hid == "" {
			continue
		}
		if selfHostID != "" && strings.EqualFold(hid, selfHostID) {
			includeSelf = true
			continue
		}
		lk := strings.ToLower(hid)
		if seen[lk] {
			continue
		}
		seen[lk] = true
		remoteIDs = append(remoteIDs, hid)
	}

	// When no explicit hostIds were supplied, auto-select all updatable remote desktop peers from Sync Space.
	if len(hostIDs) == 0 {
		if st := s.currentSyncStatus(ctx); st != nil {
			peerByID := make(map[string]domain.SyncPeerProfile, len(st.Peers))
			for _, p := range st.Peers {
				if hid := strings.TrimSpace(p.HostID); hid != "" {
					peerByID[strings.ToLower(hid)] = p
				}
			}
			addCandidate := func(rawHostID string, prof *domain.SyncPeerProfile) {
				hid := strings.TrimSpace(rawHostID)
				if hid == "" || (selfHostID != "" && strings.EqualFold(hid, selfHostID)) {
					return
				}
				lk := strings.ToLower(hid)
				if seen[lk] {
					return
				}
				if prof != nil {
					if canRemote, _ := peerSupportsRemoteAutoUpdate(prof.AppVersion); !canRemote {
						return
					}
					if targetVersion != "" && strings.TrimSpace(prof.AppVersion) != "" && updater.CompareVersions(prof.AppVersion, targetVersion) >= 0 {
						return
					}
				}
				seen[lk] = true
				remoteIDs = append(remoteIDs, hid)
			}
			for _, m := range st.Members {
				if strings.TrimSpace(m.Role) != domain.SyncRoleDesktopAdmin {
					continue
				}
				var profPtr *domain.SyncPeerProfile
				if p, ok := peerByID[strings.ToLower(strings.TrimSpace(m.HostID))]; ok {
					pCopy := p
					profPtr = &pCopy
				}
				addCandidate(m.HostID, profPtr)
			}
			// Include desktop peers discovered via heartbeats even if st.Members is empty or lags briefly.
			for _, p := range st.Peers {
				role := strings.TrimSpace(p.Role)
				if role != "" && role != domain.SyncRoleDesktopAdmin {
					continue
				}
				pCopy := p
				addCandidate(p.HostID, &pCopy)
			}
		}
	}

	results := make([]MultiHostPeerTriggerResult, len(remoteIDs))
	var wg sync.WaitGroup
	for i, hid := range remoteIDs {
		idx, target := i, hid
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[idx] = s.triggerOneRemotePeerUpdate(ctx, target, targetVersion, force)
		}()
	}
	wg.Wait()

	out := MultiHostBatchUpdateResult{
		TargetVersion: targetVersion,
		IncludeSelf:   includeSelf,
		Results:       results,
	}
	for _, r := range results {
		switch {
		case r.Busy:
			out.BusyCount++
		case r.Accepted:
			out.AcceptedCount++
			if r.Channel == "sync_mailbox" {
				out.MailboxCount++
			}
		default:
			out.FailedCount++
		}
	}
	// Never terminate this host process inside triggerMultiHostUpdate — return all remote results cleanly
	// so the frontend can display remote statuses first and then call downloadAndInstallUpdate for self!
	return out, nil
}
