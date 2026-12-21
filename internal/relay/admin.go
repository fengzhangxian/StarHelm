package relay

import (
	"bytes"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
)

const maxAdminJSONBodyBytes = 1 << 20 // 1 MiB limit for admin JSON payloads

//go:embed admin_ui/*
var adminUIFS embed.FS

func isLoopbackHost(hostPort string) bool {
	h := strings.TrimSpace(hostPort)
	if h == "" {
		return false
	}
	if parsedHost, _, err := net.SplitHostPort(h); err == nil {
		h = parsedHost
	}
	h = strings.ToLower(strings.Trim(h, "[]"))
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

func normalizeOriginHostPort(scheme, hostPort string) string {
	h := strings.TrimSpace(hostPort)
	if h == "" {
		return ""
	}
	scheme = strings.ToLower(strings.TrimSpace(scheme))
	host := h
	port := ""
	if parsedHost, parsedPort, err := net.SplitHostPort(h); err == nil {
		host = parsedHost
		port = parsedPort
	} else {
		host = strings.Trim(h, "[]")
	}
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return ""
	}
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		return net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

func isAllowedAdminOrigin(origin, reqHost string, publicBaseURLs ...string) bool {
	u, err := url.Parse(strings.TrimSpace(origin))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	normOriginHost := normalizeOriginHostPort(u.Scheme, u.Host)
	if normOriginHost == "" {
		return false
	}
	if reqHost != "" && normOriginHost == normalizeOriginHostPort(u.Scheme, reqHost) {
		return true
	}
	for _, pubBase := range publicBaseURLs {
		pubBase = strings.TrimSpace(pubBase)
		if pubBase == "" {
			continue
		}
		pu, pErr := url.Parse(pubBase)
		if pErr != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
			continue
		}
		if strings.EqualFold(u.Scheme, pu.Scheme) && normOriginHost == normalizeOriginHostPort(pu.Scheme, pu.Host) {
			return true
		}
	}
	// Only permit cross-port loopback origins (e.g. Vite dev server) when the server itself is served on loopback.
	return isLoopbackHost(reqHost) && isLoopbackHost(u.Hostname())
}

// applyAdminCORS sets restricted CORS headers for same-host, configured PublicBaseURL, or loopback origins only.
// Returns true if the request was a preflight OPTIONS request and has already been handled.
func (s *Server) applyAdminCORS(w http.ResponseWriter, r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return false
	}
	if isAllowedAdminOrigin(origin, r.Host, s.cfg.PublicBaseURL) {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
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

func isHTTPSRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func setAdminSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     AdminSessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPSRequest(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(AdminSessionTTL.Seconds()),
	})
}

func clearAdminSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     AdminSessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPSRequest(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
	})
}

func isAdminJSONContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	if !strings.HasPrefix(ct, "application/json") {
		return false
	}
	if len(ct) == len("application/json") {
		return true
	}
	next := ct[len("application/json")]
	return next == ';' || next == ' ' || next == '\t'
}

func hasAdminSessionCookie(r *http.Request) bool {
	c, err := r.Cookie(AdminSessionCookieName)
	return err == nil && strings.TrimSpace(c.Value) != ""
}

func (s *Server) checkAdminCSRF(w http.ResponseWriter, r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && !isAllowedAdminOrigin(origin, r.Host, s.cfg.PublicBaseURL) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "cross-origin admin request blocked",
			"code":  "csrf_forbidden",
		})
		return false
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "cross-site admin request blocked",
			"code":  "csrf_forbidden",
		})
		return false
	}
	return true
}

func decodeAdminJSON(w http.ResponseWriter, r *http.Request, dst any, allowEmpty bool) bool {
	if r.Body == nil || r.Body == http.NoBody {
		if allowEmpty {
			return true
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json", "code": "bad_request"})
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAdminJSONBodyBytes)
	clearDeadline := withBodyReadDeadline(w, defaultBodyReadDeadline)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			clearDeadline()
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "request body too large", "code": "body_too_large"})
			return false
		}
		if os.IsTimeout(err) {
			w.Header().Set("Connection", "close")
			writeJSON(w, http.StatusRequestTimeout, map[string]any{"error": "request body read timeout", "code": "request_timeout"})
			return false
		}
		clearDeadline()
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json", "code": "bad_request"})
		return false
	}
	clearDeadline()
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		if allowEmpty {
			return true
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json", "code": "bad_request"})
		return false
	}
	// For cookie-authenticated requests with non-empty bodies, require application/json Content-Type
	// to block CORS-simple-request CSRF (e.g. text/plain or application/x-www-form-urlencoded).
	// Headless Bearer/X-Admin-Token API clients without session cookies remain unaffected.
	if hasAdminSessionCookie(r) && !isAdminJSONContentType(r.Header.Get("Content-Type")) {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{
			"error": "content-type must be application/json",
			"code":  "unsupported_media_type",
		})
		return false
	}
	if err := json.NewDecoder(bytes.NewReader(trimmed)).Decode(dst); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json", "code": "bad_request"})
		return false
	}
	return true
}

// AdminRequestBreakdown24h categorizes 24-hour relay requests by endpoint family.
type AdminRequestBreakdown24h struct {
	SyncList     int64 `json:"syncList"`
	SyncLease    int64 `json:"syncLease"`
	SyncObject   int64 `json:"syncObject"`
	ConnectProxy int64 `json:"connectProxy"`
}

