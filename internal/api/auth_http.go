package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"dev.openportfolio/app/internal/auth"
)

const (
	sessionCookieBaseName     = "openportfolio_session"
	sessionCookieSecurePrefix = "__Host-"
	maxLoginBodyBytes         = 8 << 10
)

type authPrincipalKey struct{}

type authPrincipal struct {
	Session   *auth.Session
	Technical bool
}

func principalFromRequest(r *http.Request) *authPrincipal {
	p, _ := r.Context().Value(authPrincipalKey{}).(*authPrincipal)
	return p
}

func parseTrustedProxyList(entries []string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, raw := range entries {
		item := strings.TrimSpace(raw)
		if item == "" {
			continue
		}
		if strings.Contains(item, "/") {
			_, network, err := net.ParseCIDR(item)
			if err != nil {
				return nil, err
			}
			out = append(out, network)
			continue
		}
		ip := net.ParseIP(item)
		if ip == nil {
			return nil, errors.New("invalid IP address")
		}
		if v4 := ip.To4(); v4 != nil {
			out = append(out, &net.IPNet{IP: v4, Mask: net.CIDRMask(32, 32)})
		} else {
			out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(128, 128)})
		}
	}
	return out, nil
}

func remoteIPFromAddr(addr string) net.IP {
	host := strings.TrimSpace(addr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	return net.ParseIP(host)
}

func (s *Server) isTrustedRemote(remoteAddr string) bool {
	ip := remoteIPFromAddr(remoteAddr)
	if ip == nil {
		return false
	}
	for _, network := range s.trustedProxies {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

// requestHTTPS trusts X-Forwarded-Proto only when the direct peer is a configured trusted proxy.
// The rightmost comma-separated value is the one added by the nearest proxy hop.
func (s *Server) requestHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if !s.isTrustedRemote(r.RemoteAddr) {
		return false
	}
	raw := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if raw == "" {
		return false
	}
	parts := strings.Split(raw, ",")
	proto := strings.ToLower(strings.TrimSpace(parts[len(parts)-1]))
	return proto == "https"
}

// clientIP determines the rate-limit key. Forwarded headers are ignored unless the direct peer is a
// configured trusted proxy; the rightmost untrusted address wins to resist client-side spoofing.
func (s *Server) clientIP(r *http.Request) string {
	remote := remoteIPFromAddr(r.RemoteAddr)
	remoteStr := strings.TrimSpace(r.RemoteAddr)
	if remote != nil {
		remoteStr = remote.String()
	}
	if remote == nil || !s.isTrustedProxy(remote) {
		return remoteStr
	}
	raw := strings.TrimSpace(r.Header.Get("X-Forwarded-For"))
	if raw == "" {
		return remoteStr
	}
	parts := strings.Split(raw, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		ip := net.ParseIP(strings.TrimSpace(parts[i]))
		if ip == nil || s.isTrustedProxy(ip) {
			continue
		}
		return ip.String()
	}
	return remoteStr
}

func (s *Server) isTrustedProxy(ip net.IP) bool {
	if ip == nil {
		return false
	}
	for _, network := range s.trustedProxies {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

func isSafeAuthMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	default:
		return false
	}
}

func isBackupAdminPath(path string) bool {
	return path == "/api/v1/admin/backups" || path == "/api/v1/admin/backups/verify"
}

// authorizeAPIRequest enforces browser-session, CSRF and narrowly scoped technical bearer auth.
func (s *Server) authorizeAPIRequest(w http.ResponseWriter, r *http.Request, reqID string) (*http.Request, bool) {
	// Development convenience mode: no owner hash and no legacy token configured.
	if s.authSvc == nil && s.cfg.AuthToken == "" {
		return r, true
	}
	if rawAuth := strings.TrimSpace(r.Header.Get("Authorization")); rawAuth != "" {
		if s.cfg.AuthToken != "" {
			expected := "Bearer " + s.cfg.AuthToken
			if subtle.ConstantTimeCompare([]byte(rawAuth), []byte(expected)) == 1 {
				if s.cfg.Environment == "development" || isBackupAdminPath(r.URL.Path) {
					ctx := context.WithValue(r.Context(), authPrincipalKey{}, &authPrincipal{Technical: true})
					return r.WithContext(ctx), true
				}
				writeProblem(w, reqID, http.StatusForbidden, "TECHNICAL_TOKEN_SCOPE_FORBIDDEN",
					"technical bearer token is only accepted for backup administration endpoints")
				return r, false
			}
		}
		writeProblem(w, reqID, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
		return r, false
	}
	if s.authSvc == nil {
		writeProblem(w, reqID, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
		return r, false
	}
	cookie, err := r.Cookie(s.sessionCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		writeProblem(w, reqID, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
		return r, false
	}
	sess, err := s.authSvc.LookupSession(r.Context(), cookie.Value)
	if err != nil {
		s.clearSessionCookie(w)
		writeProblem(w, reqID, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
		return r, false
	}
	if !isSafeAuthMethod(r.Method) {
		csrf := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
		if csrf == "" || subtle.ConstantTimeCompare([]byte(csrf), []byte(sess.CSRF)) != 1 {
			writeProblem(w, reqID, http.StatusForbidden, "CSRF_INVALID", "missing or invalid CSRF token")
			return r, false
		}
	}
	ctx := context.WithValue(r.Context(), authPrincipalKey{}, &authPrincipal{Session: sess})
	return r.WithContext(ctx), true
}

type authSessionResponse struct {
	Authenticated bool   `json:"authenticated"`
	Username      string `json:"username,omitempty"`
	CSRF          string `json:"csrfToken,omitempty"`
	ExpiresAt     string `json:"expiresAt,omitempty"`
	Expired       bool   `json:"expired,omitempty"`
}

func (s *Server) handleAuthSession(w http.ResponseWriter, r *http.Request) {
	if s.authSvc == nil {
		// Development convenience mode without configured credentials.
		writeJSON(w, http.StatusOK, authSessionResponse{Authenticated: true, Username: auth.OwnerUsername})
		return
	}
	cookie, err := r.Cookie(s.sessionCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		writeJSON(w, http.StatusOK, authSessionResponse{Authenticated: false})
		return
	}
	sess, err := s.authSvc.LookupSession(r.Context(), cookie.Value)
	if err != nil {
		s.clearSessionCookie(w)
		writeJSON(w, http.StatusOK, authSessionResponse{Authenticated: false, Expired: true})
		return
	}
	writeJSON(w, http.StatusOK, authSessionResponse{
		Authenticated: true,
		Username:      auth.OwnerUsername,
		CSRF:          sess.CSRF,
		ExpiresAt:     sess.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	reqID := w.Header().Get("X-Request-Id")
	if s.authSvc == nil {
		writeProblem(w, reqID, http.StatusForbidden, "AUTH_NOT_CONFIGURED", "owner authentication is not configured")
		return
	}
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSONLimit(r, &in, maxLoginBodyBytes); err != nil {
		writeDomainError(w, r, err)
		return
	}
	clientKey := s.clientIP(r)
	if allowed, retryAfter := s.authSvc.CheckLoginAllowed(clientKey); !allowed {
		secs := int(math.Ceil(retryAfter.Seconds()))
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeProblem(w, reqID, http.StatusTooManyRequests, "LOGIN_RATE_LIMITED",
			"too many failed login attempts; try again later")
		return
	}
	username := strings.TrimSpace(in.Username)
	// Always run the Argon2id verification (even for a wrong username) to keep the failure timing uniform.
	passwordOK := s.authSvc.VerifyPassword(in.Password)
	if username != auth.OwnerUsername || !passwordOK {
		s.authSvc.RecordLoginFailure(clientKey)
		slog.Info("login rejected", "requestId", reqID)
		writeProblem(w, reqID, http.StatusUnauthorized, "INVALID_CREDENTIALS", "invalid username or password")
		return
	}
	// Session rotation: revoke a previously presented session before issuing the new one.
	if oldCookie, err := r.Cookie(s.sessionCookieName); err == nil && strings.TrimSpace(oldCookie.Value) != "" {
		_ = s.authSvc.RevokeSession(r.Context(), oldCookie.Value)
	}
	rawToken, sess, err := s.authSvc.CreateSession(r.Context(), r.UserAgent())
	if err != nil {
		slog.Error("create session failed", "requestId", reqID, "errorType", "session_persist")
		writeProblem(w, reqID, http.StatusInternalServerError, "INTERNAL_ERROR", "an unexpected server error occurred")
		return
	}
	s.authSvc.RecordLoginSuccess(clientKey)
	s.setSessionCookie(w, rawToken, sess.ExpiresAt)
	writeJSON(w, http.StatusOK, authSessionResponse{
		Authenticated: true,
		Username:      auth.OwnerUsername,
		CSRF:          sess.CSRF,
		ExpiresAt:     sess.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	reqID := w.Header().Get("X-Request-Id")
	if s.authSvc == nil {
		s.clearSessionCookie(w)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	cookie, err := r.Cookie(s.sessionCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		s.clearSessionCookie(w)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	sess, err := s.authSvc.LookupSession(r.Context(), cookie.Value)
	if err != nil {
		s.clearSessionCookie(w)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	csrf := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
	if csrf == "" || subtle.ConstantTimeCompare([]byte(csrf), []byte(sess.CSRF)) != 1 {
		writeProblem(w, reqID, http.StatusForbidden, "CSRF_INVALID", "missing or invalid CSRF token")
		return
	}
	if err := s.authSvc.RevokeSession(r.Context(), cookie.Value); err != nil {
		slog.Error("revoke session failed", "requestId", reqID, "errorType", "session_revoke")
		writeProblem(w, reqID, http.StatusInternalServerError, "INTERNAL_ERROR", "an unexpected server error occurred")
		return
	}
	s.clearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) sessionCookieMaxAge() int {
	if s.authSvc != nil && s.authSvc.SessionTTL() > 0 {
		return int(s.authSvc.SessionTTL().Seconds())
	}
	return int((12 * time.Hour).Seconds())
}

func (s *Server) setSessionCookie(w http.ResponseWriter, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.sessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  expires.UTC(),
		MaxAge:   s.sessionCookieMaxAge(),
		HttpOnly: true,
		Secure:   s.secureCookies,
		SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.sessionCookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(1, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.secureCookies,
		SameSite: http.SameSiteStrictMode,
	})
}
