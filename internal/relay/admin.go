package relay

import (
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

const maxAdminJSONBodyBytes = 1 << 20 // 1 MiB limit for admin JSON payloads

func isAllowedAdminOrigin(origin, reqHost string) bool {
	u, err := url.Parse(strings.TrimSpace(origin))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	if reqHost != "" && strings.EqualFold(u.Host, reqHost) {
		return true
	}
	hostname := strings.ToLower(u.Hostname())
	return hostname == "localhost" || hostname == "127.0.0.1" || hostname == "::1"
}

// applyAdminCORS sets restricted CORS headers for same-host or loopback origins only.
// Returns true if the request was a preflight OPTIONS request and has already been handled.
func applyAdminCORS(w http.ResponseWriter, r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return false
	}
	if isAllowedAdminOrigin(origin, r.Host) {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Admin-Token")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return true
		}
		return false
	}
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	return false
}

func decodeAdminJSON(w http.ResponseWriter, r *http.Request, dst any, allowEmpty bool) bool {
	if r.Body == nil {
		if allowEmpty {
			return true
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json", "code": "bad_request"})
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAdminJSONBodyBytes)
	err := json.NewDecoder(r.Body).Decode(dst)
	if err == nil {
		return true
	}
	if allowEmpty && errors.Is(err, io.EOF) {
		return true
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "request body too large", "code": "body_too_large"})
		return false
	}
	writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json", "code": "bad_request"})
	return false
}

//go:embed admin_ui/index.html
var adminUIHTML []byte

// AdminOverviewResponse summarizes zero-knowledge relay operational metrics.
type AdminOverviewResponse struct {
	SyncEnabled        bool   `json:"syncEnabled"`
	RegistrationMode   string `json:"registrationMode"`
	TotalSpaces        int    `json:"totalSpaces"`
	OnlineDesktop      int    `json:"onlineDesktop"`
	OnlineMobile       int    `json:"onlineMobile"`
	ConnectHostsOnline int    `json:"connectHostsOnline"`
	TotalUsedBytes     int64  `json:"totalUsedBytes"`
	TotalQuotaBytes    int64  `json:"totalQuotaBytes"`
	Requests24h        int64  `json:"requests24h"`
	RateLimits24h      int64  `json:"rateLimits24h"`
	Errors24h          int64  `json:"errors24h"`
	UptimeSec          int64  `json:"uptimeSec"`
	ServerTimeMs       int64  `json:"serverTimeMs"`
}

// canonicalAdminPath strips any reverse-proxy subpath prefix before "/admin"
// (e.g. "/starhelm-relay/admin/api/overview" -> "/admin/api/overview", "/starhelm-relay/admin" -> "/admin")
// while refusing to hijack tunnel (/h/...) or sync API (/v1/...) paths.
func canonicalAdminPath(p string) (string, bool) {
	if p == "/admin" || strings.HasPrefix(p, "/admin/") {
		return p, true
	}
	if strings.HasPrefix(p, "/h/") || strings.HasPrefix(p, "/v1/") {
		return "", false
	}
	if strings.HasSuffix(p, "/admin") {
		return "/admin", true
	}
	if idx := strings.Index(p, "/admin/"); idx >= 0 {
		return p[idx:], true
	}
	return "", false
}

// AdminHandler returns the HTTP handler for the embedded lightweight admin console (/admin and /admin/api/*).
// Returns 404 for all requests when ServerConfig.AdminToken is empty.
func (s *Server) AdminHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(s.cfg.AdminToken) == "" {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "admin console disabled", "code": "not_found"})
			return
		}
		if applyAdminCORS(w, r) {
			return
		}
		// Allow direct root "/" on dedicated AdminAddr listener to redirect to /admin.
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/admin", http.StatusFound)
			return
		}
		if _, ok := canonicalAdminPath(r.URL.Path); ok {
			s.handleAdminRoute(w, r)
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
	})
}

