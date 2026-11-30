package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const sessionCookie = "games_session"
const sessionHeader = "X-Games-Session"
const authBodyLimit = 4096
const sessionTokenBytes = 32

type currentSessionKey struct{}

type sessionView struct {
	account
	SessionID string    `json:"sessionId"`
	ExpiresAt time.Time `json:"expiresAt"`
}

func readAuthJSON(w http.ResponseWriter, r *http.Request, value any) bool {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, authBodyLimit))
	return err == nil && strictAccountJSON(data, value)
}

func secureSession(r *http.Request, configuredHost string) bool {
	// Configuring a private host declares an HTTPS deployment. This also covers
	// trusted proxies rewriting Host to loopback, including native requests without Origin.
	return r.TLS != nil || configuredHost != ""
}

func writeSessionCookie(w http.ResponseWriter, r *http.Request, configuredHost, value string, expires time.Time) {
	cookie := http.Cookie{Name: sessionCookie, Value: value, Path: "/api/v1", HttpOnly: true, Secure: secureSession(r, configuredHost), SameSite: http.SameSiteStrictMode, Expires: expires}
	if value == "" {
		cookie.MaxAge = -1
		cookie.Expires = time.Unix(1, 0).UTC()
	}
	http.SetCookie(w, &cookie)
}

func sessionDigest(r *http.Request) ([sha256.Size]byte, bool) {
	cookies := r.CookiesNamed(sessionCookie)
	if len(cookies) != 1 || len(cookies[0].Value) != base64.RawURLEncoding.EncodedLen(sessionTokenBytes) {
		return [sha256.Size]byte{}, false
	}
	return sha256.Sum256([]byte(cookies[0].Value)), true
}

func (s *accountStore) resolve(r *http.Request) (sessionView, bool) {
	digest, ok := sessionDigest(r)
	if s == nil || !ok {
		return sessionView{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resolveLocked(digest)
}

func (s *accountStore) resolveLocked(digest [sha256.Size]byte) (sessionView, bool) {
	session, ok := s.sessions[digest]
	if !ok {
		return sessionView{}, false
	}
	if !time.Now().Before(session.expires) {
		delete(s.sessions, digest)
		return sessionView{}, false
	}
	c, ok := s.accounts[session.username]
	return sessionView{c.account, session.id, session.expires.UTC()}, ok
}

// The publication boundary is serialized with grant changes and session revocation.
// Upload streaming and directory sync stay outside the account lock.
func (s *accountStore) publishImport(w http.ResponseWriter, r *http.Request, publish func() error) (bool, error) {
	digest, _ := sessionDigest(r)
	s.mu.Lock()
	a, ok := s.resolveLocked(digest)
	var err error
	if ok && a.CanUpload && publish != nil {
		err = publish()
	}
	s.mu.Unlock()
	if !ok {
		apiFailure(w, http.StatusUnauthorized, "authentication_required")
		return false, nil
	}
	if !a.CanUpload {
		apiFailure(w, http.StatusForbidden, "upload_forbidden")
		return false, nil
	}
	return true, err
}

func requestPeer(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return "unknown"
	}
	address, err := netip.ParseAddr(host)
	if err != nil {
		return "unknown"
	}
	return address.WithZone("").Unmap().String()
}

func (s *accountStore) login(w http.ResponseWriter, r *http.Request, configuredHost string) {
	if s == nil {
		apiFailure(w, 503, "auth_unavailable")
		return
	}
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !readAuthJSON(w, r, &input) {
		apiFailure(w, 400, "invalid_request")
		return
	}
	username := normalizeUsername(input.Username)
	if username == "" || !validPassword(input.Password) {
		apiFailure(w, 401, "invalid_credentials")
		return
	}
	// With a configured HTTPS proxy, RemoteAddr may identify the proxy for
	// every user. Keep the username and global budgets, not a shared peer ban.
	var peer string
	if configuredHost == "" {
		peer = requestPeer(r)
	}
	s.mu.Lock()
	now := time.Now()
	if !now.Before(s.attemptWindow.Add(time.Minute)) {
		s.attemptWindow = now
		s.attempts = 0
		s.failedNames = make(map[string]int)
		s.failedPeers = make(map[string]int)
	}
	if s.activeHashes >= 2 || s.attempts >= 60 || s.failedNames[username] >= 8 || (peer != "" && s.failedPeers[peer] >= 8) {
		s.mu.Unlock()
		w.Header().Set("Retry-After", "60")
		apiFailure(w, 429, "login_throttled")
		return
	}
	s.activeHashes++
	s.attempts++
	attemptedWindow := s.attemptWindow
	c, exists := s.accounts[username]
	s.mu.Unlock()
	// Unknown names still have the same bounded KDF cost.
	if !exists {
		c.Salt = make([]byte, 16)
		c.Key = make([]byte, sha256.Size)
	}
	supplied, err := passwordKey(input.Password, c.Salt)
	s.mu.Lock()
	s.activeHashes--
	// A password reset while PBKDF2 was running invalidates the captured credential.
	current := s.accounts[username]
	if err != nil || subtle.ConstantTimeCompare(supplied, c.Key) != 1 || !exists || subtle.ConstantTimeCompare(c.Key, current.Key) != 1 {
		if attemptedWindow == s.attemptWindow {
			s.failedNames[username]++
			if peer != "" {
				s.failedPeers[peer]++
			}
		}
		s.mu.Unlock()
		apiFailure(w, 401, "invalid_credentials")
		return
	}
	if _, bound := r.Context().Value(currentSessionKey{}).(sessionView); bound {
		prior, _ := sessionDigest(r)
		if _, ok := s.resolveLocked(prior); !ok {
			s.mu.Unlock()
			apiFailure(w, 401, "authentication_required")
			return
		}
		delete(s.sessions, prior)
	}
	delete(s.failedNames, username)
	now = time.Now()
	s.makeSessionRoomLocked(username, now)
	var secret [sessionTokenBytes]byte
	rand.Read(secret[:])
	token := base64.RawURLEncoding.EncodeToString(secret[:])
	// This identifier binds requests to the workspace but cannot authenticate them.
	var identifier [sessionTokenBytes]byte
	rand.Read(identifier[:])
	id := base64.RawURLEncoding.EncodeToString(identifier[:])
	expires := now.Add(sessionLifetime)
	s.sessions[sha256.Sum256([]byte(token))] = authSession{username: username, id: id, expires: expires}
	s.mu.Unlock()
	writeSessionCookie(w, r, configuredHost, token, expires)
	sendJSON(w, 200, sessionView{current.account, id, expires.UTC()})
}

// The account count and per-account cap bound the entire session store.
func (s *accountStore) makeSessionRoomLocked(username string, now time.Time) {
	var oldest [sha256.Size]byte
	var oldestExpiry time.Time
	count := 0
	for digest, session := range s.sessions {
		if !now.Before(session.expires) {
			delete(s.sessions, digest)
		} else if session.username == username {
			count++
			// Every session has the same lifetime, so expiration order is issuance order.
			if oldestExpiry.IsZero() || session.expires.Before(oldestExpiry) {
				oldest, oldestExpiry = digest, session.expires
			}
		}
	}
	if count >= maxSessionsPerAccount {
		delete(s.sessions, oldest)
	}
}

func (s *accountStore) logout(w http.ResponseWriter, r *http.Request, configuredHost string) {
	revoked := false
	if digest, ok := sessionDigest(r); ok && s != nil {
		s.mu.Lock()
		if _, active := s.resolveLocked(digest); active {
			delete(s.sessions, digest)
			revoked = true
		}
		s.mu.Unlock()
	}
	// An idempotent retry must not send a deletion for a newer browser cookie.
	if revoked {
		writeSessionCookie(w, r, configuredHost, "", time.Time{})
	}
	w.WriteHeader(http.StatusNoContent)
}

func originAuthority(host, scheme string) string {
	h, port, err := net.SplitHostPort(host)
	if err != nil {
		return strings.ToLower(host)
	}
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		if strings.Contains(h, ":") {
			return "[" + strings.ToLower(h) + "]"
		}
		return strings.ToLower(h)
	}
	return strings.ToLower(host)
}