// AdminOverviewResponse summarizes zero-knowledge relay operational metrics.
type AdminOverviewResponse struct {
	SyncEnabled         bool                      `json:"syncEnabled"`
	RegistrationMode    string                    `json:"registrationMode"`
	TotalSpaces         int                       `json:"totalSpaces"`
	OnlineDesktop       int                       `json:"onlineDesktop"`
	OnlineMobile        int                       `json:"onlineMobile"`
	ConnectHostsOnline  int                       `json:"connectHostsOnline"`
	TotalUsedBytes      int64                     `json:"totalUsedBytes"`
	TotalQuotaBytes     int64                     `json:"totalQuotaBytes"`
	Requests24h         int64                     `json:"requests24h"`
	RateLimits24h       int64                     `json:"rateLimits24h"`
	Errors24h           int64                     `json:"errors24h"`
	RequestBreakdown24h *AdminRequestBreakdown24h `json:"requestBreakdown24h,omitempty"`
	UptimeSec           int64                     `json:"uptimeSec"`
	ServerTimeMs        int64                     `json:"serverTimeMs"`
	PushSummary         *PushStatusResponse       `json:"pushSummary,omitempty"`
	AuditCount          int                       `json:"auditCount"`
	RecentAudit         []AdminAuditEntry         `json:"recentAudit,omitempty"`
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

// AdminHandler returns the HTTP handler for the embedded admin console (/admin and /admin/api/*).
// Returns 404 for all requests when admin console is disabled.
func (s *Server) AdminHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.AdminEnabled() {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "admin console disabled", "code": "not_found"})
			return
		}
		if s.applyAdminCORS(w, r) {
			return
		}
		// Allow direct root "/" on dedicated AdminAddr listener to redirect to /admin/.
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/admin/", http.StatusFound)
			return
		}
		if _, ok := canonicalAdminPath(r.URL.Path); ok {
			s.handleAdminRoute(w, r)
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
	})
}

func (s *Server) serveEmbeddedAsset(w http.ResponseWriter, r *http.Request, assetPath, contentType, cacheControl string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	data, err := adminUIFS.ReadFile(assetPath)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "asset not found", "code": "not_found"})
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(data)
	}
}

func (s *Server) handleAdminRoute(w http.ResponseWriter, r *http.Request) {
	if !s.AdminEnabled() {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "admin console disabled", "code": "not_found"})
		return
	}

	p, ok := canonicalAdminPath(r.URL.Path)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
		return
	}

	switch p {
	case "/admin", "/admin/", "/admin/index.html":
		s.serveEmbeddedAsset(w, r, "admin_ui/index.html", "text/html; charset=utf-8", "no-store")
		return
	case "/admin/app.css":
		s.serveEmbeddedAsset(w, r, "admin_ui/app.css", "text/css; charset=utf-8", "no-cache")
		return
	case "/admin/app.js":
		s.serveEmbeddedAsset(w, r, "admin_ui/app.js", "application/javascript; charset=utf-8", "no-cache")
		return
	}

	if !strings.HasPrefix(p, "/admin/api/") {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
		return
	}

	if !s.checkAdminCSRF(w, r) {
		return
	}

	sub := strings.TrimPrefix(p, "/admin/api/")

	// Public auth endpoints (do not require existing session)
	switch sub {
	case "auth/login":
		s.handleAdminAuthLogin(w, r)
		return
	case "auth/logout":
		s.handleAdminAuthLogout(w, r)
		return
	}

	// Authenticate request via HttpOnly session cookie (or legacy headless API token if configured)
	ip := clientIP(r)
	now := s.nowFn()
	if s.adminAuthRL != nil && s.adminAuthRL.IsLimited(ip, now.UnixMilli()) {
		s.recordAdminRateLimit(now, ip, "too many failed admin auth attempts")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": "too many failed admin auth attempts",
			"code":  "rate_limited",
		})
		return
	}

	principal, hadInvalidTokenAttempt := s.authenticateAdminRequest(r)
	if principal == nil {
		if hadInvalidTokenAttempt && s.adminAuthRL != nil {
			s.adminAuthRL.Record(ip, now.UnixMilli())
			s.connectErrors.Inc(now)
			s.runtimeEvents.Record("warn", "auth", ip, "admin_auth_failed", "Invalid admin API credentials")
		}
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"error": "unauthorized",
			"code":  "unauthorized",
		})
		return
	}

	// Authenticated self-service auth endpoints (allowed even when mustChangePassword == true)
	switch sub {
	case "auth/me":
		s.handleAdminAuthMe(w, r, principal)
		return
	case "auth/change-password":
		s.handleAdminAuthChangePassword(w, r, principal)
		return
	}

	// Force password change gate before any operational API access
	if principal.MustChangePassword {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "password change required before accessing admin console",
			"code":  "password_change_required",
		})
		return
	}

	switch {
	case sub == "overview":
		s.handleAdminOverview(w, r, principal)
	case sub == "config":
		s.handleAdminConfig(w, r, principal)
	case sub == "invites":
		s.handleAdminInvites(w, r, principal)
	case strings.HasPrefix(sub, "invites/"):
		s.handleAdminInviteItem(w, r, principal, strings.TrimPrefix(sub, "invites/"))
	case sub == "spaces":
		s.handleAdminSpaces(w, r, principal)
	case strings.HasPrefix(sub, "spaces/"):
		s.handleAdminSpaceItem(w, r, principal, strings.TrimPrefix(sub, "spaces/"))
	case sub == "hosts":
		s.handleAdminHosts(w, r, principal)
	case strings.HasPrefix(sub, "hosts/"):
		s.handleAdminHostItem(w, r, principal, strings.TrimPrefix(sub, "hosts/"))
	case sub == "push/status":
		s.handleAdminPushStatus(w, r, principal)
	case sub == "audit":
		s.handleAdminAudit(w, r, principal)
	case sub == "events":
		s.handleAdminEvents(w, r, principal)
	case sub == "users":
		s.handleAdminUsers(w, r, principal)
	case strings.HasPrefix(sub, "users/"):
		s.handleAdminUserItem(w, r, principal, strings.TrimPrefix(sub, "users/"))
	case sub == "roles":
		s.handleAdminRoles(w, r, principal)
	case strings.HasPrefix(sub, "roles/"):
		s.handleAdminRoleItem(w, r, principal, strings.TrimPrefix(sub, "roles/"))
	case sub == "system":
		s.handleAdminSystem(w, r, principal)
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
	}
}