func (s *Server) handleAdminRoute(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(s.cfg.AdminToken) == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "admin console disabled", "code": "not_found"})
		return
	}

	p, ok := canonicalAdminPath(r.URL.Path)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
		return
	}
	if p == "/admin" || p == "/admin/" || p == "/admin/index.html" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(adminUIHTML)
		}
		return
	}

	if !strings.HasPrefix(p, "/admin/api/") {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
		return
	}

	ip := clientIP(r)
	now := s.nowFn()
	if s.adminAuthRL != nil && s.adminAuthRL.IsLimited(ip, now.UnixMilli()) {
		if s.syncStore != nil {
			s.syncStore.globalRateLimits.Inc(now)
		}
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": "too many failed admin auth attempts",
			"code":  "rate_limited",
		})
		return
	}

	if !s.verifyAdminToken(r) {
		if s.adminAuthRL != nil {
			s.adminAuthRL.Record(ip, now.UnixMilli())
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"error": "unauthorized",
			"code":  "unauthorized",
		})
		return
	}

	sub := strings.TrimPrefix(p, "/admin/api/")
	switch {
	case sub == "overview":
		s.handleAdminOverview(w, r)
	case sub == "config":
		s.handleAdminConfig(w, r)
	case sub == "invites":
		s.handleAdminInvites(w, r)
	case strings.HasPrefix(sub, "invites/"):
		s.handleAdminInviteItem(w, r, strings.TrimPrefix(sub, "invites/"))
	case sub == "spaces":
		s.handleAdminSpaces(w, r)
	case strings.HasPrefix(sub, "spaces/"):
		s.handleAdminSpaceItem(w, r, strings.TrimPrefix(sub, "spaces/"))
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
	}
}

func (s *Server) verifyAdminToken(r *http.Request) bool {
	expected := strings.TrimSpace(s.cfg.AdminToken)
	if expected == "" {
		return false
	}
	var got string
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); auth != "" {
		if len(auth) >= 7 && strings.EqualFold(auth[:7], "Bearer ") {
			got = strings.TrimSpace(auth[7:])
		}
	}
	if got == "" {
		got = strings.TrimSpace(r.Header.Get("X-Admin-Token"))
	}
	if got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

func (s *Server) handleAdminOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	now := s.nowFn()
	resp := AdminOverviewResponse{
		SyncEnabled:        s.syncStore != nil,
		RegistrationMode:   RegistrationModeInviteOnly,
		ConnectHostsOnline: s.HostsOnline(),
		UptimeSec:          int64(now.Sub(s.startedAt).Seconds()),
		ServerTimeMs:       now.UnixMilli(),
	}
	if s.syncStore != nil {
		summaries, regMode, reqs, rl, errs := s.syncStore.AdminOverviewSnapshot()
		resp.RegistrationMode = regMode
		resp.TotalSpaces = len(summaries)
		resp.Requests24h = reqs
		resp.RateLimits24h = rl
		resp.Errors24h = errs
		for _, sp := range summaries {
			resp.OnlineDesktop += sp.OnlineDesktop
			resp.OnlineMobile += sp.OnlineMobile
			resp.TotalUsedBytes += sp.UsedBytes
			resp.TotalQuotaBytes += sp.QuotaBytes
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAdminConfig(w http.ResponseWriter, r *http.Request) {
	if s.syncStore == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "sync blind mailbox disabled", "code": "sync_disabled"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"registrationMode": s.syncStore.GetRegistrationMode(),
		})
	case http.MethodPut, http.MethodPost, http.MethodPatch:
		var body struct {
			RegistrationMode string `json:"registrationMode"`
		}
		if !decodeAdminJSON(w, r, &body, false) {
			return
		}
		mode := strings.TrimSpace(body.RegistrationMode)
		if err := s.syncStore.SetRegistrationMode(mode); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "invalid_mode"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":               true,
			"registrationMode": mode,
		})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAdminInvites(w http.ResponseWriter, r *http.Request) {
	if s.syncStore == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "sync blind mailbox disabled", "code": "sync_disabled"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{
			"invites": s.syncStore.ListInvites(),
		})
	case http.MethodPost:
		var req struct {
			Note           string `json:"note"`
			ExpiresInHours int    `json:"expiresInHours"`
			ExpiresInSec   int64  `json:"expiresInSec"`
			NoExpiry       bool   `json:"noExpiry"`
			QuotaBytes     int64  `json:"quotaBytes"`
		}
		if !decodeAdminJSON(w, r, &req, true) {
			return
		}
		var ttl time.Duration
		switch {
		case req.NoExpiry:
			ttl = 0
		case req.ExpiresInSec > 0:
			ttl = time.Duration(req.ExpiresInSec) * time.Second
		case req.ExpiresInHours > 0:
			ttl = time.Duration(req.ExpiresInHours) * time.Hour
		default:
			ttl = 72 * time.Hour
		}
		inv, err := s.syncStore.CreateInvite(strings.TrimSpace(req.Note), ttl, req.QuotaBytes)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
			return
		}
		writeJSON(w, http.StatusCreated, inv)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAdminInviteItem(w http.ResponseWriter, r *http.Request, rest string) {
	if s.syncStore == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "sync blind mailbox disabled", "code": "sync_disabled"})
		return
	}
	token := rest
	isRevoke := false
	if strings.HasSuffix(rest, "/revoke") {
		token = strings.TrimSuffix(rest, "/revoke")
		isRevoke = true
	}
	token = strings.Trim(token, "/")
	if token == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
		return
	}
	if (r.Method == http.MethodDelete && !isRevoke) || (r.Method == http.MethodPost && isRevoke) {
		inv, err := s.syncStore.RevokeInvite(token)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error(), "code": "not_found"})
			return
		}
		writeJSON(w, http.StatusOK, inv)
		return
	}
	w.WriteHeader(http.StatusMethodNotAllowed)
}

