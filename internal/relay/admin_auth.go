package relay

import (
	"bytes"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"starhelm/internal/connectproto"
)

const (
	AdminSessionCookieName  = "starhelm_admin_session"
	AdminSessionTTL         = 24 * time.Hour
	MaxAdminSessionsPerUser = 32
	AdminAuditMaxEntries    = 2000
	adminAuditWALCompactOps = 256
	adminSessionPruneGap    = 5 * time.Minute
	RuntimeEventMaxEntries  = 500
	MinAdminPasswordLen     = 8

	RoleSuperAdmin = "super_admin"
	RoleOperator   = "operator"
	RoleViewer     = "viewer"
)

// Granular RBAC permissions.
const (
	PermOverviewRead    = "overview:read"
	PermSpacesRead      = "spaces:read"
	PermSpacesWrite     = "spaces:write"
	PermSpacesDelete    = "spaces:delete"
	PermHostsRead       = "hosts:read"
	PermHostsDisconnect = "hosts:disconnect"
	PermInvitesRead     = "invites:read"
	PermInvitesWrite    = "invites:write"
	PermPushRead        = "push:read"
	PermAuditRead       = "audit:read"
	PermUsersRead       = "users:read"
	PermUsersWrite      = "users:write"
	PermRolesRead       = "roles:read"
	PermRolesWrite      = "roles:write"
	PermSystemRead      = "system:read"
	PermSystemWrite     = "system:write"
)

var (
	// adminPBKDF2Iterations is OWASP-grade PBKDF2-HMAC-SHA256 iteration count.
	// Package var so unit tests can optionally verify or keep fast execution if needed.
	adminPBKDF2Iterations = 210000

	validAdminUsernameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{1,63}$`)
	validRoleIDRe        = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,47}$`)

	errAdminUserNotFound      = errors.New("user not found")
	errAdminUserExists        = errors.New("username already exists")
	errAdminInvalidUsername   = errors.New("username must be 2-64 chars (letters, digits, ., _, -)")
	errAdminWeakPassword      = errors.New("password must be at least 8 characters")
	errAdminInvalidPassword   = errors.New("current password is incorrect")
	errAdminLastSuperAdmin    = errors.New("cannot delete, disable, or demote the last enabled super_admin")
	errAdminRoleNotFound      = errors.New("role not found")
	errAdminRoleExists        = errors.New("role id already exists")
	errAdminBuiltinRoleLocked = errors.New("built-in system role cannot be modified or deleted")
	errAdminRoleInUse         = errors.New("role is still assigned to one or more users")
	errAdminInvalidRoleID     = errors.New("role id must be 2-48 lowercase chars (a-z, 0-9, _, -)")
	errAdminInvalidPermission = errors.New("unknown permission")
)

type AdminPermissionDef struct {
	Key   string `json:"key"`
	Group string `json:"group"`
	Label string `json:"label"`
}

var allAdminPermissionDefs = []AdminPermissionDef{
	{Key: PermOverviewRead, Group: "总览", Label: "查看运行总览"},
	{Key: PermSpacesRead, Group: "同步空间", Label: "查看同步空间与详情"},
	{Key: PermSpacesWrite, Group: "同步空间", Label: "编辑配额/备注、冻结/解冻、清理租约"},
	{Key: PermSpacesDelete, Group: "同步空间", Label: "永久删除同步空间"},
	{Key: PermHostsRead, Group: "在线电脑", Label: "查看在线 Connect 隧道主机"},
	{Key: PermHostsDisconnect, Group: "在线电脑", Label: "强制断开在线主机连接"},
	{Key: PermInvitesRead, Group: "邀请与准入", Label: "查看邀请码与注册策略"},
	{Key: PermInvitesWrite, Group: "邀请与准入", Label: "创建/吊销邀请码与修改注册模式"},
	{Key: PermPushRead, Group: "推送通道", Label: "查看推送通道状态与统计"},
	{Key: PermAuditRead, Group: "审计与事件", Label: "查看操作审计与运行安全事件"},
	{Key: PermUsersRead, Group: "用户管理", Label: "查看控制台账号列表"},
	{Key: PermUsersWrite, Group: "用户管理", Label: "新增/编辑/禁用/重置密码/删除账号"},
	{Key: PermRolesRead, Group: "角色权限", Label: "查看角色与权限矩阵"},
	{Key: PermRolesWrite, Group: "角色权限", Label: "新增/编辑/删除自定义角色"},
	{Key: PermSystemRead, Group: "系统状态", Label: "查看系统运行指标与配置参数"},
	{Key: PermSystemWrite, Group: "系统状态", Label: "修改系统级配置"},
}

var validPermissionSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(allAdminPermissionDefs))
	for _, d := range allAdminPermissionDefs {
		m[d.Key] = struct{}{}
	}
	return m
}()

func AllAdminPermissions() []string {
	out := make([]string, len(allAdminPermissionDefs))
	for i, d := range allAdminPermissionDefs {
		out[i] = d.Key
	}
	return out
}

func IsValidAdminPermission(p string) bool {
	_, ok := validPermissionSet[p]
	return ok
}

func builtinRoles(now time.Time) []*AdminRole {
	return []*AdminRole{
		{
			ID:          RoleSuperAdmin,
			Name:        "超级管理员",
			Description: "拥有中继运维控制台全部权限，可管理账号、角色与危险操作",
			Builtin:     true,
			Permissions: AllAdminPermissions(),
			CreatedAt:   now,
			UpdatedAt:   now,
		},
		{
			ID:          RoleOperator,
			Name:        "运维管理员",
			Description: "可管理空间配额/冻结、强制断开主机与分发邀请码，不可删除空间或管理账号权限",
			Builtin:     true,
			Permissions: []string{
				PermOverviewRead,
				PermSpacesRead,
				PermSpacesWrite,
				PermHostsRead,
				PermHostsDisconnect,
				PermInvitesRead,
				PermInvitesWrite,
				PermPushRead,
				PermAuditRead,
				PermSystemRead,
			},
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:          RoleViewer,
			Name:        "只读审计员",
			Description: "只读查看总览、空间、主机、邀请码、推送、审计日志与系统状态",
			Builtin:     true,
			Permissions: []string{
				PermOverviewRead,
				PermSpacesRead,
				PermHostsRead,
				PermInvitesRead,
				PermPushRead,
				PermAuditRead,
				PermSystemRead,
			},
			CreatedAt: now,
			UpdatedAt: now,
		},
	}
}