func (s *Server) recordAdminRateLimit(now time.Time, ip, msg string) {
	if s.syncStore != nil {
		s.syncStore.globalRateLimits.Inc(now)
	} else {
		s.connectRateLimits.Inc(now)
	}
	if s.runtimeEvents != nil {
		s.runtimeEvents.Record("warn", "rate_limit", ip, "admin_auth_rate_limited", msg)
	}
}

// authenticateAdminRequest checks HttpOnly session cookie first, then optional legacy headless API token header.
// Returns (principal, hadInvalidHeaderToken).
func (s *Server) authenticateAdminRequest(r *http.Request) (*adminPrincipal, bool) {
	if c, err := r.Cookie(AdminSessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		if p := s.adminAuth.ValidateSession(c.Value); p != nil {
			return p, false
		}
	}
	// Optional programmatic API token header fallback ONLY when AdminToken is configured (for headless CLI/CI automation).
	hasTokenHeader := strings.TrimSpace(r.Header.Get("Authorization")) != "" || strings.TrimSpace(r.Header.Get("X-Admin-Token")) != ""
	if hasTokenHeader {
		if s.verifyAdminToken(r) {
			allPerms := AllAdminPermissions()
			permSet := make(map[string]struct{}, len(allPerms))
			for _, perm := range allPerms {
				permSet[perm] = struct{}{}
			}
			return &adminPrincipal{
				UserID:         "api-token",
				Username:       "api-token",
				DisplayName:    "API Token",
				RoleID:         RoleSuperAdmin,
				RoleName:       "超级管理员 (API)",
				Permissions:    permSet,
				PermissionList: allPerms,
				IsAPIToken:     true,
			}, false
		}
		return nil, true
	}
	return nil, false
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

func (s *Server) requireAdminPerm(w http.ResponseWriter, r *http.Request, p *adminPrincipal, perms ...string) bool {
	if p != nil && p.HasAnyPerm(perms...) {
		return true
	}
	if s.adminAuth != nil && p != nil {
		s.adminAuth.AppendAudit(p.Username, p.RoleID, "rbac.denied", r.Method+" "+r.URL.Path, clientIP(r), "denied", "missing permission: "+strings.Join(perms, " or "))
	}
	writeJSON(w, http.StatusForbidden, map[string]any{
		"error": "insufficient permissions",
		"code":  "forbidden",
	})
	return false
}

func principalProfileJSON(p *adminPrincipal) map[string]any {
	perms := p.PermissionList
	if perms == nil {
		perms = []string{}
	}
	return map[string]any{
		"id":                 p.UserID,
		"username":           p.Username,
		"displayName":        p.DisplayName,
		"roleId":             p.RoleID,
		"roleName":           p.RoleName,
		"permissions":        perms,
		"mustChangePassword": p.MustChangePassword,
		"lastLoginAt":        p.LastLoginAt,
	}
}

func (s *Server) handleAdminAuthLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	ip := clientIP(r)
	now := s.nowFn()
	if s.adminAuthRL != nil && s.adminAuthRL.IsLimited(ip, now.UnixMilli()) {
		s.recordAdminRateLimit(now, ip, "too many failed login attempts")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": "登录失败次数过多，请 1 分钟后再试",
			"code":  "rate_limited",
		})
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decodeAdminJSON(w, r, &req, false) {
		return
	}
	username := strings.TrimSpace(req.Username)
	principal, sessionTok, err := s.adminAuth.AuthenticateLogin(username, req.Password, ip)
	if err != nil {
		if s.adminAuthRL != nil {
			s.adminAuthRL.Record(ip, now.UnixMilli())
		}
		s.connectErrors.Inc(now)
		s.runtimeEvents.Record("warn", "auth", ip, "admin_login_failed", fmt.Sprintf("Failed admin login attempt for username %q", username))
		s.adminAuth.AppendAudit(username, "", "auth.login", username, ip, "denied", "invalid credentials or disabled user")
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"error": "用户名或密码错误，或账号已被禁用",
			"code":  "invalid_credentials",
		})
		return
	}
	setAdminSessionCookie(w, r, sessionTok)
	s.adminAuth.AppendAudit(principal.Username, principal.RoleID, "auth.login", principal.Username, ip, "ok", "")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"user": principalProfileJSON(principal),
	})
}

func (s *Server) handleAdminAuthLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	ip := clientIP(r)
	if c, err := r.Cookie(AdminSessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		if p := s.adminAuth.ValidateSession(c.Value); p != nil {
			s.adminAuth.AppendAudit(p.Username, p.RoleID, "auth.logout", p.Username, ip, "ok", "")
		}
		s.adminAuth.LogoutSession(c.Value)
	}
	clearAdminSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAdminAuthMe(w http.ResponseWriter, r *http.Request, p *adminPrincipal) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, principalProfileJSON(p))
}

func (s *Server) handleAdminAuthChangePassword(w http.ResponseWriter, r *http.Request, p *adminPrincipal) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if p.IsAPIToken {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "API token principal cannot change password",
			"code":  "bad_request",
		})
		return
	}
	var req struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if !decodeAdminJSON(w, r, &req, false) {
		return
	}
	ip := clientIP(r)
	updated, revokedOthers, err := s.adminAuth.ChangePassword(p.UserID, req.CurrentPassword, req.NewPassword, p.SessionToken)
	if err != nil {
		s.adminAuth.AppendAudit(p.Username, p.RoleID, "auth.change_password", p.Username, ip, "error", err.Error())
		status := http.StatusBadRequest
		code := "bad_request"
		if errors.Is(err, errAdminInvalidPassword) {
			status = http.StatusUnauthorized
			code = "invalid_current_password"
		} else if errors.Is(err, errAdminWeakPassword) {
			code = "weak_password"
		}
		writeJSON(w, status, map[string]any{"error": err.Error(), "code": code})
		return
	}
	s.adminAuth.AppendAudit(p.Username, p.RoleID, "auth.change_password", p.Username, ip, "ok", fmt.Sprintf("revoked %d other session(s)", revokedOthers))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"revokedSessions": revokedOthers,
		"user":            principalProfileJSON(updated),
	})
}