func trustedRequestOrigin(r *http.Request, configuredHost string) bool {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	} // Native clients do not send Origin.
	if len(origins) != 1 {
		return false
	}
	u, err := url.Parse(origins[0])
	if err != nil || u.Host == "" || u.User != nil || u.Path != "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || strings.Contains(origins[0], "#") {
		return false
	}
	// Only actual TLS or the explicit HTTPS deployment hostname can vouch for HTTPS.
	if u.Scheme == "https" && configuredHost != "" && strings.EqualFold(u.Hostname(), configuredHost) {
		if originAuthority(u.Host, "https") == originAuthority(r.Host, "https") {
			return true
		}
		// A loopback Host rewrite is supported only for the configured default-port origin.
		return allowedHost(r.Host, "") && originAuthority(u.Host, "https") == strings.ToLower(configuredHost)
	}
	if u.Scheme == "https" && r.TLS != nil || u.Scheme == "http" && r.TLS == nil && allowedHost(r.Host, "") {
		return originAuthority(u.Host, u.Scheme) == originAuthority(r.Host, u.Scheme)
	}
	return false
}

func (s *accountStore) authGate(next http.Handler, configuredHost string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1" && !strings.HasPrefix(r.URL.Path, "/api/v1/") {
			next.ServeHTTP(w, r)
			return
		}
		public := r.Method == http.MethodPost && (r.URL.Path == "/api/v1/auth/login" || r.URL.Path == "/api/v1/auth/logout")
		public = public || r.URL.Path == "/api/v1/auth/setup" && (r.Method == http.MethodGet || r.Method == http.MethodPost)
		unsafe := r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions
		session, active := s.resolve(r)
		if !active && !public {
			apiFailure(w, 401, "authentication_required")
			return
		}
		if active {
			binding := r.Header.Values(sessionHeader)
			if (unsafe || len(binding) != 0) && (len(binding) != 1 || binding[0] != session.SessionID) {
				apiFailure(w, 401, "authentication_required")
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), currentSessionKey{}, session))
		}
		if unsafe {
			header := r.Header.Values("X-Games-Request")
			if len(header) != 1 || header[0] != "1" || !trustedRequestOrigin(r, configuredHost) {
				apiFailure(w, 403, "request_forbidden")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