// AdminRole defines a built-in or custom RBAC role.
type AdminRole struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Builtin     bool      `json:"builtin"`
	Permissions []string  `json:"permissions"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// AdminRoleView extends AdminRole with live user counts for API responses.
type AdminRoleView struct {
	AdminRole
	UserCount int `json:"userCount"`
}

// AdminUser is persisted in auth.json (PasswordHash is never exposed to HTTP APIs).
type AdminUser struct {
	ID                 string     `json:"id"`
	Username           string     `json:"username"`
	DisplayName        string     `json:"displayName"`
	PasswordHash       string     `json:"passwordHash"`
	RoleID             string     `json:"roleId"`
	Enabled            bool       `json:"enabled"`
	MustChangePassword bool       `json:"mustChangePassword"`
	CreatedAt          time.Time  `json:"createdAt"`
	UpdatedAt          time.Time  `json:"updatedAt"`
	LastLoginAt        *time.Time `json:"lastLoginAt,omitempty"`
}

// AdminUserView is the sanitized user projection returned by APIs.
type AdminUserView struct {
	ID                 string     `json:"id"`
	Username           string     `json:"username"`
	DisplayName        string     `json:"displayName"`
	RoleID             string     `json:"roleId"`
	RoleName           string     `json:"roleName"`
	Permissions        []string   `json:"permissions"`
	Enabled            bool       `json:"enabled"`
	MustChangePassword bool       `json:"mustChangePassword"`
	CreatedAt          time.Time  `json:"createdAt"`
	UpdatedAt          time.Time  `json:"updatedAt"`
	LastLoginAt        *time.Time `json:"lastLoginAt,omitempty"`
	ActiveSessions     int        `json:"activeSessions"`
}

type adminSession struct {
	Token     string
	UserID    string
	CreatedAt time.Time
	ExpiresAt time.Time
	LastIP    string
	Seq       uint64
}

// adminPrincipal represents an authenticated caller for an admin API request.
type adminPrincipal struct {
	UserID             string
	Username           string
	DisplayName        string
	RoleID             string
	RoleName           string
	Permissions        map[string]struct{}
	PermissionList     []string
	MustChangePassword bool
	LastLoginAt        *time.Time
	SessionToken       string
	IsAPIToken         bool
}

func (p *adminPrincipal) HasPerm(perm string) bool {
	if p == nil {
		return false
	}
	_, ok := p.Permissions[perm]
	return ok
}

func (p *adminPrincipal) HasAnyPerm(perms ...string) bool {
	for _, perm := range perms {
		if p.HasPerm(perm) {
			return true
		}
	}
	return false
}

// AdminAuditEntry represents one immutable audit log record.
type AdminAuditEntry struct {
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
	Actor     string `json:"actor"`
	ActorRole string `json:"actorRole"`
	Action    string `json:"action"`
	Target    string `json:"target,omitempty"`
	IP        string `json:"ip,omitempty"`
	Result    string `json:"result"` // ok | denied | error
	Detail    string `json:"detail,omitempty"`
}

// RuntimeEvent represents one bounded in-memory runtime security/error event.
type RuntimeEvent struct {
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
	Severity  string `json:"severity"` // info | warn | error
	Category  string `json:"category"` // rate_limit | auth | replay | push | sync | host
	Source    string `json:"source,omitempty"`
	Code      string `json:"code,omitempty"`
	Message   string `json:"message"`
}

type adminAuthPersistFile struct {
	Version int                   `json:"version"`
	Roles   map[string]*AdminRole `json:"roles"`
	Users   map[string]*AdminUser `json:"users"`
}

type adminAuditPersistFile struct {
	Version int               `json:"version"`
	Entries []AdminAuditEntry `json:"entries"`
}

// hashAdminPassword hashes a plaintext password with PBKDF2-HMAC-SHA256 (stdlib, zero CGO).
func hashAdminPassword(password string) (string, error) {
	if len(password) < MinAdminPasswordLen {
		return "", errAdminWeakPassword
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	iters := adminPBKDF2Iterations
	if iters < 10000 {
		iters = 10000
	}
	dk, err := pbkdf2.Key(sha256.New, password, salt, iters, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("$pbkdf2-sha256$%d$%s$%s",
		iters,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(dk),
	), nil
}

var dummyPBKDF2Salt = []byte("starhelm-dummy-s")

func dummyVerifyAdminPassword(password string) {
	iters := adminPBKDF2Iterations
	if iters < 10000 {
		iters = 10000
	}
	_, _ = pbkdf2.Key(sha256.New, password, dummyPBKDF2Salt, iters, 32)
}

func verifyAdminPassword(encoded, password string) bool {
	if encoded == "" || password == "" {
		return false
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 5 || parts[0] != "" || parts[1] != "pbkdf2-sha256" {
		return false
	}
	iters, err := strconv.Atoi(parts[2])
	if err != nil || iters < 1000 || iters > 5_000_000 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(salt) < 8 {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(expected) == 0 {
		return false
	}
	derived, err := pbkdf2.Key(sha256.New, password, salt, iters, len(expected))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(derived, expected) == 1
}

// generateStrongPassword creates a cryptographically random password containing upper, lower, digits, and symbols.
func generateStrongPassword(length int) (string, error) {
	if length < 12 {
		length = 16
	}
	const (
		upper   = "ABCDEFGHJKLMNPQRSTUVWXYZ"
		lower   = "abcdefghijkmnopqrstuvwxyz"
		digits  = "23456789"
		symbols = "@#%-_=+!"
		all     = upper + lower + digits + symbols
	)
	pick := func(alphabet string) (byte, error) {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return 0, err
		}
		return alphabet[n.Int64()], nil
	}
	out := make([]byte, length)
	sets := []string{upper, lower, digits, symbols}
	for i, s := range sets {
		c, err := pick(s)
		if err != nil {
			return "", err
		}
		out[i] = c
	}
	for i := len(sets); i < length; i++ {
		c, err := pick(all)
		if err != nil {
			return "", err
		}
		out[i] = c
	}
	// Fisher-Yates shuffle with crypto/rand
	for i := len(out) - 1; i > 0; i-- {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return "", err
		}
		j := int(n.Int64())
		out[i], out[j] = out[j], out[i]
	}
	return string(out), nil
}

type adminAuthStore struct {
	dataDir string // optional SyncDataDir; empty => in-memory only
	nowFn   func() time.Time

	mu               sync.RWMutex
	roles            map[string]*AdminRole
	users            map[string]*AdminUser
	sessions         map[string]*adminSession
	lastSessionPrune time.Time
	audit            []AdminAuditEntry
	auditWALFile     *os.File
	auditWALOps      int
	nextSessionSeq   uint64

	initialUsername  string
	initialPassword  string
	initialGenerated bool
}

func newAdminAuthStore(dataDir, initUser, initPassword string, nowFn func() time.Time) (*adminAuthStore, error) {
	if nowFn == nil {
		nowFn = time.Now
	}
	st := &adminAuthStore{
		dataDir:  strings.TrimSpace(dataDir),
		nowFn:    nowFn,
		roles:    make(map[string]*AdminRole),
		users:    make(map[string]*AdminUser),
		sessions: make(map[string]*adminSession),
	}
	if st.dataDir != "" {
		if err := os.MkdirAll(filepath.Join(st.dataDir, "admin"), 0o755); err != nil {
			return nil, fmt.Errorf("create admin auth dir: %w", err)
		}
	}
	if err := st.loadFromDisk(); err != nil {
		return nil, err
	}

	now := nowFn().UTC()
	changed := st.ensureBuiltinRolesLocked(now)

	// First-boot initialization when 0 users exist.
	if len(st.users) == 0 {
		username := strings.TrimSpace(initUser)
		if username == "" {
			username = "admin"
		}
		if !validAdminUsernameRe.MatchString(username) {
			return nil, fmt.Errorf("invalid initial admin username %q: %w", username, errAdminInvalidUsername)
		}
		pw := strings.TrimSpace(initPassword)
		mustChange := false
		generated := false
		if pw == "" {
			gen, err := generateStrongPassword(16)
			if err != nil {
				return nil, fmt.Errorf("generate initial admin password: %w", err)
			}
			pw = gen
			mustChange = true
			generated = true
		} else if len(pw) < MinAdminPasswordLen {
			return nil, fmt.Errorf("RELAY_ADMIN_PASSWORD: %w", errAdminWeakPassword)
		}
		hash, err := hashAdminPassword(pw)
		if err != nil {
			return nil, err
		}
		uid, err := connectproto.RandomToken(12)
		if err != nil {
			return nil, err
		}
		st.users["usr_"+uid] = &AdminUser{
			ID:                 "usr_" + uid,
			Username:           username,
			DisplayName:        "系统管理员",
			PasswordHash:       hash,
			RoleID:             RoleSuperAdmin,
			Enabled:            true,
			MustChangePassword: mustChange,
			CreatedAt:          now,
			UpdatedAt:          now,
		}
		st.initialUsername = username
		st.initialPassword = pw
		st.initialGenerated = generated
		changed = true
	}

	if changed {
		if err := st.saveAuthLocked(); err != nil {
			return nil, err
		}
	}
	return st, nil
}

func (st *adminAuthStore) authPath() string {
	return filepath.Join(st.dataDir, "admin", "auth.json")
}

func (st *adminAuthStore) auditPath() string {
	return filepath.Join(st.dataDir, "admin", "audit.json")
}

func (st *adminAuthStore) auditWALPath() string {
	return filepath.Join(st.dataDir, "admin", "audit.wal")
}

func (st *adminAuthStore) closeAuditWALFileLocked() {
	if st.auditWALFile != nil {
		_ = st.auditWALFile.Close()
		st.auditWALFile = nil
	}
}

func (st *adminAuthStore) Close() error {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.dataDir != "" && st.auditWALOps > 0 {
		return st.compactAuditLocked()
	}
	st.closeAuditWALFileLocked()
	return nil
}

func (st *adminAuthStore) loadFromDisk() error {
	if st.dataDir == "" {
		return nil
	}
	if raw, err := os.ReadFile(st.authPath()); err == nil {
		var f adminAuthPersistFile
		if err := json.Unmarshal(raw, &f); err != nil {
			return fmt.Errorf("parse admin auth.json: %w", err)
		}
		if f.Roles != nil {
			st.roles = f.Roles
		}
		if f.Users != nil {
			st.users = f.Users
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	if raw, err := os.ReadFile(st.auditPath()); err == nil {
		var af adminAuditPersistFile
		if err := json.Unmarshal(raw, &af); err == nil && len(af.Entries) > 0 {
			if len(af.Entries) > AdminAuditMaxEntries {
				af.Entries = af.Entries[len(af.Entries)-AdminAuditMaxEntries:]
			}
			st.audit = af.Entries
		}
	}
	if walRaw, err := os.ReadFile(st.auditWALPath()); err == nil && len(walRaw) > 0 {
		seenIDs := make(map[string]struct{}, len(st.audit))
		for _, existing := range st.audit {
			if existing.ID != "" {
				seenIDs[existing.ID] = struct{}{}
			}
		}
		walCount := 0
		for _, rawLine := range bytes.Split(walRaw, []byte{'\n'}) {
			line := bytes.TrimSpace(rawLine)
			if len(line) == 0 {
				continue
			}
			var entry AdminAuditEntry
			if err := json.Unmarshal(line, &entry); err != nil || entry.Action == "" {
				// Ignore truncated/corrupt trailing WAL line cleanly.
				continue
			}
			walCount++
			if entry.ID != "" {
				if _, dup := seenIDs[entry.ID]; dup {
					continue
				}
				seenIDs[entry.ID] = struct{}{}
			}
			st.audit = append(st.audit, entry)
		}
		if len(st.audit) > AdminAuditMaxEntries {
			st.audit = append([]AdminAuditEntry(nil), st.audit[len(st.audit)-AdminAuditMaxEntries:]...)
		}
		st.auditWALOps = walCount
	}
	return nil
}

func (st *adminAuthStore) ensureBuiltinRolesLocked(now time.Time) bool {
	changed := false
	for _, br := range builtinRoles(now) {
		cur, exists := st.roles[br.ID]
		if !exists || cur == nil {
			st.roles[br.ID] = br
			changed = true
			continue
		}
		// Keep built-in metadata & permissions canonical across upgrades.
		if !cur.Builtin || cur.Name != br.Name || !stringSlicesEqual(cur.Permissions, br.Permissions) {
			cur.Builtin = true
			cur.Name = br.Name
			cur.Description = br.Description
			cur.Permissions = append([]string(nil), br.Permissions...)
			cur.UpdatedAt = now
			changed = true
		}
	}
	return changed
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (st *adminAuthStore) saveAuthLocked() error {
	if st.dataDir == "" {
		return nil
	}
	raw, err := json.MarshalIndent(adminAuthPersistFile{
		Version: 1,
		Roles:   st.roles,
		Users:   st.users,
	}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(st.authPath(), raw, 0o600)
}

func (st *adminAuthStore) saveAuditLocked() error {
	if st.dataDir == "" {
		return nil
	}
	entries := st.audit
	if len(entries) > AdminAuditMaxEntries {
		entries = entries[len(entries)-AdminAuditMaxEntries:]
	}
	raw, err := json.MarshalIndent(adminAuditPersistFile{
		Version: 1,
		Entries: entries,
	}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(st.auditPath(), raw, 0o600)
}

func (st *adminAuthStore) compactAuditLocked() error {
	if st.dataDir == "" {
		return nil
	}
	if err := st.saveAuditLocked(); err != nil {
		return err
	}
	st.closeAuditWALFileLocked()
	_ = os.Remove(st.auditWALPath())
	st.auditWALOps = 0
	return nil
}

func (st *adminAuthStore) appendAuditWALLocked(entry AdminAuditEntry) error {
	if st.dataDir == "" {
		return nil
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if st.auditWALFile == nil {
		f, err := os.OpenFile(st.auditWALPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		st.auditWALFile = f
	}
	if _, err := st.auditWALFile.Write(line); err != nil {
		st.closeAuditWALFileLocked()
		return err
	}
	st.auditWALOps++
	if st.auditWALOps >= adminAuditWALCompactOps {
		return st.compactAuditLocked()
	}
	return nil
}

func (st *adminAuthStore) InitialCredentials() (username, password string, generated bool) {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.initialUsername, st.initialPassword, st.initialGenerated
}

func (st *adminAuthStore) findUserByUsernameLocked(username string) *AdminUser {
	target := strings.ToLower(strings.TrimSpace(username))
	for _, u := range st.users {
		if strings.ToLower(u.Username) == target {
			return u
		}
	}
	return nil
}

func (st *adminAuthStore) buildPrincipalLocked(u *AdminUser, sessionToken string) *adminPrincipal {
	role := st.roles[u.RoleID]
	roleName := u.RoleID
	var perms []string
	permSet := make(map[string]struct{})
	if role != nil {
		roleName = role.Name
		perms = append([]string(nil), role.Permissions...)
		for _, p := range role.Permissions {
			permSet[p] = struct{}{}
		}
	}
	var lastLogin *time.Time
	if u.LastLoginAt != nil {
		cp := *u.LastLoginAt
		lastLogin = &cp
	}
	return &adminPrincipal{
		UserID:             u.ID,
		Username:           u.Username,
		DisplayName:        u.DisplayName,
		RoleID:             u.RoleID,
		RoleName:           roleName,
		Permissions:        permSet,
		PermissionList:     perms,
		MustChangePassword: u.MustChangePassword,
		LastLoginAt:        lastLogin,
		SessionToken:       sessionToken,
	}
}

func (st *adminAuthStore) pruneExpiredSessionsLocked(now time.Time) {
	for tok, sess := range st.sessions {
		if !now.Before(sess.ExpiresAt) {
			delete(st.sessions, tok)
		}
	}
}

func (st *adminAuthStore) enforceUserSessionCapLocked(userID string, maxSessions int) {
	if maxSessions <= 0 {
		return
	}
	var userSessions []*adminSession
	for _, sess := range st.sessions {
		if sess != nil && sess.UserID == userID {
			userSessions = append(userSessions, sess)
		}
	}
	if len(userSessions) <= maxSessions {
		return
	}
	sort.Slice(userSessions, func(i, j int) bool {
		if !userSessions[i].CreatedAt.Equal(userSessions[j].CreatedAt) {
			return userSessions[i].CreatedAt.Before(userSessions[j].CreatedAt)
		}
		if userSessions[i].Seq != userSessions[j].Seq {
			return userSessions[i].Seq < userSessions[j].Seq
		}
		return userSessions[i].Token < userSessions[j].Token
	})
	evictCount := len(userSessions) - maxSessions
	for i := 0; i < evictCount; i++ {
		delete(st.sessions, userSessions[i].Token)
	}
}

func (st *adminAuthStore) revokeUserSessionsLocked(userID, keepToken string) int {
	n := 0
	for tok, sess := range st.sessions {
		if sess.UserID == userID && (keepToken == "" || tok != keepToken) {
			delete(st.sessions, tok)
			n++
		}
	}
	return n
}

func (st *adminAuthStore) countEnabledSuperAdminsLocked(excludeUserID string) int {
	count := 0
	for _, u := range st.users {
		if u.ID == excludeUserID {
			continue
		}
		if u.Enabled && u.RoleID == RoleSuperAdmin {
			count++
		}
	}
	return count
}

func (st *adminAuthStore) AuthenticateLogin(username, password, ip string) (*adminPrincipal, string, error) {
	username = strings.TrimSpace(username)
	now := st.nowFn().UTC()

	st.mu.RLock()
	u := st.findUserByUsernameLocked(username)
	if u == nil || !u.Enabled {
		st.mu.RUnlock()
		dummyVerifyAdminPassword(password)
		return nil, "", errors.New("invalid username or password")
	}
	userID := u.ID
	storedHash := u.PasswordHash
	st.mu.RUnlock()

	if !verifyAdminPassword(storedHash, password) {
		return nil, "", errors.New("invalid username or password")
	}
	token, err := connectproto.RandomToken(32)
	if err != nil {
		return nil, "", err
	}

	st.mu.Lock()
	defer st.mu.Unlock()

	u = st.users[userID]
	if u == nil || !u.Enabled || u.PasswordHash != storedHash {
		return nil, "", errors.New("invalid username or password")
	}
	st.pruneExpiredSessionsLocked(now)
	st.nextSessionSeq++
	st.sessions[token] = &adminSession{
		Token:     token,
		UserID:    u.ID,
		CreatedAt: now,
		ExpiresAt: now.Add(AdminSessionTTL),
		LastIP:    ip,
		Seq:       st.nextSessionSeq,
	}
	st.enforceUserSessionCapLocked(u.ID, MaxAdminSessionsPerUser)
	loginTime := now
	u.LastLoginAt = &loginTime
	u.UpdatedAt = now
	_ = st.saveAuthLocked()

	return st.buildPrincipalLocked(u, token), token, nil
}

func (st *adminAuthStore) ValidateSession(token string) *adminPrincipal {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil
	}
	now := st.nowFn().UTC()

	// Fast path under RLock when session is valid, sliding TTL does not need advancement,
	// and periodic expired-session pruning is not yet due.
	st.mu.RLock()
	sess, ok := st.sessions[token]
	if ok && sess != nil && now.Before(sess.ExpiresAt) {
		u := st.users[sess.UserID]
		needSlide := sess.ExpiresAt.Sub(now) < AdminSessionTTL-time.Hour
		needPrune := len(st.sessions) > 1 && (st.lastSessionPrune.IsZero() || now.Sub(st.lastSessionPrune) >= adminSessionPruneGap)
		if u != nil && u.Enabled && !needSlide && !needPrune {
			principal := st.buildPrincipalLocked(u, token)
			st.mu.RUnlock()
			return principal
		}
	}
	st.mu.RUnlock()

	st.mu.Lock()
	defer st.mu.Unlock()

	if st.lastSessionPrune.IsZero() || now.Sub(st.lastSessionPrune) >= adminSessionPruneGap {
		st.pruneExpiredSessionsLocked(now)
		st.lastSessionPrune = now
	}
	sess, ok = st.sessions[token]
	if !ok || sess == nil {
		return nil
	}
	if !now.Before(sess.ExpiresAt) {
		delete(st.sessions, token)
		return nil
	}
	u := st.users[sess.UserID]
	if u == nil || !u.Enabled {
		delete(st.sessions, token)
		return nil
	}
	// Sliding TTL refresh when session has consumed > 1 hour.
	if sess.ExpiresAt.Sub(now) < AdminSessionTTL-time.Hour {
		sess.ExpiresAt = now.Add(AdminSessionTTL)
	}
	return st.buildPrincipalLocked(u, token)
}

func (st *adminAuthStore) LogoutSession(token string) {
	token = strings.TrimSpace(token)
	if token == "" {
		return
	}
	st.mu.Lock()
	delete(st.sessions, token)
	st.mu.Unlock()
}

func (st *adminAuthStore) ChangePassword(userID, currentPassword, newPassword, keepSessionToken string) (*adminPrincipal, int, error) {
	if len(newPassword) < MinAdminPasswordLen {
		return nil, 0, errAdminWeakPassword
	}
	now := st.nowFn().UTC()

	st.mu.RLock()
	u := st.users[userID]
	if u == nil {
		st.mu.RUnlock()
		return nil, 0, errAdminUserNotFound
	}
	storedHash := u.PasswordHash
	st.mu.RUnlock()

	if !verifyAdminPassword(storedHash, currentPassword) {
		return nil, 0, errAdminInvalidPassword
	}
	newHash, err := hashAdminPassword(newPassword)
	if err != nil {
		return nil, 0, err
	}

	st.mu.Lock()
	defer st.mu.Unlock()

	u = st.users[userID]
	if u == nil {
		return nil, 0, errAdminUserNotFound
	}
	if u.PasswordHash != storedHash {
		return nil, 0, errAdminInvalidPassword
	}
	prevHash := u.PasswordHash
	prevMust := u.MustChangePassword
	prevUpdated := u.UpdatedAt
	u.PasswordHash = newHash
	u.MustChangePassword = false
	u.UpdatedAt = now
	if err := st.saveAuthLocked(); err != nil {
		u.PasswordHash = prevHash
		u.MustChangePassword = prevMust
		u.UpdatedAt = prevUpdated
		return nil, 0, err
	}
	revoked := st.revokeUserSessionsLocked(userID, keepSessionToken)
	return st.buildPrincipalLocked(u, keepSessionToken), revoked, nil
}

func (st *adminAuthStore) userViewLocked(u *AdminUser) AdminUserView {
	roleName := u.RoleID
	var perms []string
	if r := st.roles[u.RoleID]; r != nil {
		roleName = r.Name
		perms = append([]string(nil), r.Permissions...)
	}
	active := 0
	now := st.nowFn().UTC()
	for _, s := range st.sessions {
		if s.UserID == u.ID && now.Before(s.ExpiresAt) {
			active++
		}
	}
	var lastLogin *time.Time
	if u.LastLoginAt != nil {
		cp := *u.LastLoginAt
		lastLogin = &cp
	}
	return AdminUserView{
		ID:                 u.ID,
		Username:           u.Username,
		DisplayName:        u.DisplayName,
		RoleID:             u.RoleID,
		RoleName:           roleName,
		Permissions:        perms,
		Enabled:            u.Enabled,
		MustChangePassword: u.MustChangePassword,
		CreatedAt:          u.CreatedAt,
		UpdatedAt:          u.UpdatedAt,
		LastLoginAt:        lastLogin,
		ActiveSessions:     active,
	}
}

func (st *adminAuthStore) ListUsers() []AdminUserView {
	st.mu.RLock()
	defer st.mu.RUnlock()
	out := make([]AdminUserView, 0, len(st.users))
	for _, u := range st.users {
		out = append(out, st.userViewLocked(u))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].Username < out[j].Username
	})
	return out
}

func (st *adminAuthStore) CreateUser(username, displayName, password, roleID string, mustChange bool) (AdminUserView, error) {
	username = strings.TrimSpace(username)
	displayName = strings.TrimSpace(displayName)
	roleID = strings.TrimSpace(roleID)
	if !validAdminUsernameRe.MatchString(username) {
		return AdminUserView{}, errAdminInvalidUsername
	}
	if len(password) < MinAdminPasswordLen {
		return AdminUserView{}, errAdminWeakPassword
	}
	if displayName == "" {
		displayName = username
	}
	now := st.nowFn().UTC()

	st.mu.RLock()
	if st.findUserByUsernameLocked(username) != nil {
		st.mu.RUnlock()
		return AdminUserView{}, errAdminUserExists
	}
	if _, ok := st.roles[roleID]; !ok {
		st.mu.RUnlock()
		return AdminUserView{}, errAdminRoleNotFound
	}
	st.mu.RUnlock()

	hash, err := hashAdminPassword(password)
	if err != nil {
		return AdminUserView{}, err
	}
	uid, err := connectproto.RandomToken(12)
	if err != nil {
		return AdminUserView{}, err
	}

	st.mu.Lock()
	defer st.mu.Unlock()

	if st.findUserByUsernameLocked(username) != nil {
		return AdminUserView{}, errAdminUserExists
	}
	if _, ok := st.roles[roleID]; !ok {
		return AdminUserView{}, errAdminRoleNotFound
	}
	u := &AdminUser{
		ID:                 "usr_" + uid,
		Username:           username,
		DisplayName:        displayName,
		PasswordHash:       hash,
		RoleID:             roleID,
		Enabled:            true,
		MustChangePassword: mustChange,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	st.users[u.ID] = u
	if err := st.saveAuthLocked(); err != nil {
		delete(st.users, u.ID)
		return AdminUserView{}, err
	}
	return st.userViewLocked(u), nil
}

func (st *adminAuthStore) UpdateUser(userID string, displayName, roleID *string, enabled *bool) (AdminUserView, error) {
	now := st.nowFn().UTC()
	st.mu.Lock()
	defer st.mu.Unlock()

	u := st.users[userID]
	if u == nil {
		return AdminUserView{}, errAdminUserNotFound
	}

	nextRole := u.RoleID
	if roleID != nil {
		r := strings.TrimSpace(*roleID)
		if _, ok := st.roles[r]; !ok {
			return AdminUserView{}, errAdminRoleNotFound
		}
		nextRole = r
	}
	nextEnabled := u.Enabled
	if enabled != nil {
		nextEnabled = *enabled
	}

	// Guard: cannot disable or demote the last enabled super_admin.
	if u.Enabled && u.RoleID == RoleSuperAdmin && (!nextEnabled || nextRole != RoleSuperAdmin) {
		if st.countEnabledSuperAdminsLocked(u.ID) == 0 {
			return AdminUserView{}, errAdminLastSuperAdmin
		}
	}

	revokeSessions := (!nextEnabled && u.Enabled) || (nextRole != u.RoleID)
	prevDisplay := u.DisplayName
	prevRole := u.RoleID
	prevEnabled := u.Enabled
	prevUpdated := u.UpdatedAt

	if displayName != nil {
		d := strings.TrimSpace(*displayName)
		if d != "" {
			u.DisplayName = d
		}
	}
	u.RoleID = nextRole
	u.Enabled = nextEnabled
	u.UpdatedAt = now

	if err := st.saveAuthLocked(); err != nil {
		u.DisplayName = prevDisplay
		u.RoleID = prevRole
		u.Enabled = prevEnabled
		u.UpdatedAt = prevUpdated
		return AdminUserView{}, err
	}
	if revokeSessions {
		st.revokeUserSessionsLocked(u.ID, "")
	}
	return st.userViewLocked(u), nil
}

func (st *adminAuthStore) ResetUserPassword(userID, customPassword string) (AdminUserView, string, error) {
	pw := strings.TrimSpace(customPassword)
	if pw == "" {
		gen, err := generateStrongPassword(16)
		if err != nil {
			return AdminUserView{}, "", err
		}
		pw = gen
	} else if len(pw) < MinAdminPasswordLen {
		return AdminUserView{}, "", errAdminWeakPassword
	}
	now := st.nowFn().UTC()

	st.mu.RLock()
	if st.users[userID] == nil {
		st.mu.RUnlock()
		return AdminUserView{}, "", errAdminUserNotFound
	}
	st.mu.RUnlock()

	hash, err := hashAdminPassword(pw)
	if err != nil {
		return AdminUserView{}, "", err
	}

	st.mu.Lock()
	defer st.mu.Unlock()

	u := st.users[userID]
	if u == nil {
		return AdminUserView{}, "", errAdminUserNotFound
	}
	prevHash := u.PasswordHash
	prevMust := u.MustChangePassword
	prevUpdated := u.UpdatedAt
	u.PasswordHash = hash
	u.MustChangePassword = true
	u.UpdatedAt = now
	if err := st.saveAuthLocked(); err != nil {
		u.PasswordHash = prevHash
		u.MustChangePassword = prevMust
		u.UpdatedAt = prevUpdated
		return AdminUserView{}, "", err
	}
	st.revokeUserSessionsLocked(u.ID, "")
	return st.userViewLocked(u), pw, nil
}

func (st *adminAuthStore) DeleteUser(userID string) (string, error) {
	st.mu.Lock()
	defer st.mu.Unlock()

	u := st.users[userID]
	if u == nil {
		return "", errAdminUserNotFound
	}
	if u.Enabled && u.RoleID == RoleSuperAdmin && st.countEnabledSuperAdminsLocked(u.ID) == 0 {
		return "", errAdminLastSuperAdmin
	}
	username := u.Username
	delete(st.users, userID)
	if err := st.saveAuthLocked(); err != nil {
		st.users[userID] = u
		return "", err
	}
	st.revokeUserSessionsLocked(userID, "")
	return username, nil
}

func sanitizePermissions(perms []string) ([]string, error) {
	seen := make(map[string]struct{}, len(perms))
	out := make([]string, 0, len(perms))
	for _, p := range perms {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !IsValidAdminPermission(p) {
			return nil, fmt.Errorf("%w: %s", errAdminInvalidPermission, p)
		}
		if _, dup := seen[p]; !dup {
			seen[p] = struct{}{}
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (st *adminAuthStore) ListRoles() []AdminRoleView {
	st.mu.RLock()
	defer st.mu.RUnlock()
	counts := make(map[string]int, len(st.roles))
	for _, u := range st.users {
		counts[u.RoleID]++
	}
	out := make([]AdminRoleView, 0, len(st.roles))
	for _, r := range st.roles {
		cp := *r
		cp.Permissions = append([]string(nil), r.Permissions...)
		out = append(out, AdminRoleView{
			AdminRole: cp,
			UserCount: counts[r.ID],
		})
	}
	orderRank := map[string]int{RoleSuperAdmin: 0, RoleOperator: 1, RoleViewer: 2}
	sort.Slice(out, func(i, j int) bool {
		ri, oki := orderRank[out[i].ID]
		rj, okj := orderRank[out[j].ID]
		if oki && okj {
			return ri < rj
		}
		if oki != okj {
			return oki
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (st *adminAuthStore) CreateRole(id, name, description string, perms []string) (AdminRoleView, error) {
	id = strings.ToLower(strings.TrimSpace(id))
	name = strings.TrimSpace(name)
	description = strings.TrimSpace(description)
	if id == "" {
		tok, err := connectproto.RandomToken(6)
		if err != nil {
			return AdminRoleView{}, err
		}
		id = "role_" + strings.ToLower(tok)
	}
	if !validRoleIDRe.MatchString(id) {
		return AdminRoleView{}, errAdminInvalidRoleID
	}
	if name == "" {
		name = id
	}
	cleanPerms, err := sanitizePermissions(perms)
	if err != nil {
		return AdminRoleView{}, err
	}
	now := st.nowFn().UTC()

	st.mu.Lock()
	defer st.mu.Unlock()
	if _, exists := st.roles[id]; exists {
		return AdminRoleView{}, errAdminRoleExists
	}
	role := &AdminRole{
		ID:          id,
		Name:        name,
		Description: description,
		Builtin:     false,
		Permissions: cleanPerms,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	st.roles[id] = role
	if err := st.saveAuthLocked(); err != nil {
		delete(st.roles, id)
		return AdminRoleView{}, err
	}
	cp := *role
	cp.Permissions = append([]string(nil), role.Permissions...)
	return AdminRoleView{AdminRole: cp, UserCount: 0}, nil
}

func (st *adminAuthStore) UpdateRole(id string, name, description *string, perms *[]string) (AdminRoleView, error) {
	now := st.nowFn().UTC()
	st.mu.Lock()
	defer st.mu.Unlock()

	r := st.roles[id]
	if r == nil {
		return AdminRoleView{}, errAdminRoleNotFound
	}
	if r.Builtin {
		return AdminRoleView{}, errAdminBuiltinRoleLocked
	}
	prevName := r.Name
	prevDesc := r.Description
	prevPerms := r.Permissions
	prevUpdated := r.UpdatedAt

	if name != nil && strings.TrimSpace(*name) != "" {
		r.Name = strings.TrimSpace(*name)
	}
	if description != nil {
		r.Description = strings.TrimSpace(*description)
	}
	if perms != nil {
		cleanPerms, err := sanitizePermissions(*perms)
		if err != nil {
			r.Name = prevName
			r.Description = prevDesc
			return AdminRoleView{}, err
		}
		r.Permissions = cleanPerms
	}
	r.UpdatedAt = now
	if err := st.saveAuthLocked(); err != nil {
		r.Name = prevName
		r.Description = prevDesc
		r.Permissions = prevPerms
		r.UpdatedAt = prevUpdated
		return AdminRoleView{}, err
	}
	userCount := 0
	for _, u := range st.users {
		if u.RoleID == id {
			userCount++
		}
	}
	cp := *r
	cp.Permissions = append([]string(nil), r.Permissions...)
	return AdminRoleView{AdminRole: cp, UserCount: userCount}, nil
}

func (st *adminAuthStore) DeleteRole(id string) error {
	st.mu.Lock()
	defer st.mu.Unlock()

	r := st.roles[id]
	if r == nil {
		return errAdminRoleNotFound
	}
	if r.Builtin {
		return errAdminBuiltinRoleLocked
	}
	for _, u := range st.users {
		if u.RoleID == id {
			return errAdminRoleInUse
		}
	}
	delete(st.roles, id)
	if err := st.saveAuthLocked(); err != nil {
		st.roles[id] = r
		return err
	}
	return nil
}

// AppendAudit appends a bounded audit record and persists to audit.json when SyncDataDir is configured.
func (st *adminAuthStore) AppendAudit(actor, actorRole, action, target, ip, result, detail string) {
	if st == nil {
		return
	}
	now := st.nowFn().UTC()
	idTok, _ := connectproto.RandomToken(8)
	entry := AdminAuditEntry{
		ID:        "aud_" + idTok,
		Timestamp: now.Format(time.RFC3339),
		Actor:     actor,
		ActorRole: actorRole,
		Action:    action,
		Target:    target,
		IP:        ip,
		Result:    result,
		Detail:    detail,
	}
	st.mu.Lock()
	st.audit = append(st.audit, entry)
	if len(st.audit) >= AdminAuditMaxEntries+adminAuditWALCompactOps {
		// Trim once per compaction window instead of copying 2,000 structs on every append.
		copy(st.audit, st.audit[len(st.audit)-AdminAuditMaxEntries:])
		clear(st.audit[AdminAuditMaxEntries:])
		st.audit = st.audit[:AdminAuditMaxEntries]
	}
	if err := st.appendAuditWALLocked(entry); err != nil {
		_ = st.compactAuditLocked()
	}
	st.mu.Unlock()
}

func (st *adminAuthStore) AuditCount() int {
	if st == nil {
		return 0
	}
	st.mu.RLock()
	defer st.mu.RUnlock()
	if len(st.audit) > AdminAuditMaxEntries {
		return AdminAuditMaxEntries
	}
	return len(st.audit)
}

// ListAudit returns audit entries newest-first, optionally filtered by action prefix, result, or query string.
func (st *adminAuthStore) ListAudit(actionFilter, resultFilter, query string, limit int) []AdminAuditEntry {
	if st == nil {
		return []AdminAuditEntry{}
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	actionFilter = strings.ToLower(strings.TrimSpace(actionFilter))
	resultFilter = strings.ToLower(strings.TrimSpace(resultFilter))
	query = strings.ToLower(strings.TrimSpace(query))

	st.mu.RLock()
	defer st.mu.RUnlock()

	out := make([]AdminAuditEntry, 0, minInt(limit, len(st.audit)))
	for i := len(st.audit) - 1; i >= 0 && len(out) < limit; i-- {
		e := st.audit[i]
		if actionFilter != "" && !strings.HasPrefix(strings.ToLower(e.Action), actionFilter) {
			continue
		}
		if resultFilter != "" && strings.ToLower(e.Result) != resultFilter {
			continue
		}
		if query != "" {
			hay := strings.ToLower(e.Actor + " " + e.Action + " " + e.Target + " " + e.IP + " " + e.Detail)
			if !strings.Contains(hay, query) {
				continue
			}
		}
		out = append(out, e)
	}
	return out
}

// runtimeEventBuffer stores bounded in-memory runtime security/error events.
type runtimeEventBuffer struct {
	mu      sync.RWMutex
	nowFn   func() time.Time
	entries []RuntimeEvent
}

func newRuntimeEventBuffer(nowFn func() time.Time) *runtimeEventBuffer {
	if nowFn == nil {
		nowFn = time.Now
	}
	return &runtimeEventBuffer{
		nowFn:   nowFn,
		entries: make([]RuntimeEvent, 0, 64),
	}
}

func (b *runtimeEventBuffer) Record(severity, category, source, code, message string) {
	if b == nil {
		return
	}
	now := b.nowFn().UTC()
	idTok, _ := connectproto.RandomToken(8)
	ev := RuntimeEvent{
		ID:        "evt_" + idTok,
		Timestamp: now.Format(time.RFC3339),
		Severity:  severity,
		Category:  category,
		Source:    source,
		Code:      code,
		Message:   message,
	}
	b.mu.Lock()
	b.entries = append(b.entries, ev)
	if len(b.entries) > RuntimeEventMaxEntries {
		b.entries = append([]RuntimeEvent(nil), b.entries[len(b.entries)-RuntimeEventMaxEntries:]...)
	}
	b.mu.Unlock()
}

func (b *runtimeEventBuffer) List(severityFilter, categoryFilter, query string, limit int) []RuntimeEvent {
	if b == nil {
		return []RuntimeEvent{}
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	severityFilter = strings.ToLower(strings.TrimSpace(severityFilter))
	categoryFilter = strings.ToLower(strings.TrimSpace(categoryFilter))
	query = strings.ToLower(strings.TrimSpace(query))

	b.mu.RLock()
	defer b.mu.RUnlock()

	out := make([]RuntimeEvent, 0, minInt(limit, len(b.entries)))
	for i := len(b.entries) - 1; i >= 0 && len(out) < limit; i-- {
		e := b.entries[i]
		if severityFilter != "" && strings.ToLower(e.Severity) != severityFilter {
			continue
		}
		if categoryFilter != "" && strings.ToLower(e.Category) != categoryFilter {
			continue
		}
		if query != "" {
			hay := strings.ToLower(e.Category + " " + e.Source + " " + e.Code + " " + e.Message)
			if !strings.Contains(hay, query) {
				continue
			}
		}
		out = append(out, e)
	}
	return out
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
