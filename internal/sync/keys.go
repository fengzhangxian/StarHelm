package sync

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"sort"
	"strings"

	"starhelm/internal/domain"
)

// High-frequency timer fields strictly blacklisted from OpLog generation (Section 3.2).
var blacklistedTaskFields = map[string]bool{
	"sec":               true,
	"elapsedSec":        true,
	"lastOutputAt":      true,
	"checkpointWaitSec": true,
	"liveScreen":        true,
}

// IsBlacklistedTaskField reports whether a task field must never be written to sync_ops.
func IsBlacklistedTaskField(field string) bool {
	return blacklistedTaskFields[strings.TrimSpace(field)]
}

// TaskSyncKey computes the deterministic global sync_key for a Task.
func TaskSyncKey(t domain.Task) string {
	if s := strings.TrimSpace(t.SyncKey); s != "" {
		return s
	}
	ext := strings.TrimSpace(t.ExternalID)
	switch t.Source {
	case domain.SourceYunxiao:
		org := strings.TrimSpace(t.SourceOrgID)
		if ext != "" {
			return "yunxiao:" + org + ":" + ext
		}
	case domain.SourceDida:
		if ext != "" {
			return "dida365:" + ext
		}
	case domain.SourceDingTalkDida:
		if anchor := strings.TrimSpace(t.DingTalkAnchor); anchor != "" {
			if strings.HasPrefix(anchor, "dingtalk:") {
				return anchor
			}
			return "dingtalk:" + anchor
		}
		if ext != "" {
			return "dida365:" + ext
		}
	}
	id := strings.TrimSpace(t.ID)
	if id == "" {
		id = ext
	}
	if strings.HasPrefix(id, "local:") {
		return id
	}
	return "local:" + id
}

// CodeReviewSyncKey computes deterministic sync_key for a CodeReviewItem.
func CodeReviewSyncKey(repoID, repoName, localID string) string {
	rk := strings.ToLower(strings.TrimSpace(repoID))
	if rk == "" {
		rk = strings.ToLower(strings.TrimSpace(repoName))
	}
	return "cr:" + rk + ":" + strings.TrimSpace(localID)
}

// BatchSyncKey derives a deterministic batch sync_key from sorted member sync_keys (order-independent).
func BatchSyncKey(subSyncKeys []string) string {
	clean := make([]string, 0, len(subSyncKeys))
	seen := make(map[string]struct{}, len(subSyncKeys))
	for _, k := range subSyncKeys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if _, dup := seen[k]; !dup {
			seen[k] = struct{}{}
			clean = append(clean, k)
		}
	}
	sort.Strings(clean)
	sum := sha256.Sum256([]byte(strings.Join(clean, "\n")))
	return "batch:" + hex.EncodeToString(sum[:])[:32]
}

// ReleaseCollabSyncKey computes a deterministic sync_key for a release collaboration candidate.
func ReleaseCollabSyncKey(repoCanonicalID, branchOrCommit string) string {
	sum := sha256.Sum256([]byte("release_collab|" + strings.TrimSpace(repoCanonicalID) + "|" + strings.TrimSpace(branchOrCommit)))
	return "release_collab:" + hex.EncodeToString(sum[:])[:20]
}

// ReleaseDeploySyncKey computes a deterministic sync_key for a release deployment task.
func ReleaseDeploySyncKey(batchKey string) string {
	sum := sha256.Sum256([]byte("release_deploy|" + strings.TrimSpace(batchKey)))
	return "release_deploy:" + hex.EncodeToString(sum[:])[:20]
}

// ExtractLifecycleBundle extracts the atomic 11-state lifecycle bundle from a Task.
func ExtractLifecycleBundle(t domain.Task) domain.LifecycleBundle {
	return domain.LifecycleBundle{
		Status:           t.Status,
		ShelvedFrom:      t.ShelvedFrom,
		ShelvedAt:        t.ShelvedAt,
		ShelvedUntil:     t.ShelvedUntil,
		EndedFrom:        t.EndedFrom,
		EndedAt:          t.EndedAt,
		ManuallyReopened: t.ManuallyReopened,
		ManuallyArchived: t.ManuallyArchived,
		CompletedAt:      t.CompletedAt,
	}
}

// ApplyLifecycleBundle atomically applies a LifecycleBundle onto a Task (preventing torn states).
func ApplyLifecycleBundle(t *domain.Task, b domain.LifecycleBundle) {
	t.Status = b.Status
	t.ShelvedFrom = b.ShelvedFrom
	t.ShelvedAt = b.ShelvedAt
	t.ShelvedUntil = b.ShelvedUntil
	t.EndedFrom = b.EndedFrom
	t.EndedAt = b.EndedAt
	t.ManuallyReopened = b.ManuallyReopened
	t.ManuallyArchived = b.ManuallyArchived
	t.CompletedAt = b.CompletedAt
}

// CanonicalRepoID normalizes a git remote origin URL (SSH/HTTPS, trailing .git, case) into a stable SHA-256 hex ID.
func CanonicalRepoID(remoteURL string) string {
	raw := strings.TrimSpace(remoteURL)
	if raw == "" {
		return ""
	}
	norm := normalizeGitRemote(raw)
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:])[:24]
}

func normalizeGitRemote(raw string) string {
	s := strings.TrimSpace(raw)
	// Handle SCP-like syntax: git@host:org/repo.git -> host/org/repo
	if !strings.Contains(s, "://") && strings.Contains(s, ":") {
		if at := strings.Index(s, "@"); at >= 0 {
			s = s[at+1:]
		}
		s = strings.Replace(s, ":", "/", 1)
	} else if u, err := url.Parse(s); err == nil && u.Host != "" {
		host := strings.ToLower(u.Hostname())
		s = host + "/" + strings.TrimLeft(u.Path, "/")
	}
	s = strings.TrimRight(s, "/")
	s = strings.TrimSuffix(strings.ToLower(s), ".git")
	return s
}