func (s *Server) handleAdminSpaces(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if s.syncStore == nil {
		writeJSON(w, http.StatusOK, map[string]any{"spaces": []SyncSpaceAdminSummary{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"spaces": s.syncStore.ListSpacesAdmin(),
	})
}

func (s *Server) handleAdminSpaceItem(w http.ResponseWriter, r *http.Request, rest string) {
	if s.syncStore == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "sync blind mailbox disabled", "code": "sync_disabled"})
		return
	}
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || !isValidSpaceID(parts[0]) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "invalid spaceId", "code": "not_found"})
		return
	}
	spaceID := parts[0]

	if len(parts) == 2 && r.Method == http.MethodPost {
		action := parts[1]
		switch action {
		case "freeze":
			frozen := true
			var body struct {
				Frozen *bool `json:"frozen"`
			}
			if !decodeAdminJSON(w, r, &body, true) {
				return
			}
			if body.Frozen != nil {
				frozen = *body.Frozen
			}
			summary, err := s.syncStore.UpdateSpaceAdmin(spaceID, nil, nil, &frozen)
			if err != nil {
				s.writeAdminSpaceErr(w, err)
				return
			}
			writeJSON(w, http.StatusOK, summary)
			return
		case "unfreeze":
			frozen := false
			summary, err := s.syncStore.UpdateSpaceAdmin(spaceID, nil, nil, &frozen)
			if err != nil {
				s.writeAdminSpaceErr(w, err)
				return
			}
			writeJSON(w, http.StatusOK, summary)
			return
		default:
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
			return
		}
	}

	if len(parts) != 1 {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
		return
	}

	switch r.Method {
	case http.MethodPatch, http.MethodPut:
		var req struct {
			Remark     *string `json:"remark"`
			QuotaBytes *int64  `json:"quotaBytes"`
			Frozen     *bool   `json:"frozen"`
		}
		if !decodeAdminJSON(w, r, &req, false) {
			return
		}
		if req.QuotaBytes != nil && *req.QuotaBytes <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "quotaBytes must be positive", "code": "invalid_quota"})
			return
		}
		summary, err := s.syncStore.UpdateSpaceAdmin(spaceID, req.Remark, req.QuotaBytes, req.Frozen)
		if err != nil {
			s.writeAdminSpaceErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, summary)
	case http.MethodDelete:
		if err := s.syncStore.DeleteSpaceAdmin(spaceID); err != nil {
			s.writeAdminSpaceErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "spaceId": spaceID})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) writeAdminSpaceErr(w http.ResponseWriter, err error) {
	if errors.Is(err, errSyncSpaceNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error(), "code": "space_not_found"})
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
}

