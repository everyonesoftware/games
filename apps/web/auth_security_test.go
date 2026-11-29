package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type suspendedBody struct {
	io.ReadCloser
	started chan struct{}
	resume  chan struct{}
}

func (b *suspendedBody) Read(p []byte) (int, error) {
	if b.started != nil {
		close(b.started)
		<-b.resume
		b.started = nil
	}
	return b.ReadCloser.Read(p)
}

func TestRevocationStopsInFlightImportBeforePublication(t *testing.T) {
	authFixture(t)
	imports := t.TempDir()
	t.Setenv("GAMES_IMPORT_DIR", imports)
	h := application(t.TempDir())
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	assertAPI(t, api(h, "POST", "/accounts", `{"username":"member","password":"`+memberPassword+`","canUpload":true}`, admin), 201, "")
	member := loginAccount(t, h, "member", memberPassword)
	started, resume := make(chan struct{}), make(chan struct{})
	resumeOnce := func() {
		select {
		case <-resume:
		default:
			close(resume)
		}
	}
	defer resumeOnce()
	paused := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = &suspendedBody{ReadCloser: r.Body, started: started, resume: resume}
		withSession(h, member).ServeHTTP(w, r)
	})
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		result <- importRequest(t, paused, `{"games":[{"title":"Blocked import","platform":"gba","files":["game.gba"]}]}`, "", "", "bytes")
	}()
	select {
	case <-started:
	case r := <-result:
		t.Fatalf("request didn't reach multipart input: %d %s", r.Code, r.Body)
	case <-time.After(5 * time.Second):
		t.Fatal("request did not begin")
	}
	assertAPI(t, api(h, "PATCH", "/accounts/member", `{"canUpload":false}`, admin), 200, "")
	resumeOnce()
	select {
	case r := <-result:
		assertAPI(t, r, 403, `{"error":"upload_forbidden"}`)
	case <-time.After(5 * time.Second):
		t.Fatal("request did not finish")
	}
	entries, err := os.ReadDir(imports)
	if err != nil || len(entries) != 0 {
		t.Fatalf("rejected import left data: %v %v", entries, err)
	}
}

func TestAuthenticationRejectsAmbiguousJSON(t *testing.T) {
	authFixture(t)
	h := application(t.TempDir())
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	assertAPI(t, api(h, "POST", "/accounts", `{"username":"member","password":"`+memberPassword+`","CanUpload":true,"canUpload":false}`, admin), 400, "")
	assertAPI(t, api(h, "POST", "/auth/login", `{"username":"xyz","username":"fixture-admin","password":"`+adminPassword+`"}`, nil), 400, "")
	assertAPI(t, api(h, "POST", "/auth/login", strings.Repeat(" ", 4096)+`{}`, nil), 400, "")
}

func TestAccountStoreRejectsAmbiguousFile(t *testing.T) {
	dir := authFixture(t)
	loose := t.TempDir()
	application(loose)
	path := filepath.Join(dir, "accounts.json")
	state, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	state = []byte(strings.Replace(string(state), `"format":1`, `"format":2,"format":1`, 1))
	if err = os.WriteFile(path, state, 0600); err != nil {
		t.Fatal(err)
	}
	restarted := application(loose)
	assertAPI(t, api(restarted, "GET", "/library", "", nil), 401, "")
	assertAPI(t, api(restarted, "POST", "/auth/login", `{"username":"fixture-admin","password":"`+adminPassword+`"}`, nil), 503, `{"error":"auth_unavailable"}`)
}

