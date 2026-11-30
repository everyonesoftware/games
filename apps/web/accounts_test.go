package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const adminPassword = "test administrator password"
const memberPassword = "test member password"

func authFixture(t *testing.T) string {
	t.Helper()
	dir := emptyAuthFixture(t)
	h := application(t.TempDir())
	assertAPI(t, api(h, "POST", "/auth/setup", `{"username":"Fixture-Admin","password":"`+adminPassword+`"}`, nil), 201, "")
	return dir
}

func emptyAuthFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("GAMES_AUTH_DIR", dir)
	t.Setenv("GAMES_UPLOAD_DIR", "")
	t.Setenv("GAMES_IMPORT_DIR", "")
	t.Setenv("GAMES_ALLOWED_HOST", "")
	t.Setenv("GAMES_ALLOW_REMOTE_SETUP", "")
	return dir
}

func accountRequest(h http.Handler, method, host, path, body string, cookie *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://"+host+path, strings.NewReader(body))
	if cookie != nil {
		r.AddCookie(cookie)
	}
	for key, value := range headers {
		r.Header.Set(key, value)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

type fixtureSession struct {
	*http.Cookie
	ID string
}

func api(h http.Handler, method, path, body string, session *fixtureSession) *httptest.ResponseRecorder {
	headers := map[string]string{"Content-Type": "application/json", "X-Games-Request": "1"}
	var cookie *http.Cookie
	if session != nil {
		cookie = session.Cookie
		headers["X-Games-Session"] = session.ID
	}
	return accountRequest(h, method, "localhost:8080", "/api/v1"+path, body, cookie, headers)
}

func assertAPI(t *testing.T, r *httptest.ResponseRecorder, status int, exact string) {
	t.Helper()
	if r.Code != status || (exact != "" && strings.TrimSpace(r.Body.String()) != exact) {
		t.Fatalf("got %d %s; want %d %s", r.Code, r.Body, status, exact)
	}
}

func loginAccount(t *testing.T, h http.Handler, username, password string) *fixtureSession {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": username, "password": password})
	r := api(h, "POST", "/auth/login", string(body), nil)
	assertAPI(t, r, 200, "")
	cookies := r.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "games_session" || cookies[0].Value == "" || cookies[0].Path != "/api/v1" || cookies[0].Domain != "" || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatal("missing or unsafe session cookie")
	}
	var session struct {
		ID string `json:"sessionId"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &session); err != nil || session.ID == "" {
		t.Fatalf("missing session binding: %v", err)
	}
	return &fixtureSession{cookies[0], session.ID}
}

func TestSessionMetadataAndBinding(t *testing.T) {
	authFixture(t)
	h := application(t.TempDir())
	const credentials = `{"username":"fixture-admin","password":"` + adminPassword + `"}`
	const create = `{"username":"member","password":"` + memberPassword + `","canUpload":false}`
	call := func(method, path, body string, cookie *http.Cookie, binding string) *httptest.ResponseRecorder {
		headers := map[string]string{"X-Games-Request": "1"}
		if binding != "" {
			headers["X-Games-Session"] = binding
		}
		return accountRequest(h, method, "localhost:8080", "/api/v1"+path, body, cookie, headers)
	}
	readSession := func(r *httptest.ResponseRecorder) (string, string) {
		t.Helper()
		assertAPI(t, r, 200, "")
		var session struct {
			Username  string `json:"username"`
			Admin     bool   `json:"admin"`
			CanUpload bool   `json:"canUpload"`
			ID        string `json:"sessionId"`
			ExpiresAt string `json:"expiresAt"`
		}
		if err := json.Unmarshal(r.Body.Bytes(), &session); err != nil || session.Username != "fixture-admin" || !session.Admin || !session.CanUpload {
			t.Fatalf("invalid top-level session account: %s (%v)", r.Body, err)
		}
		return session.ID, session.ExpiresAt
	}
	before := time.Now()
	a := call("POST", "/auth/login", credentials, nil, "")
	idA, expiresA := readSession(a)
	cookieA := a.Result().Cookies()[0]
	deadline, err := time.Parse(time.RFC3339Nano, expiresA)
	if err != nil || !cookieA.Expires.Equal(deadline.Truncate(time.Second)) {
		t.Fatal("login cookie must persist across browser restarts, up to the seven-day server deadline")
	}
	b := call("POST", "/auth/login", credentials, nil, "")
	idB, _ := readSession(b)
	cookieB := b.Result().Cookies()[0]

	const unauthorized = `{"error":"authentication_required"}`
	t.Run("metadata and possession", func(t *testing.T) {
		for _, id := range []string{idA, idB} {
			decoded, err := base64.RawURLEncoding.Strict().DecodeString(id)
			if err != nil || len(id) != 43 || len(decoded) != 32 || id == cookieA.Value || id == cookieB.Value {
				t.Fatal("sessionId is missing, malformed or a credential")
			}
		}
		if idA == idB {
			t.Fatal("two active sessions share a sessionId")
		}
		expiry, err := time.Parse(time.RFC3339, expiresA)
		if err != nil || !strings.HasSuffix(expiresA, "Z") || expiry.Before(before.Add(7*24*time.Hour-time.Second)) || expiry.After(time.Now().Add(7*24*time.Hour)) {
			t.Fatalf("invalid expiry: %q (%v)", expiresA, err)
		}
		for _, binding := range []string{"", idA} {
			if id, expires := readSession(call("GET", "/auth/session", "", cookieA, binding)); id != idA || expires != expiresA {
				t.Fatal("session read changed the identity or expiry")
			}
		}
		assertAPI(t, call("GET", "/library", "", &http.Cookie{Name: "games_session", Value: idA}, idA), 401, unauthorized)
	})
	t.Run("stale reads", func(t *testing.T) {
		for _, path := range []string{"/auth/session", "/library", "/version", "/imports", "/accounts"} {
			assertAPI(t, call("GET", path, "", cookieB, idA), 401, unauthorized)
		}
	})
	t.Run("stale writes", func(t *testing.T) {
		for _, binding := range []string{"", idA} {
			assertAPI(t, call("POST", "/accounts", create, cookieB, binding), 401, unauthorized)
			assertAPI(t, call("POST", "/imports", "", cookieB, binding), 401, unauthorized)
			assertAPI(t, call("POST", "/auth/login", credentials, cookieB, binding), 401, unauthorized)
		}
		assertAPI(t, call("POST", "/accounts", create, cookieB, idB), 201, "")
	})
	t.Run("stale logout and successful rotation", func(t *testing.T) {
		for _, binding := range []string{"", idA} {
			r := call("POST", "/auth/logout", "", cookieB, binding)
			assertAPI(t, r, 401, unauthorized)
			if len(r.Header().Values("Set-Cookie")) != 0 {
				t.Fatal("stale logout changed the cookie")
			}
		}
		r := call("POST", "/auth/login", credentials, cookieB, idB)
		idC, _ := readSession(r)
		cookieC := r.Result().Cookies()[0]
		if idC == idB || cookieC.Value == cookieB.Value {
			t.Fatal("login did not rotate the existing session")
		}
		assertAPI(t, call("GET", "/auth/session", "", cookieB, idB), 401, unauthorized)
		assertAPI(t, call("GET", "/auth/session", "", cookieC, idC), 200, "")
		assertAPI(t, call("GET", "/auth/session", "", cookieA, idA), 200, "")
		logout := call("POST", "/auth/logout", "", cookieC, idC)
		assertAPI(t, logout, 204, "")
		cookies := logout.Result().Cookies()
		if len(cookies) != 1 || cookies[0].MaxAge >= 0 || cookies[0].Value != "" {
			t.Fatal("bound logout did not clear the cookie")
		}
		assertAPI(t, call("GET", "/auth/session", "", cookieC, idC), 401, unauthorized)
		for _, retry := range []*http.Cookie{cookieC, nil} {
			r := call("POST", "/auth/logout", "", retry, idC)
			assertAPI(t, r, 204, "")
			if len(r.Header().Values("Set-Cookie")) != 0 {
				t.Fatal("idempotent logout should leave the browser cookie alone")
			}
		}
	})
}

func TestSessionLimitEvictsOldestOnlyWithinAccount(t *testing.T) {
	authFixture(t)
	h := application(t.TempDir())
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	assertAPI(t, api(h, "POST", "/accounts", `{"username":"member","password":"`+memberPassword+`","canUpload":false}`, admin), 201, "")
	// One account may have up to 16 active sessions; issuing another must
	// evict its own oldest session, never an older session of another user.
	var memberSessions []*fixtureSession
	for range 17 {
		memberSessions = append(memberSessions, loginAccount(t, h, "member", memberPassword))
	}
	assertAPI(t, api(h, "GET", "/auth/session", "", memberSessions[0]), 401, `{"error":"authentication_required"}`)
	for _, cookie := range memberSessions[1:] {
		assertAPI(t, api(h, "GET", "/auth/session", "", cookie), 200, "")
	}
	assertAPI(t, api(h, "GET", "/auth/session", "", admin), 200, "")
	other := loginAccount(t, h, "fixture-admin", adminPassword)
	assertAPI(t, api(h, "GET", "/auth/session", "", other), 200, "")
}

func TestAccountsGateAndLogout(t *testing.T) {
	authFixture(t)
	t.Setenv("GAMES_ALLOWED_HOST", "")
	t.Setenv("GAMES_UPLOAD_TOKEN", fixtureToken)
	h := application(t.TempDir())
	for _, path := range []string{"/library", "/version", "/imports", "/accounts", "/auth/session"} {
		t.Run(path, func(t *testing.T) { assertAPI(t, api(h, "GET", path, "", nil), 401, "") })
	}
	assertAPI(t, accountRequest(h, "POST", "localhost:8080", "/api/v1/imports", "", nil, map[string]string{"X-Games-Request": "1", "Authorization": "Bearer " + fixtureToken}), 401, "")
	assertAPI(t, request(h, "POST", "/api/v1/imports", "localhost:8080"), 401, `{"error":"authentication_required"}`)
	assertAPI(t, request(h, "GET", "/healthz", "localhost"), 200, `{"status":"ok"}`)
	admin := loginAccount(t, h, "FIXTURE-ADMIN", adminPassword)
	if admin.Secure {
		t.Fatal("local HTTP requires a usable cookie")
	}
	assertAPI(t, api(h, "GET", "/auth/session", "", admin), 200, "")
	assertAPI(t, api(h, "GET", "/library", "", admin), 200, `{"games":[]}`)
	logout := api(h, "POST", "/auth/logout", "", admin)
	assertAPI(t, logout, 204, "")
	if cookies := logout.Result().Cookies(); len(cookies) != 1 || cookies[0].MaxAge >= 0 || cookies[0].Value != "" {
		t.Fatal("logout did not clear the cookie")
	}
	assertAPI(t, api(h, "GET", "/library", "", admin), 401, "")
	assertAPI(t, api(h, "POST", "/auth/logout", "", admin), 204, "")
}

func withSession(h http.Handler, session *fixtureSession) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Games-Request", "1")
		r.Header.Set("X-Games-Session", session.ID)
		r.AddCookie(session.Cookie)
		h.ServeHTTP(w, r)
	})
}

func asFixtureAdmin(t *testing.T, h http.Handler) http.Handler {
	t.Helper()
	return withSession(h, loginAccount(t, h, "fixture-admin", adminPassword))
}

func TestAccountGrantRevokeAndRestart(t *testing.T) {
	store := authFixture(t)
	loose, imports := t.TempDir(), t.TempDir()
	t.Setenv("GAMES_IMPORT_DIR", imports)
	t.Setenv("GAMES_UPLOAD_TOKEN", "")
	h := application(loose)
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	create := `{"username":"New-Member","password":"` + memberPassword + `","canUpload":false}`
	assertAPI(t, api(h, "POST", "/accounts", create, nil), 401, "")
	assertAPI(t, api(h, "POST", "/accounts", create, admin), 201, `{"username":"new-member","admin":false,"canUpload":false}`)
	assertAPI(t, api(h, "POST", "/accounts", create, admin), 409, "")
	member := loginAccount(t, h, "new-member", memberPassword)
	assertAPI(t, api(h, "GET", "/accounts", "", member), 403, "")
	assertAPI(t, api(h, "POST", "/accounts", create, member), 403, "")
	assertAPI(t, api(h, "PATCH", "/accounts/new-member", `{"canUpload":true}`, member), 403, "")
	const list = `{"accounts":[{"username":"fixture-admin","admin":true,"canUpload":true},{"username":"new-member","admin":false,"canUpload":false}]}`
	assertAPI(t, api(h, "GET", "/accounts", "", admin), 200, list)
	assertAPI(t, api(h, "GET", "/imports", "", member), 200, `{"enabled":true,"maxFiles":32,"maxFileBytes":1073741824,"maxBytes":2147483648}`)
	const manifest = `{"games":[{"title":"Shared import","platform":"gba","files":["game.gba"]}]}`
	post := func() *httptest.ResponseRecorder {
		return importRequest(t, withSession(h, member), manifest, "", "", "unique game data")
	}
	assertAPI(t, post(), 403, `{"error":"upload_forbidden"}`)
	assertAPI(t, api(h, "PATCH", "/accounts/new-member", `{"canUpload":true}`, admin), 200, `{"username":"new-member","admin":false,"canUpload":true}`)
	assertAPI(t, post(), 201, "")
	assertAPI(t, api(h, "PATCH", "/accounts/new-member", `{"canUpload":false}`, admin), 200, `{"username":"new-member","admin":false,"canUpload":false}`)
	assertAPI(t, post(), 403, `{"error":"upload_forbidden"}`)
	if r := api(h, "GET", "/library", "", member); r.Code != 200 || !strings.Contains(r.Body.String(), "Shared import") {
		t.Fatalf("missing shared catalog after revoke: %d %s", r.Code, r.Body)
	}
	const newPassword = "replacement password"
	assertAPI(t, api(h, "PATCH", "/accounts/new-member", `{"password":"`+newPassword+`"}`, admin), 200, "")
	assertAPI(t, api(h, "GET", "/auth/session", "", member), 401, "")
	assertAPI(t, api(h, "POST", "/auth/login", `{"username":"new-member","password":"`+memberPassword+`"}`, nil), 401, "")
	member = loginAccount(t, h, "new-member", newPassword)
	entries, err := os.ReadDir(store)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected a single persisted file: %v %v", entries, err)
	}
	p := filepath.Join(store, entries[0].Name())
	info, err := os.Stat(p)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("insecure account file: %v %v", info, err)
	}
	data, err := os.ReadFile(p)
	if err != nil || strings.Contains(string(data), newPassword) || strings.Contains(string(data), adminPassword) || strings.Contains(string(data), member.Value) {
		t.Fatal("could not read account file or discovered plaintext secrets")
	}
	h = application(loose)
	assertAPI(t, api(h, "GET", "/auth/session", "", member), 401, "")
	admin = loginAccount(t, h, "fixture-admin", adminPassword)
	member = loginAccount(t, h, "new-member", newPassword)
	assertAPI(t, post(), 403, `{"error":"upload_forbidden"}`)
	assertAPI(t, api(h, "GET", "/accounts", "", admin), 200, list)
	t.Setenv("GAMES_IMPORT_DIR", "")
	h = application(loose)
	admin = loginAccount(t, h, "fixture-admin", adminPassword)
	assertAPI(t, importRequest(t, withSession(h, admin), manifest, "", "", "unused"), 503, `{"error":"uploads_disabled"}`)
}
