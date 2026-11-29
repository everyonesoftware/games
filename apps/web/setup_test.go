package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestFirstAdministratorSetup(t *testing.T) {
	dir := emptyAuthFixture(t)
	library := t.TempDir()
	h := application(library)
	const path = "/auth/setup"
	const credentials = `{"username":"First-Admin","password":"` + adminPassword + `"}`
	assertAPI(t, api(h, "GET", path, "", nil), 200, `{"required":true}`)
	assertAPI(t, api(h, "GET", "/library", "", nil), 401, "")
	assertAPI(t, api(h, "POST", "/accounts", credentials, nil), 401, "")
	for _, headers := range []map[string]string{nil, {"X-Games-Request": "1", "Origin": "https://untrusted.example"}} {
		assertAPI(t, accountRequest(h, "POST", "localhost:8080", "/api/v1"+path, credentials, nil, headers), 403, `{"error":"request_forbidden"}`)
	}
	assertAPI(t, api(h, "POST", path, `{"username":"first-admin","password":"short"}`, nil), 400, `{"error":"invalid_account"}`)
	assertAPI(t, api(h, "GET", path, "", nil), 200, `{"required":true}`)

	// Even two processes pointed at the same empty store cannot publish two admins.
	other := application(library)
	replies := make(chan *httptest.ResponseRecorder, 2)
	go func() { replies <- api(h, "POST", path, credentials, nil) }()
	go func() { replies <- api(other, "POST", path, credentials, nil) }()
	successes := 0
	for range 2 {
		reply := <-replies
		if reply.Code == 201 {
			assertAPI(t, reply, 201, `{"username":"first-admin","admin":true,"canUpload":true}`)
			successes++
		} else {
			assertAPI(t, reply, 409, `{"error":"setup_complete"}`)
		}
	}
	if successes != 1 {
		t.Fatalf("expected exactly one admin creation; got %d", successes)
	}
	h = application(library)
	assertAPI(t, api(h, "GET", path, "", nil), 200, `{"required":false}`)
	assertAPI(t, api(h, "POST", path, credentials, nil), 409, `{"error":"setup_complete"}`)
	admin := loginAccount(t, h, "first-admin", adminPassword)
	assertAPI(t, api(h, "GET", "/accounts", "", admin), 200, `{"accounts":[{"username":"first-admin","admin":true,"canUpload":true}]}`)

	if err := os.WriteFile(filepath.Join(dir, accountFile), []byte(`{"format":1,"accounts":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	broken := application(library)
	assertAPI(t, api(broken, "GET", path, "", nil), 503, `{"error":"auth_unavailable"}`)
	assertAPI(t, api(broken, "POST", path, credentials, nil), 503, `{"error":"auth_unavailable"}`)
}

func TestSetupRequiresAnOperatorProvisionedAccountDirectory(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "unmounted-accounts")
	t.Setenv("GAMES_AUTH_DIR", missing)
	t.Setenv("GAMES_ALLOWED_HOST", "")
	t.Setenv("GAMES_IMPORT_DIR", "")
	h := application(t.TempDir())
	assertAPI(t, api(h, "GET", "/auth/setup", "", nil), 503, `{"error":"auth_unavailable"}`)
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("server created an account directory instead of requiring persistent storage: %v", err)
	}
}

func TestSetupUnavailableWhenAccountDirectoryDisappears(t *testing.T) {
	dir := emptyAuthFixture(t)
	h := application(t.TempDir())
	assertAPI(t, api(h, "GET", "/auth/setup", "", nil), 200, `{"required":true}`)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	assertAPI(t, api(h, "GET", "/auth/setup", "", nil), 503, `{"error":"auth_unavailable"}`)
}

func TestSetupDoesNotConfirmAnUnsyncedAdministrator(t *testing.T) {
	dir := t.TempDir()
	s, err := openAccountStore(dir, t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	s.syncDir = func(*os.Root) error { return errors.New("injected directory sync failure") }
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/auth/setup", func(w http.ResponseWriter, r *http.Request) { s.setupAdmin(w, r, true) })
	mux.HandleFunc("GET /api/v1/auth/setup", func(w http.ResponseWriter, _ *http.Request) { s.setupStatus(w, true) })
	mux.HandleFunc("POST /api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) { s.login(w, r, "") })
	h := s.authGate(mux, "")
	const credentials = `{"username":"first-admin","password":"` + adminPassword + `"}`
	assertAPI(t, api(h, "POST", "/auth/setup", credentials, nil), 503, `{"error":"account_store_unavailable"}`)
	if info, err := os.Stat(filepath.Join(dir, accountFile)); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("creation did not reach publication: %v", err)
	}
	assertAPI(t, api(h, "GET", "/auth/setup", "", nil), 503, `{"error":"auth_unavailable"}`)
	assertAPI(t, api(h, "POST", "/auth/login", credentials, nil), 401, `{"error":"invalid_credentials"}`)
	s.syncDir = syncAccountDirectory
	assertAPI(t, api(h, "GET", "/auth/setup", "", nil), 200, `{"required":false}`)
	assertAPI(t, api(h, "POST", "/auth/setup", credentials, nil), 409, `{"error":"setup_complete"}`)
	loginAccount(t, h, "first-admin", adminPassword)
}

func TestSetupDoesNotConfirmAccountsOnAReplacedDirectory(t *testing.T) {
	parent := t.TempDir()
	dir, moved := filepath.Join(parent, "accounts"), filepath.Join(parent, "moved")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := openAccountStore(dir, t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	s.syncDir = func(root *os.Root) error {
		if err := os.Rename(dir, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := readAccountFile(root); err != nil {
			t.Fatalf("setup directory handle did not retain the original account: %v", err)
		}
		return syncAccountDirectory(root)
	}
	const credentials = `{"username":"first-admin","password":"` + adminPassword + `"}`
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.setupAdmin(w, r, true) })
	assertAPI(t, api(h, "POST", "/auth/setup", credentials, nil), 503, `{"error":"account_store_unavailable"}`)
	if _, err := os.Stat(filepath.Join(dir, accountFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("replacement directory was modified: %v", err)
	}
	if _, err := s.setupRequired(); err == nil {
		t.Fatal("replacement directory was accepted")
	}
}

func TestSetupRejectsCredentialsFromAnUnsafeAccountDirectory(t *testing.T) {
	dir := emptyAuthFixture(t)
	library := t.TempDir()
	h := application(library)
	assertAPI(t, api(application(library), "POST", "/auth/setup", `{"username":"Fixture-Admin","password":"`+adminPassword+`"}`, nil), 201, "")
	if err := os.Chmod(dir, 0770); err != nil {
		t.Fatal(err)
	}
	assertAPI(t, api(h, "GET", "/auth/setup", "", nil), 503, `{"error":"auth_unavailable"}`)
}

func TestSetupOnPrivateIngressRequiresOperatorOptIn(t *testing.T) {
	emptyAuthFixture(t)
	const host = "games.private.example"
	t.Setenv("GAMES_ALLOWED_HOST", host)
	library := t.TempDir()
	const credentials = `{"username":"first-admin","password":"` + adminPassword + `"}`
	const path = "/api/v1/auth/setup"
	call := func(h http.Handler, method, upstreamHost string, body string) *httptest.ResponseRecorder {
		return accountRequest(h, method, upstreamHost, path, body, nil, map[string]string{
			"X-Games-Request": "1", "Origin": "https://" + host,
		})
	}
	h := application(library)
	for _, upstreamHost := range []string{host, "localhost:8080"} {
		assertAPI(t, call(h, "GET", upstreamHost, ""), 403, `{"error":"setup_requires_operator"}`)
		assertAPI(t, call(h, "POST", upstreamHost, credentials), 403, `{"error":"setup_requires_operator"}`)
	}
	t.Setenv("GAMES_ALLOW_REMOTE_SETUP", "1")
	h = application(library)
	assertAPI(t, call(h, "GET", host, ""), 200, `{"required":true}`)
	assertAPI(t, call(h, "POST", "localhost:8080", credentials), 201, `{"username":"first-admin","admin":true,"canUpload":true}`)
	t.Setenv("GAMES_ALLOW_REMOTE_SETUP", "")
	h = application(library)
	assertAPI(t, call(h, "GET", host, ""), 200, `{"required":false}`)
}