func (s *Server) handleAdminOverview(w http.ResponseWriter, r *http.Request, p *adminPrincipal) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !s.requireAdminPerm(w, r, p, PermOverviewRead) {
		return
	}
	now := s.nowFn()
	pushSt := s.push.Status()
	connectReqs := s.connectReqs.Sum(now)
	breakdown := &AdminRequestBreakdown24h{
		ConnectProxy: connectReqs,
	}
	resp := AdminOverviewResponse{
		SyncEnabled:         s.syncStore != nil,
		RegistrationMode:    RegistrationModeInviteOnly,
		ConnectHostsOnline:  s.HostsOnline(),
		Requests24h:         connectReqs,
		RateLimits24h:       s.connectRateLimits.Sum(now),
		Errors24h:           s.connectErrors.Sum(now),
		RequestBreakdown24h: breakdown,
		UptimeSec:           int64(now.Sub(s.startedAt).Seconds()),
		ServerTimeMs:        now.UnixMilli(),
		PushSummary:         &pushSt,
		AuditCount:          s.adminAuth.AuditCount(),
	}
	if p.HasPerm(PermAuditRead) {
		resp.RecentAudit = s.adminAuth.ListAudit("", "", "", 8)
	}
	if s.syncStore != nil {
		summaries, regMode, reqs, rl, errs, syncBreakdown := s.syncStore.AdminOverviewSnapshot()
		resp.RegistrationMode = regMode
		resp.TotalSpaces = len(summaries)
		resp.Requests24h += reqs
		resp.RateLimits24h += rl
		resp.Errors24h += errs
		breakdown.SyncList = syncBreakdown.SyncList
		breakdown.SyncLease = syncBreakdown.SyncLease
		breakdown.SyncObject = syncBreakdown.SyncObject
		for _, sp := range summaries {
			resp.OnlineDesktop += sp.OnlineDesktop
			resp.OnlineMobile += sp.OnlineMobile
			resp.TotalUsedBytes += sp.UsedBytes
			resp.TotalQuotaBytes += sp.QuotaBytes
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAdminConfig(w http.ResponseWriter, r *http.Request, p *adminPrincipal) {
	if s.syncStore == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "sync blind mailbox disabled", "code": "sync_disabled"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		if !s.requireAdminPerm(w, r, p, PermInvitesRead, PermSystemRead) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"registrationMode": s.syncStore.GetRegistrationMode(),
		})
	case http.MethodPut, http.MethodPost, http.MethodPatch:
		if !s.requireAdminPerm(w, r, p, PermInvitesWrite, PermSystemWrite) {
			return
		}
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
		s.adminAuth.AppendAudit(p.Username, p.RoleID, "config.registration_mode", mode, clientIP(r), "ok", "updated registration mode")
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":               true,
			"registrationMode": mode,
		})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAdminInvites(w http.ResponseWriter, r *http.Request, p *adminPrincipal) {
	if s.syncStore == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "sync blind mailbox disabled", "code": "sync_disabled"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		if !s.requireAdminPerm(w, r, p, PermInvitesRead) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"invites": s.syncStore.ListInvites(),
		})
	case http.MethodPost:
		if !s.requireAdminPerm(w, r, p, PermInvitesWrite) {
			return
		}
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
		s.adminAuth.AppendAudit(p.Username, p.RoleID, "invite.create", inv.Token, clientIP(r), "ok", strings.TrimSpace(req.Note))
		writeJSON(w, http.StatusCreated, inv)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAdminInviteItem(w http.ResponseWriter, r *http.Request, p *adminPrincipal, rest string) {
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
		if !s.requireAdminPerm(w, r, p, PermInvitesWrite) {
			return
		}
		inv, err := s.syncStore.RevokeInvite(token)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error(), "code": "not_found"})
			return
		}
		s.adminAuth.AppendAudit(p.Username, p.RoleID, "invite.revoke", token, clientIP(r), "ok", "")
		writeJSON(w, http.StatusOK, inv)
		return
	}
	w.WriteHeader(http.StatusMethodNotAllowed)
}