func TestMissingOrUnsafeAccountConfigurationFailsClosed(t *testing.T) {
	for _, scenario := range []string{"missing", "same-as-library", "nonregular-password", "oversized-password", "insecure-account-file"} {
		t.Run(scenario, func(t *testing.T) {
			store := authFixture(t)
			loose := t.TempDir()
			switch scenario {
			case "missing":
				t.Setenv("GAMES_AUTH_DIR", "")
			case "same-as-library":
				t.Setenv("GAMES_AUTH_DIR", loose)
			case "nonregular-password":
				t.Setenv("GAMES_ADMIN_PASSWORD_FILE", t.TempDir())
			case "oversized-password":
				if err := os.WriteFile(os.Getenv("GAMES_ADMIN_PASSWORD_FILE"), []byte(strings.Repeat("a", 257)+"\r\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "insecure-account-file":
				application(loose)
				if err := os.Chmod(filepath.Join(store, "accounts.json"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			h := application(loose)
			assertAPI(t, api(h, "GET", "/library", "", nil), 401, `{"error":"authentication_required"}`)
			assertAPI(t, api(h, "POST", "/auth/login", `{"username":"fixture-admin","password":"`+adminPassword+`"}`, nil), 503, `{"error":"auth_unavailable"}`)
			assertAPI(t, request(h, "GET", "/healthz", "localhost"), 200, `{"status":"ok"}`)
		})
	}
}

func TestLoginOriginAndCookieSecurity(t *testing.T) {
	authFixture(t)
	loose := t.TempDir()
	h := application(loose)
	const body = `{"username":"fixture-admin","password":"` + adminPassword + `"}`
	const path = "/api/v1/auth/login"
	assertAPI(t, accountRequest(h, "POST", "localhost:8080", path, body, nil, nil), 403, "")
	forwarded := map[string]string{"X-Games-Request": "1", "Origin": "https://localhost:8080", "Forwarded": "proto=https;host=localhost:8080", "X-Forwarded-Proto": "https", "X-Forwarded-Host": "localhost:8080"}
	assertAPI(t, accountRequest(h, "POST", "localhost:8080", path, body, nil, forwarded), 403, "")
	delete(forwarded, "Origin")
	local := accountRequest(h, "POST", "localhost:8080", path, body, nil, forwarded)
	assertAPI(t, local, 200, "")
	if c := local.Result().Cookies(); len(c) != 1 || c[0].Secure {
		t.Fatal("forwarded headers must not change cookie policy")
	}
	const host = "games.private.example"
	t.Setenv("GAMES_ALLOWED_HOST", host)
	h = application(loose)
	for _, c := range []struct {
		host, origin string
		status       int
	}{
		{"localhost:8080", "https://" + host, 200},
		{"localhost:8080", "", 200},
		{host + ":8443", "https://" + host + ":8443", 200},
		{host, "http://" + host, 403},
		{host, "https://other.invalid", 403},
		{host + ":8443", "https://" + host, 403},
		{"localhost:8080", "null", 403},
	} {
		headers := map[string]string{"X-Games-Request": "1"}
		if c.origin != "" {
			headers["Origin"] = c.origin
		}
		r := accountRequest(h, "POST", c.host, path, body, nil, headers)
		assertAPI(t, r, c.status, "")
		if c.status == 200 {
			cookies := r.Result().Cookies()
			if len(cookies) != 1 || !cookies[0].Secure {
				t.Fatal("HTTPS deployment did not issue a Secure cookie")
			}
		}
	}
}

func TestLoginThrottlesIncorrectKnownAndUnknownCredentials(t *testing.T) {
	authFixture(t)
	h := application(t.TempDir())
	for i := range 8 {
		username := "fixture-admin"
		if i%2 == 0 {
			username = "unknown-user"
		}
		assertAPI(t, api(h, "POST", "/auth/login", `{"username":"`+username+`","password":"wrong long password"}`, nil), 401, `{"error":"invalid_credentials"}`)
	}
	r := api(h, "POST", "/auth/login", `{"username":"fixture-admin","password":"`+adminPassword+`"}`, nil)
	assertAPI(t, r, 429, "")
	if r.Header().Get("Retry-After") == "" {
		t.Fatal("missing retry signal")
	}
}

func TestProxyLoginThrottleDoesNotBlockUnrelatedUser(t *testing.T) {
	authFixture(t)
	t.Setenv("GAMES_ALLOWED_HOST", "games.private.example")
	h := application(t.TempDir())
	for range 8 {
		assertAPI(t, api(h, "POST", "/auth/login", `{"username":"unknown-user","password":"wrong long password"}`, nil), 401, `{"error":"invalid_credentials"}`)
	}
	assertAPI(t, api(h, "POST", "/auth/login", `{"username":"UNKNOWN-USER","password":"wrong long password"}`, nil), 429, `{"error":"login_throttled"}`)
	loginAccount(t, h, "fixture-admin", adminPassword)
}

func TestInitializedStoreInUnwritableDirectoryFailsClosed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("run as non-root to exercise directory permissions")
	}
	dir := authFixture(t)
	loose := t.TempDir()
	h := application(loose)
	loginAccount(t, h, "fixture-admin", adminPassword)
	path := filepath.Join(dir, accountFile)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0700); err != nil {
			t.Error(err)
		}
	})
	if probe, err := os.CreateTemp(dir, ".permission-check-*"); err == nil {
		probe.Close()
		os.Remove(probe.Name())
		t.Fatal("test process can still write to the read-only directory")
	} else if !os.IsPermission(err) {
		t.Fatal(err)
	}
	t.Setenv("GAMES_ADMIN_PASSWORD_FILE", "")
	h = application(loose)
	assertAPI(t, api(h, "POST", "/auth/login", `{"username":"fixture-admin","password":"`+adminPassword+`"}`, nil), 503, `{"error":"auth_unavailable"}`)
	assertAPI(t, api(h, "GET", "/library", "", nil), 401, `{"error":"authentication_required"}`)
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatalf("failed reopen changed account data: %v", err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	loginAccount(t, application(loose), "fixture-admin", adminPassword)
	after, err = os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatalf("successful reopen changed account data: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != accountFile {
		t.Fatalf("reopen left probe files: %v %v", entries, err)
	}
}
