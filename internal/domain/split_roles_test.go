package domain

import (
	"encoding/json"
	"testing"
)

func TestNormalizeSplitRolesCustomAndDefaults(t *testing.T) {
	// Empty input falls back to built-in 6 roles
	def := NormalizeSplitRoles(nil)
	if len(def) != 6 || def[0].ID != "app" || def[2].ID != "backend_self" || def[2].OwnerScope != "self" {
		t.Fatalf("unexpected DefaultSplitRoles: %+v", def)
	}

	// Custom roles: auto-generate stable IDs for new roles, deduplicate IDs, clamp ownerScope & tone
	custom := NormalizeSplitRoles([]SplitRoleConfig{
		{ID: "", Label: "运维部署", OwnerScope: "other", Tone: "ops"},
		{ID: "backend_self", Label: "我的服务端", OwnerScope: "self", Tone: "self"},
		{ID: "", Label: "   "}, // empty label dropped
		{ID: "ops_team", Label: "DBA", OwnerScope: "invalid", Tone: "unknown"},
	})
	if len(custom) != 3 {
		t.Fatalf("expected 3 normalized custom roles, got %d: %+v", len(custom), custom)
	}
	if custom[0].ID == "" || custom[0].Label != "运维部署" || custom[0].Tone != "ops" {
		t.Fatalf("unexpected custom role[0]: %+v", custom[0])
	}
	if custom[1].ID != "backend_self" || custom[1].Label != "我的服务端" || custom[1].OwnerScope != "self" {
		t.Fatalf("unexpected custom role[1]: %+v", custom[1])
	}
	if custom[2].ID != "ops_team" || custom[2].OwnerScope != "other" || custom[2].Tone == "unknown" {
		t.Fatalf("unexpected custom role[2]: %+v", custom[2])
	}
}

func TestNormalizeSplitMemberProfiles(t *testing.T) {
	got := NormalizeSplitMemberProfiles([]SplitMemberProfile{
		{ID: "u1", Name: "曹胜东", Roles: []string{"backend_other", "BACKEND_OTHER"}, Responsibility: "负责 OONA 社区内容与模板发布"},
		{ID: "u1", Name: "重复成员", Roles: []string{"backend_other"}, Responsibility: "应去重"},
		{ID: "", Name: "李立龙", Roles: []string{"backend_other"}, Responsibility: "负责 IoT 设备协议与物模型"},
		{ID: "", Name: "空白职责", Roles: nil, Responsibility: "   "},
	})
	if len(got) != 2 {
		t.Fatalf("expected 2 normalized member profiles, got %d: %+v", len(got), got)
	}
	if got[0].ID != "u1" || len(got[0].Roles) != 1 || got[0].Roles[0] != "backend_other" {
		t.Fatalf("unexpected profile[0]: %+v", got[0])
	}
	if got[1].Name != "李立龙" || got[1].Responsibility != "负责 IoT 设备协议与物模型" {
		t.Fatalf("unexpected profile[1]: %+v", got[1])
	}

	empty := NormalizeSplitMemberProfiles(nil)
	if empty == nil || len(empty) != 0 {
		t.Fatalf("expected non-nil empty slice, got %#v", empty)
	}
	raw, err := json.Marshal(empty)
	if err != nil || string(raw) != "[]" {
		t.Fatalf("expected empty member profiles to marshal as [], got %q (err=%v)", string(raw), err)
	}
}