func (s *Server) handleAdminSpaces(w http.ResponseWriter, r *http.Request, p *adminPrincipal) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !s.requireAdminPerm(w, r, p, PermSpacesRead) {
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

func (s *Server) handleAdminSpaceItem(w http.ResponseWriter, r *http.Request, p *adminPrincipal, rest string) {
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

	if len(parts) == 2 {
		action := parts[1]
		switch {
		case action == "detail" && r.Method == http.MethodGet:
			if !s.requireAdminPerm(w, r, p, PermSpacesRead) {
				return
			}
			detail, err := s.syncStore.SpaceDetailAdmin(spaceID)
			if err != nil {
				s.writeAdminSpaceErr(w, err)
				return
			}
			writeJSON(w, http.StatusOK, detail)
			return
		case action == "freeze" && r.Method == http.MethodPost:
			if !s.requireAdminPerm(w, r, p, PermSpacesWrite) {
				return
			}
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
			act := "space.freeze"
			if !frozen {
				act = "space.unfreeze"
			}
			s.adminAuth.AppendAudit(p.Username, p.RoleID, act, spaceID, clientIP(r), "ok", "")
			writeJSON(w, http.StatusOK, summary)
			return
		case action == "unfreeze" && r.Method == http.MethodPost:
			if !s.requireAdminPerm(w, r, p, PermSpacesWrite) {
				return
			}
			frozen := false
			summary, err := s.syncStore.UpdateSpaceAdmin(spaceID, nil, nil, &frozen)
			if err != nil {
				s.writeAdminSpaceErr(w, err)
				return
			}
			s.adminAuth.AppendAudit(p.Username, p.RoleID, "space.unfreeze", spaceID, clientIP(r), "ok", "")
			writeJSON(w, http.StatusOK, summary)
			return
		case action == "sweep-leases" && r.Method == http.MethodPost:
			if !s.requireAdminPerm(w, r, p, PermSpacesWrite) {
				return
			}
			removed, err := s.syncStore.SweepSpaceExpiredLeases(spaceID)
			if err != nil {
				s.writeAdminSpaceErr(w, err)
				return
			}
			s.adminAuth.AppendAudit(p.Username, p.RoleID, "space.sweep_leases", spaceID, clientIP(r), "ok", fmt.Sprintf("removed=%d", removed))
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":      true,
				"spaceId": spaceID,
				"removed": removed,
			})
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
		if !s.requireAdminPerm(w, r, p, PermSpacesWrite) {
			return
		}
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
		s.adminAuth.AppendAudit(p.Username, p.RoleID, "space.update", spaceID, clientIP(r), "ok", fmt.Sprintf("quota=%d frozen=%v", summary.QuotaBytes, summary.Frozen))
		writeJSON(w, http.StatusOK, summary)
	case http.MethodDelete:
		if !s.requireAdminPerm(w, r, p, PermSpacesDelete) {
			return
		}
		if err := s.syncStore.DeleteSpaceAdmin(spaceID); err != nil {
			s.writeAdminSpaceErr(w, err)
			return
		}
		s.adminAuth.AppendAudit(p.Username, p.RoleID, "space.delete", spaceID, clientIP(r), "ok", "permanently deleted")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "spaceId": spaceID})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAdminHosts(w http.ResponseWriter, r *http.Request, p *adminPrincipal) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !s.requireAdminPerm(w, r, p, PermHostsRead) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"hosts": s.ListOnlineHosts(),
	})
}

func (s *Server) handleAdminHostItem(w http.ResponseWriter, r *http.Request, p *adminPrincipal, rest string) {
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 2 && parts[1] == "disconnect" && r.Method == http.MethodPost {
		if !s.requireAdminPerm(w, r, p, PermHostsDisconnect) {
			return
		}
		hostID := strings.ToLower(strings.TrimSpace(parts[0]))
		summary, ok := s.DisconnectHost(hostID)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "host not online", "code": "host_not_found"})
			return
		}
		s.adminAuth.AppendAudit(p.Username, p.RoleID, "host.disconnect", hostID, clientIP(r), "ok", summary.HostName)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"hostId": hostID,
			"host":   summary,
		})
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
}

func (s *Server) handleAdminPushStatus(w http.ResponseWriter, r *http.Request, p *adminPrincipal) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !s.requireAdminPerm(w, r, p, PermPushRead) {
		return
	}
	writeJSON(w, http.StatusOK, s.push.Status())
}

func (s *Server) handleAdminAudit(w http.ResponseWriter, r *http.Request, p *adminPrincipal) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !s.requireAdminPerm(w, r, p, PermAuditRead) {
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	entries := s.adminAuth.ListAudit(q.Get("action"), q.Get("result"), q.Get("q"), limit)
	writeJSON(w, http.StatusOK, map[string]any{
		"entries": entries,
		"total":   s.adminAuth.AuditCount(),
	})
}

func (s *Server) handleAdminEvents(w http.ResponseWriter, r *http.Request, p *adminPrincipal) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !s.requireAdminPerm(w, r, p, PermAuditRead) {
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	entries := s.runtimeEvents.List(q.Get("severity"), q.Get("category"), q.Get("q"), limit)
	writeJSON(w, http.StatusOK, map[string]any{
		"events": entries,
	})
}

