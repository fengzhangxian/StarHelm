package domain

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"strings"
)

// SplitRoleConfig defines one customizable functional role / track in AI requirement decomposition
// (e.g. APP 开发, 算法支持, 后端（自己）, 运维部署, 嵌入式, etc.).
type SplitRoleConfig struct {
	ID         string `json:"id"`             // stable key: app | algorithm | backend_self | role_<hash>
	Label      string `json:"label"`          // human display label
	OwnerScope string `json:"ownerScope"`     // "self" | "other"
	Tone       string `json:"tone,omitempty"` // app | algo | self | other | fe | qa | ops | data
}

var splitRoleTonePalette = []string{"app", "algo", "self", "other", "fe", "qa", "ops", "data"}

// DefaultSplitRoles returns the built-in 6-role decomposition set.
func DefaultSplitRoles() []SplitRoleConfig {
	return []SplitRoleConfig{
		{ID: "app", Label: "APP 开发", OwnerScope: "other", Tone: "app"},
		{ID: "algorithm", Label: "算法支持", OwnerScope: "other", Tone: "algo"},
		{ID: "backend_self", Label: "后端（自己）", OwnerScope: "self", Tone: "self"},
		{ID: "backend_other", Label: "后端（其他服务）", OwnerScope: "other", Tone: "other"},
		{ID: "frontend", Label: "前端 / Web", OwnerScope: "other", Tone: "fe"},
		{ID: "qa", Label: "测试验收", OwnerScope: "other", Tone: "qa"},
	}
}

func isValidSplitRoleTone(tone string) bool {
	for _, t := range splitRoleTonePalette {
		if t == tone {
			return true
		}
	}
	return false
}

func sanitizeSplitRoleID(rawID, label string) string {
	s := strings.ToLower(strings.TrimSpace(rawID))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	id := strings.Trim(b.String(), "_-")
	if id != "" {
		if len(id) > 40 {
			id = id[:40]
		}
		return id
	}
	h := sha1.Sum([]byte(strings.ToLower(strings.TrimSpace(label))))
	return "role_" + hex.EncodeToString(h[:4])
}

// NormalizeSplitRoles validates, deduplicates, and normalizes user-configured split roles,
// falling back to DefaultSplitRoles when empty.
func NormalizeSplitRoles(in []SplitRoleConfig) []SplitRoleConfig {
	if len(in) == 0 {
		return DefaultSplitRoles()
	}
	out := make([]SplitRoleConfig, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, item := range in {
		lbl := strings.TrimSpace(item.Label)
		if lbl == "" {
			continue
		}
		if r := []rune(lbl); len(r) > 24 {
			lbl = string(r[:24])
		}
		baseID := sanitizeSplitRoleID(item.ID, lbl)
		id := baseID
		for n := 2; seen[id]; n++ {
			id = fmt.Sprintf("%s_%d", baseID, n)
		}
		seen[id] = true

		owner := strings.ToLower(strings.TrimSpace(item.OwnerScope))
		if owner != "self" && owner != "other" {
			if id == "backend_self" || strings.Contains(lbl, "自己") {
				owner = "self"
			} else {
				owner = "other"
			}
		}
		tone := strings.ToLower(strings.TrimSpace(item.Tone))
		if !isValidSplitRoleTone(tone) {
			tone = splitRoleTonePalette[len(out)%len(splitRoleTonePalette)]
		}
		out = append(out, SplitRoleConfig{
			ID:         id,
			Label:      lbl,
			OwnerScope: owner,
			Tone:       tone,
		})
		if len(out) >= 24 {
			break
		}
	}
	if len(out) == 0 {
		return DefaultSplitRoles()
	}
	return out
}

// EffectiveSplitRoles returns the user's customized split roles or DefaultSplitRoles when unset.
func (s AppSettings) EffectiveSplitRoles() []SplitRoleConfig {
	return NormalizeSplitRoles(s.SplitRoles)
}

// SplitMemberProfile describes a team member's functional role(s) and specific area of ownership
// so AI task splitting can accurately assign subtasks when a role has multiple engineers.
type SplitMemberProfile struct {
	ID             string   `json:"id"`                       // Yunxiao userId (or generated stable key)
	Name           string   `json:"name"`                     // Display name
	Roles          []string `json:"roles,omitempty"`          // Role IDs this member covers
	Responsibility string   `json:"responsibility"`           // Concrete modules/services/domains owned
}

// NormalizeSplitMemberProfiles cleans, deduplicates, and bounds user-configured member responsibility profiles.
// Returns an empty non-nil slice when none remain so JSON payloads serialize explicitly as `[]` rather than null/omitted.
func NormalizeSplitMemberProfiles(in []SplitMemberProfile) []SplitMemberProfile {
	out := make([]SplitMemberProfile, 0, len(in))
	if len(in) == 0 {
		return out
	}
	seen := make(map[string]bool, len(in))
	for _, item := range in {
		id := strings.TrimSpace(item.ID)
		name := strings.TrimSpace(item.Name)
		resp := strings.TrimSpace(item.Responsibility)
		if name == "" && id == "" {
			continue
		}
		if name == "" {
			name = id
		}
		if r := []rune(name); len(r) > 32 {
			name = string(r[:32])
		}
		if r := []rune(resp); len(r) > 400 {
			resp = string(r[:400])
		}
		var roles []string
		seenRole := map[string]bool{}
		for _, rk := range item.Roles {
			rk = strings.ToLower(strings.TrimSpace(rk))
			if rk != "" && !seenRole[rk] {
				seenRole[rk] = true
				roles = append(roles, rk)
			}
		}
		if resp == "" && len(roles) == 0 {
			continue
		}
		dedupKey := strings.ToLower(id)
		if dedupKey == "" {
			dedupKey = "name:" + strings.ToLower(name)
		}
		if seen[dedupKey] {
			continue
		}
		seen[dedupKey] = true
		out = append(out, SplitMemberProfile{
			ID:             id,
			Name:           name,
			Roles:          roles,
			Responsibility: resp,
		})
		if len(out) >= 60 {
			break
		}
	}
	return out
}

// EffectiveSplitMemberProfiles returns normalized member responsibility profiles configured by the user.
func (s AppSettings) EffectiveSplitMemberProfiles() []SplitMemberProfile {
	return NormalizeSplitMemberProfiles(s.SplitMemberProfiles)
}