// Store admin operations.

func (st *syncStore) GetRegistrationMode() string {
	st.mu.RLock()
	defer st.mu.RUnlock()
	return st.registrationMode
}

func (st *syncStore) SetRegistrationMode(mode string) error {
	if !isValidRegistrationMode(mode) {
		return errors.New("registrationMode must be invite_only, open, or closed")
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.registrationMode = mode
	return st.saveAdminStateLocked()
}

func computeInviteStatus(inv *SyncInviteToken, now time.Time) string {
	switch {
	case inv.UsedAt != nil:
		return "used"
	case inv.Revoked:
		return "revoked"
	case inv.ExpiresAt != nil && now.After(*inv.ExpiresAt):
		return "expired"
	default:
		return "active"
	}
}

func (st *syncStore) CreateInvite(note string, ttl time.Duration, quotaBytes int64) (SyncInviteToken, error) {
	randTok, err := connectproto.RandomToken(18)
	if err != nil {
		return SyncInviteToken{}, err
	}
	now := st.nowFn().UTC()
	inv := &SyncInviteToken{
		Token:      "sh_inv_" + randTok,
		Note:       note,
		QuotaBytes: quotaBytes,
		CreatedAt:  now,
	}
	if ttl > 0 {
		exp := now.Add(ttl)
		inv.ExpiresAt = &exp
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	st.invites[inv.Token] = inv
	if err := st.saveAdminStateLocked(); err != nil {
		delete(st.invites, inv.Token)
		return SyncInviteToken{}, err
	}
	out := *inv
	out.Status = computeInviteStatus(inv, now)
	return out, nil
}

func (st *syncStore) ListInvites() []SyncInviteToken {
	now := st.nowFn().UTC()
	st.mu.RLock()
	out := make([]SyncInviteToken, 0, len(st.invites))
	for _, inv := range st.invites {
		cp := *inv
		cp.Status = computeInviteStatus(inv, now)
		out = append(out, cp)
	}
	st.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

func (st *syncStore) RevokeInvite(token string) (SyncInviteToken, error) {
	now := st.nowFn().UTC()
	st.mu.Lock()
	defer st.mu.Unlock()
	inv, ok := st.invites[token]
	if !ok || inv == nil {
		return SyncInviteToken{}, errors.New("invite token not found")
	}
	inv.Revoked = true
	if err := st.saveAdminStateLocked(); err != nil {
		return SyncInviteToken{}, err
	}
	cp := *inv
	cp.Status = computeInviteStatus(inv, now)
	return cp, nil
}

func (st *syncStore) summarizeSpace(e *syncSpaceEntry, now time.Time) SyncSpaceAdminSummary {
	var usedBytes int64
	var breakdown SyncObjectBreakdown
	var meta syncSpaceAdminMeta
	var grp domain.SyncSpaceGroup
	var lastActive time.Time

	if err := st.acquireSpaceRLockReady(e, now.UnixMilli()); err == nil {
		usedBytes = e.usedBytes
		breakdown = e.breakdown
		meta = e.meta
		grp = e.group
		lastActive = e.effectiveLastActive()
		e.mu.RUnlock()
	} else {
		e.mu.RLock()
		usedBytes = e.usedBytes
		breakdown = e.breakdown
		meta = e.meta
		grp = e.group
		lastActive = e.effectiveLastActive()
		e.mu.RUnlock()
	}

	deskMembers := 0
	mobMembers := 0
	for _, m := range grp.Members {
		switch m.Role {
		case domain.SyncRoleDesktopAdmin:
			deskMembers++
		case domain.SyncRoleMobileClient:
			mobMembers++
		}
	}
	onlineDesk, onlineMob := e.onlineCounts()
	quota := meta.QuotaBytes
	if quota <= 0 {
		quota = domain.DefaultSyncQuotaBytes
	}
	return SyncSpaceAdminSummary{
		SpaceID:        e.spaceID,
		Remark:         meta.Remark,
		Epoch:          grp.Epoch,
		MemberCount:    len(grp.Members),
		DesktopMembers: deskMembers,
		MobileMembers:  mobMembers,
		OnlineDesktop:  onlineDesk,
		OnlineMobile:   onlineMob,
		UsedBytes:      usedBytes,
		QuotaBytes:     quota,
		Objects:        breakdown,
		Frozen:         meta.Frozen,
		CreatedAt:      meta.CreatedAt,
		LastActiveAt:   lastActive,
		Requests24h:    e.reqs24h.Sum(now),
	}
}

func (st *syncStore) ListSpacesAdmin() []SyncSpaceAdminSummary {
	now := st.nowFn().UTC()
	st.mu.RLock()
	entries := make([]*syncSpaceEntry, 0, len(st.spaces))
	for _, e := range st.spaces {
		entries = append(entries, e)
	}
	st.mu.RUnlock()

	out := make([]SyncSpaceAdminSummary, 0, len(entries))
	for _, e := range entries {
		out = append(out, st.summarizeSpace(e, now))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastActiveAt.Equal(out[j].LastActiveAt) {
			return out[i].LastActiveAt.After(out[j].LastActiveAt)
		}
		return out[i].SpaceID < out[j].SpaceID
	})
	return out
}

func (st *syncStore) AdminOverviewSnapshot() (spaces []SyncSpaceAdminSummary, regMode string, reqs24h, rateLimits24h, errors24h int64) {
	now := st.nowFn().UTC()
	st.mu.RLock()
	regMode = st.registrationMode
	entries := make([]*syncSpaceEntry, 0, len(st.spaces))
	for _, e := range st.spaces {
		entries = append(entries, e)
	}
	st.mu.RUnlock()

	spaces = make([]SyncSpaceAdminSummary, 0, len(entries))
	for _, e := range entries {
		spaces = append(spaces, st.summarizeSpace(e, now))
	}
	return spaces, regMode, st.globalReqs.Sum(now), st.globalRateLimits.Sum(now), st.globalErrors.Sum(now)
}

func (st *syncStore) UpdateSpaceAdmin(spaceID string, remark *string, quotaBytes *int64, frozen *bool) (SyncSpaceAdminSummary, error) {
	e := st.getSpace(spaceID)
	if e == nil {
		return SyncSpaceAdminSummary{}, errSyncSpaceNotFound
	}
	e.mu.Lock()
	if remark != nil {
		e.meta.Remark = strings.TrimSpace(*remark)
	}
	if quotaBytes != nil && *quotaBytes > 0 {
		e.meta.QuotaBytes = *quotaBytes
	}
	if frozen != nil {
		e.meta.Frozen = *frozen
	}
	e.syncLastActiveFromAtomicLocked()
	now := st.nowFn().UTC()
	err := st.saveSpaceMetaLocked(e.meta)
	if err == nil {
		e.lastMetaFlushNs.Store(now.UnixNano())
	}
	e.mu.Unlock()
	if err != nil {
		return SyncSpaceAdminSummary{}, err
	}
	return st.summarizeSpace(e, now), nil
}

func (st *syncStore) DeleteSpaceAdmin(spaceID string) error {
	st.mu.Lock()
	e, ok := st.spaces[spaceID]
	if !ok {
		st.mu.Unlock()
		return errSyncSpaceNotFound
	}
	delete(st.spaces, spaceID)
	st.mu.Unlock()

	e.closeAllSubscribers()

	e.mu.Lock()
	defer e.mu.Unlock()
	if err := os.RemoveAll(st.spaceDir(spaceID)); err != nil {
		return err
	}
	if err := os.Remove(st.spaceAdminMetaPath(spaceID)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