func (s *Server) handleAdminUsers(w http.ResponseWriter, r *http.Request, p *adminPrincipal) {
	switch r.Method {
	case http.MethodGet:
		if !s.requireAdminPerm(w, r, p, PermUsersRead) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"users": s.adminAuth.ListUsers(),
		})
	case http.MethodPost:
		if !s.requireAdminPerm(w, r, p, PermUsersWrite) {
			return
		}
		var req struct {
			Username           string `json:"username"`
			DisplayName        string `json:"displayName"`
			Password           string `json:"password"`
			RoleID             string `json:"roleId"`
			MustChangePassword bool   `json:"mustChangePassword"`
		}
		if !decodeAdminJSON(w, r, &req, false) {
			return
		}
		user, err := s.adminAuth.CreateUser(req.Username, req.DisplayName, req.Password, req.RoleID, req.MustChangePassword)
		if err != nil {
			s.writeAdminAuthErr(w, err)
			return
		}
		s.adminAuth.AppendAudit(p.Username, p.RoleID, "user.create", user.Username, clientIP(r), "ok", "role="+user.RoleID)
		writeJSON(w, http.StatusCreated, user)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAdminUserItem(w http.ResponseWriter, r *http.Request, p *adminPrincipal, rest string) {
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
		return
	}
	userID := parts[0]

	if len(parts) == 2 && parts[1] == "reset-password" && r.Method == http.MethodPost {
		if !s.requireAdminPerm(w, r, p, PermUsersWrite) {
			return
		}
		var req struct {
			Password string `json:"password"`
		}
		if !decodeAdminJSON(w, r, &req, true) {
			return
		}
		user, tempPw, err := s.adminAuth.ResetUserPassword(userID, req.Password)
		if err != nil {
			s.writeAdminAuthErr(w, err)
			return
		}
		s.adminAuth.AppendAudit(p.Username, p.RoleID, "user.reset_password", user.Username, clientIP(r), "ok", "sessions revoked, mustChangePassword=true")
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":                true,
			"user":              user,
			"temporaryPassword": tempPw,
		})
		return
	}

	if len(parts) != 1 {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
		return
	}

	switch r.Method {
	case http.MethodPatch, http.MethodPut:
		if !s.requireAdminPerm(w, r, p, PermUsersWrite) {
			return
		}
		var req struct {
			DisplayName *string `json:"displayName"`
			RoleID      *string `json:"roleId"`
			Enabled     *bool   `json:"enabled"`
		}
		if !decodeAdminJSON(w, r, &req, false) {
			return
		}
		user, err := s.adminAuth.UpdateUser(userID, req.DisplayName, req.RoleID, req.Enabled)
		if err != nil {
			s.writeAdminAuthErr(w, err)
			return
		}
		s.adminAuth.AppendAudit(p.Username, p.RoleID, "user.update", user.Username, clientIP(r), "ok", fmt.Sprintf("role=%s enabled=%v", user.RoleID, user.Enabled))
		writeJSON(w, http.StatusOK, user)
	case http.MethodDelete:
		if !s.requireAdminPerm(w, r, p, PermUsersWrite) {
			return
		}
		username, err := s.adminAuth.DeleteUser(userID)
		if err != nil {
			s.writeAdminAuthErr(w, err)
			return
		}
		s.adminAuth.AppendAudit(p.Username, p.RoleID, "user.delete", username, clientIP(r), "ok", "userId="+userID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": userID, "username": username})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAdminRoles(w http.ResponseWriter, r *http.Request, p *adminPrincipal) {
	switch r.Method {
	case http.MethodGet:
		if !s.requireAdminPerm(w, r, p, PermRolesRead, PermUsersRead) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"roles":       s.adminAuth.ListRoles(),
			"permissions": allAdminPermissionDefs,
		})
	case http.MethodPost:
		if !s.requireAdminPerm(w, r, p, PermRolesWrite) {
			return
		}
		var req struct {
			ID          string   `json:"id"`
			Name        string   `json:"name"`
			Description string   `json:"description"`
			Permissions []string `json:"permissions"`
		}
		if !decodeAdminJSON(w, r, &req, false) {
			return
		}
		role, err := s.adminAuth.CreateRole(req.ID, req.Name, req.Description, req.Permissions)
		if err != nil {
			s.writeAdminAuthErr(w, err)
			return
		}
		s.adminAuth.AppendAudit(p.Username, p.RoleID, "role.create", role.ID, clientIP(r), "ok", fmt.Sprintf("perms=%d", len(role.Permissions)))
		writeJSON(w, http.StatusCreated, role)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAdminRoleItem(w http.ResponseWriter, r *http.Request, p *adminPrincipal, rest string) {
	roleID := strings.Trim(rest, "/")
	if roleID == "" || strings.Contains(roleID, "/") {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found", "code": "not_found"})
		return
	}
	switch r.Method {
	case http.MethodPatch, http.MethodPut:
		if !s.requireAdminPerm(w, r, p, PermRolesWrite) {
			return
		}
		var req struct {
			Name        *string   `json:"name"`
			Description *string   `json:"description"`
			Permissions *[]string `json:"permissions"`
		}
		if !decodeAdminJSON(w, r, &req, false) {
			return
		}
		role, err := s.adminAuth.UpdateRole(roleID, req.Name, req.Description, req.Permissions)
		if err != nil {
			s.writeAdminAuthErr(w, err)
			return
		}
		s.adminAuth.AppendAudit(p.Username, p.RoleID, "role.update", role.ID, clientIP(r), "ok", fmt.Sprintf("perms=%d", len(role.Permissions)))
		writeJSON(w, http.StatusOK, role)
	case http.MethodDelete:
		if !s.requireAdminPerm(w, r, p, PermRolesWrite) {
			return
		}
		if err := s.adminAuth.DeleteRole(roleID); err != nil {
			s.writeAdminAuthErr(w, err)
			return
		}
		s.adminAuth.AppendAudit(p.Username, p.RoleID, "role.delete", roleID, clientIP(r), "ok", "")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": roleID})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleAdminSystem(w http.ResponseWriter, r *http.Request, p *adminPrincipal) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !s.requireAdminPerm(w, r, p, PermSystemRead) {
		return
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	now := s.nowFn()
	var diskScans int64
	if s.syncStore != nil {
		diskScans = s.syncStore.diskScanCount.Load()
	}
	listenerMode := "mounted_on_main"
	if s.cfg.AdminAddr != "" {
		listenerMode = "dedicated_listener"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"goVersion":         runtime.Version(),
		"goos":              runtime.GOOS,
		"goarch":            runtime.GOARCH,
		"numCPU":            runtime.NumCPU(),
		"goroutines":        runtime.NumGoroutine(),
		"heapAllocMB":       float64(mem.HeapAlloc) / (1024 * 1024),
		"heapSysMB":         float64(mem.HeapSys) / (1024 * 1024),
		"sysMemMB":          float64(mem.Sys) / (1024 * 1024),
		"gcCycles":          mem.NumGC,
		"uptimeSec":         int64(now.Sub(s.startedAt).Seconds()),
		"startedAt":         s.startedAt.UTC(),
		"serverTimeMs":      now.UnixMilli(),
		"syncEnabled":       s.syncStore != nil,
		"persistenceMode":   map[bool]string{true: "persistent_disk", false: "stateless_memory"}[s.syncStore != nil],
		"adminListenerMode": listenerMode,
		"publicBaseURL":     s.cfg.PublicBaseURL,
		"diskScanCount":     diskScans,
		"limits": map[string]any{
			"maxConcurrentStreamsPerHost": MaxConcurrentStreamsPerHost,
			"pairRateLimitPerMin":         PairRateLimitPerMin,
			"routesRateLimitPerMin":       RoutesRateLimitPerMin,
			"syncInitRateLimitPerMin":     SyncInitRateLimitPerMin,
			"adminAuthFailLimitPerMin":    AdminAuthFailLimitPerMin,
			"maxHTTPBodyBytes":            connectproto.MaxHTTPBodyBytes,
			"maxAdminJSONBodyBytes":       maxAdminJSONBodyBytes,
			"maxSyncObjectBytes":          MaxSyncObjectBytes,
			"defaultSyncQuotaBytes":       domain.DefaultSyncQuotaBytes,
			"maxLeaseObjectBytes":         MaxLeaseObjectBytes,
			"maxLeaseTTLSec":              MaxLeaseTTLSec,
			"maxActiveLeasesPerSpace":     MaxActiveLeasesPerSpace,
			"maxExemptLeaseTotalBytes":    MaxExemptLeaseTotalBytes,
			"maxClockSkewMs":              connectproto.MaxClockSkewMs,
		},
	})
}

func (s *Server) writeAdminAuthErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errAdminUserNotFound), errors.Is(err, errAdminRoleNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error(), "code": "not_found"})
	case errors.Is(err, errAdminUserExists), errors.Is(err, errAdminRoleExists):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "conflict"})
	case errors.Is(err, errAdminRoleInUse):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "role_in_use"})
	case errors.Is(err, errAdminLastSuperAdmin):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "code": "last_super_admin"})
	case errors.Is(err, errAdminBuiltinRoleLocked):
		writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error(), "code": "builtin_role_locked"})
	case errors.Is(err, errAdminInvalidUsername), errors.Is(err, errAdminWeakPassword),
		errors.Is(err, errAdminInvalidRoleID), errors.Is(err, errAdminInvalidPermission):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "validation_error"})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "internal_error"})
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
		if e.deleting.Load() {
			continue
		}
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

// SpaceDetailAdmin returns deep zero-knowledge metadata for one sync space (never reads ciphertext).
func (st *syncStore) SpaceDetailAdmin(spaceID string) (SyncSpaceAdminDetail, error) {
	e := st.getSpace(spaceID)
	if e == nil {
		return SyncSpaceAdminDetail{}, errSyncSpaceNotFound
	}
	now := st.nowFn().UTC()
	nowMs := now.UnixMilli()

	if err := st.acquireSpaceRLockReady(e, nowMs); err != nil {
		return SyncSpaceAdminDetail{}, err
	}
	grp := e.group
	meta := e.meta
	usedBytes := e.usedBytes
	breakdown := e.breakdown
	lastActive := e.effectiveLastActive()

	allObjs := make([]SyncObjectInfo, 0, len(e.objects))
	leaseSizes := make(map[string]int64)
	for _, obj := range e.objects {
		allObjs = append(allObjs, SyncObjectInfo{
			Key:     obj.Key,
			Size:    obj.Size,
			ETag:    obj.ETag,
			ModTime: obj.ModTime,
		})
		if strings.HasPrefix(obj.Key, "leases/") {
			leaseSizes[obj.Key] = obj.Size
		}
	}
	leasesCopy := make(map[string]int64, len(meta.LeaseExpiries))
	for k, v := range meta.LeaseExpiries {
		leasesCopy[k] = v
	}
	e.mu.RUnlock()

	onlineSet := e.onlineHostSet()
	members := make([]SyncSpaceMemberDetail, 0, len(grp.Members))
	deskMembers := 0
	mobMembers := 0
	for _, m := range grp.Members {
		switch m.Role {
		case domain.SyncRoleDesktopAdmin:
			deskMembers++
		case domain.SyncRoleMobileClient:
			mobMembers++
		}
		_, onlineByHost := onlineSet[m.HostID]
		_, onlineByPub := onlineSet[m.PubKey]
		members = append(members, SyncSpaceMemberDetail{
			HostID:  m.HostID,
			Role:    m.Role,
			PubKey:  m.PubKey,
			AddedAt: m.AddedAt,
			Online:  onlineByHost || onlineByPub,
		})
	}
	onlineDesk, onlineMob := e.onlineCounts()
	quota := meta.QuotaBytes
	if quota <= 0 {
		quota = domain.DefaultSyncQuotaBytes
	}

	activeLeases := make([]SyncLeaseDetail, 0, len(leasesCopy))
	for key, expMs := range leasesCopy {
		rem := (expMs - nowMs) / 1000
		if rem < 0 {
			rem = 0
		}
		activeLeases = append(activeLeases, SyncLeaseDetail{
			Key:          key,
			ExpiresAtMs:  expMs,
			RemainingSec: rem,
			SizeBytes:    leaseSizes[key],
		})
	}
	sort.Slice(activeLeases, func(i, j int) bool {
		return activeLeases[i].ExpiresAtMs < activeLeases[j].ExpiresAtMs
	})

	sort.Slice(allObjs, func(i, j int) bool {
		if allObjs[i].Size != allObjs[j].Size {
			return allObjs[i].Size > allObjs[j].Size
		}
		return allObjs[i].ModTime.After(allObjs[j].ModTime)
	})
	if len(allObjs) > 50 {
		allObjs = allObjs[:50]
	}

	summary := SyncSpaceAdminSummary{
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

	return SyncSpaceAdminDetail{
		SyncSpaceAdminSummary: summary,
		ProtocolMajor:         grp.ProtocolMajor,
		ProtocolMinor:         grp.ProtocolMinor,
		ProtocolVersion:       fmt.Sprintf("%d.%d", grp.ProtocolMajor, grp.ProtocolMinor),
		AccountID:             grp.AccountID,
		InviteToken:           meta.InviteToken,
		Members:               members,
		ActiveLeases:          activeLeases,
		ObjectBreakdown:       breakdown,
		ObjectsSample:         allObjs,
	}, nil
}

// SweepSpaceExpiredLeases sweeps expired leases for a single space on demand.
func (st *syncStore) SweepSpaceExpiredLeases(spaceID string) (int, error) {
	e := st.getSpace(spaceID)
	if e == nil {
		return 0, errSyncSpaceNotFound
	}
	nowMs := st.nowFn().UnixMilli()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.deleted {
		return 0, errSyncSpaceNotFound
	}
	if err := st.ensureObjectsLoadedLocked(e, nowMs); err != nil {
		return 0, err
	}
	return st.sweepSpaceLeasesLocked(e, nowMs), nil
}

func (st *syncStore) AdminOverviewSnapshot() (spaces []SyncSpaceAdminSummary, regMode string, reqs24h, rateLimits24h, errors24h int64, breakdown AdminRequestBreakdown24h) {
	now := st.nowFn().UTC()
	st.mu.RLock()
	regMode = st.registrationMode
	entries := make([]*syncSpaceEntry, 0, len(st.spaces))
	for _, e := range st.spaces {
		if e.deleting.Load() {
			continue
		}
		entries = append(entries, e)
	}
	st.mu.RUnlock()

	spaces = make([]SyncSpaceAdminSummary, 0, len(entries))
	for _, e := range entries {
		spaces = append(spaces, st.summarizeSpace(e, now))
	}
	breakdown = AdminRequestBreakdown24h{
		SyncList:   st.globalListReqs.Sum(now),
		SyncLease:  st.globalLeaseReqs.Sum(now),
		SyncObject: st.globalObjectReqs.Sum(now),
	}
	return spaces, regMode, st.globalReqs.Sum(now), st.globalRateLimits.Sum(now), st.globalErrors.Sum(now), breakdown
}

func (st *syncStore) UpdateSpaceAdmin(spaceID string, remark *string, quotaBytes *int64, frozen *bool) (SyncSpaceAdminSummary, error) {
	e := st.getSpace(spaceID)
	if e == nil {
		return SyncSpaceAdminSummary{}, errSyncSpaceNotFound
	}
	e.mu.Lock()
	if e.deleted {
		e.mu.Unlock()
		return SyncSpaceAdminSummary{}, errSyncSpaceNotFound
	}
	prevMeta := e.meta
	wasFrozen := e.meta.Frozen
	quotaChanged := false
	if remark != nil {
		e.meta.Remark = strings.TrimSpace(*remark)
	}
	if quotaBytes != nil && *quotaBytes > 0 {
		if e.meta.QuotaBytes != *quotaBytes {
			quotaChanged = true
		}
		e.meta.QuotaBytes = *quotaBytes
	}
	if frozen != nil {
		e.meta.Frozen = *frozen
	}
	becameFrozen := !wasFrozen && e.meta.Frozen
	e.syncLastActiveFromAtomicLocked()
	now := st.nowFn().UTC()
	err := st.saveSpaceMetaLocked(e.meta)
	if err == nil {
		e.lastMetaFlushNs.Store(now.UnixNano())
		if quotaChanged {
			if e.listVersion < e.baseVersion {
				e.listVersion = e.baseVersion
			}
			if e.listVersion == 0 {
				e.listVersion = 1
			}
			e.listVersion++
			e.baseVersion = e.listVersion
			e.resetPrefixVersionsLocked()
			e.clearListCacheLocked()
		}
	} else {
		e.meta = prevMeta
	}
	e.mu.Unlock()
	if err != nil {
		return SyncSpaceAdminSummary{}, err
	}
	if becameFrozen {
		e.closeAllSubscribers()
	}
	return st.summarizeSpace(e, now), nil
}

var removeSpaceDirFn = os.RemoveAll

func (st *syncStore) DeleteSpaceAdmin(spaceID string) error {
	st.mu.RLock()
	e, ok := st.spaces[spaceID]
	st.mu.RUnlock()
	if !ok {
		return errSyncSpaceNotFound
	}

	e.mu.Lock()
	st.mu.RLock()
	stillCurrent := st.spaces[spaceID] == e
	st.mu.RUnlock()
	if !stillCurrent {
		e.mu.Unlock()
		return errSyncSpaceNotFound
	}

	wasDeleted := e.deleted
	if e.deleted {
		if _, statErr := os.Stat(st.spaceDir(spaceID)); errors.Is(statErr, os.ErrNotExist) {
			_ = os.Remove(st.spaceAdminMetaPath(spaceID))
			e.deleting.Store(true)
			e.mu.Unlock()
			e.closeAllSubscribers()
			st.mu.Lock()
			if st.spaces[spaceID] == e {
				delete(st.spaces, spaceID)
			}
			st.mu.Unlock()
			return errSyncSpaceNotFound
		}
		// Partial removal still has remnants on disk; allow retry to finish removing the directory.
	}
	e.deleted = true
	e.deleting.Store(true)
	e.closeWALFileLocked()
	e.clearListCacheLocked()
	e.knownDirs = nil
	var rmErr error
	for attempt := 0; attempt < 6; attempt++ {
		rmErr = removeSpaceDirFn(st.spaceDir(spaceID))
		if rmErr == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	var metaErr error
	rolledBack := false
	if rmErr == nil {
		if err := os.Remove(st.spaceAdminMetaPath(spaceID)); err != nil && !errors.Is(err, os.ErrNotExist) {
			metaErr = err
		}
	} else if !wasDeleted {
		if info, gErr := os.Stat(filepath.Join(st.spaceDir(spaceID), "group.json")); gErr == nil && !info.IsDir() {
			e.deleted = false
			e.deleting.Store(false)
			rolledBack = true
		}
	}
	e.mu.Unlock()

	if rolledBack {
		return rmErr
	}

	e.closeAllSubscribers()

	if rmErr != nil {
		return rmErr
	}

	st.mu.Lock()
	if st.spaces[spaceID] == e {
		delete(st.spaces, spaceID)
	}
	st.mu.Unlock()

	if metaErr != nil {
		return metaErr
	}
	return nil
}
