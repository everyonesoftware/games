package main

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const igdbSettingsPath = "/settings/igdb"

func TestIGDBSettingsRequiresBoundAdmin(t *testing.T) {
	authFixture(t)
	t.Setenv("GAMES_IGDB_CLIENT_ID", "legacy-fixture-client")
	t.Setenv("GAMES_IGDB_CLIENT_SECRET", "legacy-fixture-secret")
	h := applicationWithIGDBTransport(t.TempDir(), igdbIntegrationTransport(func(_ *http.Request) (*http.Response, error) {
		t.Fatal("status and unauthorized requests must not contact upstream")
		return nil, nil
	}))
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	assertAPI(t, api(h, "POST", "/accounts", `{"username":"uploader","password":"`+memberPassword+`","canUpload":true}`, admin), 201, "")
	uploader := loginAccount(t, h, "uploader", memberPassword)
	for _, method := range []string{"GET", "PUT", "DELETE"} {
		assertAPI(t, api(h, method, igdbSettingsPath, "", nil), 401, `{"error":"authentication_required"}`)
		for _, binding := range []string{"", "wrong-binding"} {
			headers := map[string]string{"X-Games-Request": "1"}
			if binding != "" {
				headers[sessionHeader] = binding
			}
			r := accountRequest(h, method, "localhost:8080", "/api/v1"+igdbSettingsPath, "", admin.Cookie, headers)
			assertAPI(t, r, 401, `{"error":"authentication_required"}`)
		}
		assertAPI(t, api(h, method, igdbSettingsPath, "", uploader), 403, `{"error":"admin_required"}`)
	}
	assertAPI(t, api(h, "GET", igdbSettingsPath, "", admin), 200, `{"configured":true,"source":"environment"}`)
}

func TestIGDBSettingsVerifiesBothUpstreamsBeforeReplacing(t *testing.T) {
	authDir := authFixture(t)
	t.Setenv("GAMES_IGDB_CLIENT_ID", "")
	t.Setenv("GAMES_IGDB_CLIENT_SECRET", "")
	var clientID string
	var calls []string
	h := applicationWithIGDBTransport(t.TempDir(), igdbIntegrationTransport(func(r *http.Request) (*http.Response, error) {
		payload, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		switch r.URL.String() {
		case "https://id.twitch.tv/oauth2/token":
			calls = append(calls, "twitch")
			form, err := url.ParseQuery(string(payload))
			clientID = form.Get("client_id")
			if err != nil || form.Get("client_secret") != "fixture-secret" || form.Get("grant_type") != "client_credentials" || r.Method != "POST" {
				t.Fatal("wrong Twitch token request")
			}
			if clientID == "twitch-reject" {
				return igdbSettingsResponse(400, `{"message":"fixture-secret"}`), nil
			}
			return igdbSettingsResponse(200, `{"access_token":"fixture-token","expires_in":3600,"token_type":"bearer"}`), nil
		case "https://api.igdb.com/v4/games":
			calls = append(calls, "igdb")
			if r.Method != "POST" || r.Header.Get("Client-ID") != clientID || r.Header.Get("Authorization") != "Bearer fixture-token" ||
				string(payload) != "fields id; limit 1;" {
				t.Fatal("wrong IGDB access probe")
			}
			switch clientID {
			case "igdb-reject":
				return igdbSettingsResponse(403, `{"message":"fixture-token"}`), nil
			case "igdb-outage":
				return igdbSettingsResponse(429, `{"message":"fixture-token"}`), nil
			case "igdb-malformed":
				return igdbSettingsResponse(200, `[{}]`), nil
			}
			return igdbSettingsResponse(200, `[{"id":42}]`), nil
		default:
			t.Fatal("unexpected upstream request")
			return nil, nil
		}
	}))
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	assertAPI(t, api(h, "GET", igdbSettingsPath, "", admin), 200, `{"configured":false,"source":"none"}`)
	put := func(id string) string { return `{"clientId":"` + id + `","clientSecret":"fixture-secret"}` }
	const saved = `{"configured":true,"source":"saved"}`
	var first []byte
	for _, tc := range []struct {
		name, body, calls string
		status            int
		response          string
	}{
		{"save", put("saved-fixture-client"), "twitch,igdb", 200, saved},
		{"invalid input", put(`bad\nclient`), "", 400, `{"error":"invalid_credentials"}`},
		{"Twitch rejects", put("twitch-reject"), "twitch", 400, `{"error":"invalid_credentials"}`},
		{"IGDB rejects", put("igdb-reject"), "twitch,igdb", 400, `{"error":"invalid_credentials"}`},
		{"IGDB rate limits", put("igdb-outage"), "twitch,igdb", 502, `{"error":"igdb_unavailable"}`},
		{"IGDB malformed", put("igdb-malformed"), "twitch,igdb", 502, `{"error":"igdb_unavailable"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls = nil
			assertAPI(t, api(h, "PUT", igdbSettingsPath, tc.body, admin), tc.status, tc.response)
			assertAPI(t, api(h, "GET", igdbSettingsPath, "", admin), 200, saved)
			if got := strings.Join(calls, ","); got != tc.calls {
				t.Fatalf("got upstream sequence %q; want %q", got, tc.calls)
			}
			data, err := os.ReadFile(filepath.Join(authDir, "igdb-settings.json"))
			if err != nil || !bytes.Contains(data, []byte("saved-fixture-client")) || bytes.Contains(data, []byte("fixture-token")) {
				t.Fatal("verified credentials were not saved, or the access token was persisted")
			}
			if first == nil {
				first = data
			} else if !bytes.Equal(first, data) {
				t.Fatal("rejected replacement changed persisted credentials")
			}
		})
	}
}

func igdbSettingsResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func TestIGDBSettingsRestartAndDisconnectPreserveMatches(t *testing.T) {
	authDir := authFixture(t)
	t.Setenv("GAMES_METADATA_FILE", "")
	t.Setenv("GAMES_IGDB_CLIENT_ID", "legacy-fixture-client")
	t.Setenv("GAMES_IGDB_CLIENT_SECRET", "legacy-fixture-secret")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Fixture Harbor.nes"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	var calls int
	transport := igdbIntegrationTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host == "id.twitch.tv" {
			payload, _ := io.ReadAll(r.Body)
			form, _ := url.ParseQuery(string(payload))
			id := form.Get("client_id")
			if form.Get("client_secret") != id+"-secret" && !(id == "legacy-fixture-client" && form.Get("client_secret") == "legacy-fixture-secret") {
				t.Fatal("wrong credentials loaded for token exchange")
			}
			return igdbSettingsResponse(200, `{"access_token":"`+id+`-token","expires_in":3600,"token_type":"bearer"}`), nil
		}
		id := r.Header.Get("Client-ID")
		if r.URL.Host != "api.igdb.com" || r.Header.Get("Authorization") != "Bearer "+id+"-token" {
			t.Fatal("wrong IGDB request after connection switch")
		}
		return igdbSettingsResponse(200, `[{"id":42,"name":"`+id+`","summary":"A persisted IGDB fixture.","platforms":[18]}]`), nil
	})
	h := applicationWithIGDBTransport(dir, transport)
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	gamePath := "/game-details/" + readGameDetailsCatalog(t, h, admin)[0].ID
	searchPath := gamePath + "/matches?q=Harbor&source=IGDB"
	const environment = `{"configured":true,"source":"environment"}`
	const saved = `{"configured":true,"source":"saved"}`
	const disconnected = `{"configured":false,"source":"none"}`
	assertAPI(t, api(h, "GET", igdbSettingsPath, "", admin), 200, environment)
	assertSearch := func(id string) {
		t.Helper()
		result := api(h, "GET", searchPath, "", admin)
		assertAPI(t, result, 200, "")
		if !strings.Contains(result.Body.String(), `"title":"`+id+`"`) {
			t.Fatal("search did not use the expected connection")
		}
	}
	assertSearch("legacy-fixture-client")
	put := func(id string) string { return `{"clientId":"` + id + `","clientSecret":"` + id + `-secret"}` }
	assertAPI(t, api(h, "PUT", igdbSettingsPath, put("saved-fixture-client"), admin), 200, saved)
	assertSearch("saved-fixture-client")
	assertAPI(t, api(h, "PUT", gamePath, `{"matchId":"igdb-42","source":"IGDB"}`, admin), 200, "")
	settingsFile := filepath.Join(authDir, "igdb-settings.json")
	if info, err := os.Lstat(settingsFile); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		t.Fatal("settings file is not a private regular file in the account root")
	}
	restart := func() {
		h = applicationWithIGDBTransport(dir, transport)
		admin = loginAccount(t, h, "fixture-admin", adminPassword)
	}
	before := calls
	restart()
	assertAPI(t, api(h, "GET", igdbSettingsPath, "", admin), 200, saved)
	if calls != before {
		t.Fatal("loading settings must not revalidate against upstream")
	}
	assertSearch("saved-fixture-client")
	before = calls
	assertAPI(t, api(h, "DELETE", igdbSettingsPath, "", admin), 200, disconnected)
	checkDisconnected := func() {
		t.Helper()
		assertAPI(t, api(h, "GET", igdbSettingsPath, "", admin), 200, disconnected)
		assertAPI(t, api(h, "GET", searchPath, "", admin), 503, `{"error":"metadata_unavailable"}`)
		detail := api(h, "GET", gamePath+"?match=1", "", admin)
		assertAPI(t, detail, 200, "")
		if detail.Header().Get("X-Games-Identify-Source") != "" || detail.Header().Get("X-Games-Match-Id") != "igdb-42" ||
			!strings.Contains(detail.Body.String(), `"description":"A persisted IGDB fixture."`) {
			t.Fatal("disconnect did not clear online capability while preserving the match snapshot")
		}
	}
	checkDisconnected()
	restart()
	checkDisconnected()
	if calls != before {
		t.Fatal("disconnected operations unexpectedly used upstream")
	}
	if data, err := os.ReadFile(settingsFile); err != nil || bytes.Contains(data, []byte("fixture-client")) || bytes.Contains(data, []byte("secret")) {
		t.Fatal("disconnect did not remove credentials from the settings record")
	}
	assertAPI(t, api(h, "PUT", igdbSettingsPath, put("replacement-fixture-client"), admin), 200, saved)
	assertSearch("replacement-fixture-client")
}

func TestIGDBSettingsDoesNotPublishAfterLogout(t *testing.T) {
	authDir := authFixture(t)
	t.Setenv("GAMES_IGDB_CLIENT_ID", "")
	t.Setenv("GAMES_IGDB_CLIENT_SECRET", "")
	entered := make(chan struct{})
	release := make(chan struct{})
	h := applicationWithIGDBTransport(t.TempDir(), igdbIntegrationTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "id.twitch.tv" {
			return igdbSettingsResponse(200, `{"access_token":"fixture-token","expires_in":3600,"token_type":"bearer"}`), nil
		}
		close(entered)
		select {
		case <-release:
			return igdbSettingsResponse(200, `[{"id":42}]`), nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}))
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		result <- api(h, "PUT", igdbSettingsPath, `{"clientId":"fixture-client","clientSecret":"fixture-secret"}`, admin)
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("save did not reach the IGDB verification probe")
	}
	logout := api(h, "POST", "/auth/logout", "", admin)
	close(release)
	assertAPI(t, logout, 204, "")
	select {
	case r := <-result:
		assertAPI(t, r, 401, `{"error":"authentication_required"}`)
	case <-time.After(2 * time.Second):
		t.Fatal("save did not finish")
	}
	if _, err := os.Lstat(filepath.Join(authDir, "igdb-settings.json")); !os.IsNotExist(err) {
		t.Fatal("revoked session wrote settings")
	}
	assertAPI(t, api(h, "GET", igdbSettingsPath, "", loginAccount(t, h, "fixture-admin", adminPassword)), 200, `{"configured":false,"source":"none"}`)
}

func TestIGDBSettingsSlowPutCannotOverwriteLaterMutation(t *testing.T) {
	const disconnected = `{"configured":false,"source":"none"}`
	const saved = `{"configured":true,"source":"saved"}`
	for _, tc := range []struct{ method, body, view, persisted string }{
		{"DELETE", "", disconnected, `{"format":1,"disabled":true}`},
		{"PUT", `{"clientId":"winner-client","clientSecret":"winner-fixture-secret"}`, saved, `{"format":1,"clientId":"winner-client","clientSecret":"winner-fixture-secret"}`},
	} {
		t.Run(tc.method, func(t *testing.T) {
			authDir := authFixture(t)
			entered := make(chan struct{})
			release := make(chan struct{})
			dir := t.TempDir()
			transport := igdbIntegrationTransport(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("Client-ID") == "slow-client" {
					close(entered)
					select {
					case <-release:
					case <-r.Context().Done():
						return nil, r.Context().Err()
					}
				}
				return igdbSuccessfulProbe(r)
			})
			h := applicationWithIGDBTransport(dir, transport)
			admin := loginAccount(t, h, "fixture-admin", adminPassword)
			result := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				result <- api(h, "PUT", igdbSettingsPath, `{"clientId":"slow-client","clientSecret":"slow-fixture-secret"}`, admin)
			}()
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				close(release)
				t.Fatal("slow save did not reach the provider")
			}
			winner := api(h, tc.method, igdbSettingsPath, tc.body, admin)
			close(release)
			assertAPI(t, winner, 200, tc.view)
			select {
			case r := <-result:
				assertAPI(t, r, 409, `{"error":"igdb_settings_changed"}`)
			case <-time.After(2 * time.Second):
				t.Fatal("slow save did not finish")
			}
			assertAPI(t, api(h, "GET", igdbSettingsPath, "", admin), 200, tc.view)
			if data, err := os.ReadFile(filepath.Join(authDir, igdbSettingsFile)); err != nil || string(data) != tc.persisted {
				t.Fatal("later mutation was not preserved on disk")
			}
			restarted := applicationWithIGDBTransport(dir, transport)
			assertAPI(t, api(restarted, "GET", igdbSettingsPath, "", loginAccount(t, restarted, "fixture-admin", adminPassword)), 200, tc.view)
		})
	}
}

func igdbSettingsRouteFixture(t *testing.T, authDir string, s *gameMetadataStore, transport http.RoundTripper) (http.Handler, *accountStore) {
	t.Helper()
	accounts, err := openAccountStore(authDir, t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	s.igdb.Store(loadIGDBConnection(accounts, transport))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) { accounts.login(w, r, "") })
	s.igdbSettingsRoutes(mux, accounts, transport)
	return accounts.authGate(mux, ""), accounts
}

func igdbSuccessfulProbe(r *http.Request) (*http.Response, error) {
	if r.URL.Host == "id.twitch.tv" {
		return igdbSettingsResponse(200, `{"access_token":"fixture-token","expires_in":3600,"token_type":"bearer"}`), nil
	}
	return igdbSettingsResponse(200, `[{"id":42}]`), nil
}

func TestIGDBSettingsFirstSaveHasNoAliasAtDirectorySync(t *testing.T) {
	authDir := authFixture(t)
	h, accounts := igdbSettingsRouteFixture(t, authDir, &gameMetadataStore{}, igdbIntegrationTransport(igdbSuccessfulProbe))
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	accounts.syncDir = func(root *os.Root) error {
		saved, err := root.Stat(igdbSettingsFile)
		if err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(authDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.Name() == igdbSettingsFile {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				t.Fatal(err)
			}
			if os.SameFile(saved, info) {
				t.Fatalf("first settings file has a second directory entry at the durability boundary: %s", entry.Name())
			}
		}
		return syncAccountDirectory(root)
	}
	assertAPI(t, api(h, "PUT", igdbSettingsPath, `{"clientId":"fixture-client","clientSecret":"fixture-secret"}`, admin), 200, `{"configured":true,"source":"saved"}`)
}

func TestIGDBSettingsStartupCleansOnlyOwnedTemps(t *testing.T) {
	authDir := authFixture(t)
	owned := igdbTempPrefix + strings.Repeat("a", 32)
	preserved := []string{".accounts-" + strings.Repeat("b", 26), igdbTempPrefix + "notes", igdbTempPrefix + strings.Repeat("c", 32)}
	for _, name := range append([]string{owned}, preserved[:2]...) {
		if err := os.WriteFile(filepath.Join(authDir, name), []byte("synthetic orphan content"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(preserved[0], filepath.Join(authDir, preserved[2])); err != nil {
		t.Fatal(err)
	}
	_ = application(t.TempDir())
	if _, err := os.Lstat(filepath.Join(authDir, owned)); !os.IsNotExist(err) {
		t.Fatalf("orphan IGDB stage survived startup: %v", err)
	}
	for _, name := range preserved {
		if _, err := os.Lstat(filepath.Join(authDir, name)); err != nil {
			t.Fatalf("startup touched unrelated entry %s: %v", name, err)
		}
	}
}

func TestIGDBSettingsKeepsLastDurableConnectionOnSyncFailure(t *testing.T) {
	const saved = `{"configured":true,"source":"saved"}`
	for _, tc := range []struct{ method, body, view, persisted string }{
		{"PUT", `{"clientId":"new-client","clientSecret":"new-fixture-secret"}`, saved, `{"format":1,"clientId":"new-client","clientSecret":"new-fixture-secret"}`},
		{"DELETE", "", `{"configured":false,"source":"none"}`, `{"format":1,"disabled":true}`},
	} {
		t.Run(tc.method, func(t *testing.T) {
			authDir := authFixture(t)
			s := &gameMetadataStore{}
			calls := 0
			h, accounts := igdbSettingsRouteFixture(t, authDir, s, igdbIntegrationTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				return igdbSuccessfulProbe(r)
			}))
			admin := loginAccount(t, h, "fixture-admin", adminPassword)
			assertAPI(t, api(h, "PUT", igdbSettingsPath, `{"clientId":"old-client","clientSecret":"old-fixture-secret"}`, admin), 200, saved)
			oldClient := s.onlineClient()
			accounts.syncDir = func(*os.Root) error { return errors.New("injected directory sync failure") }
			const unavailable = `{"error":"igdb_storage_unavailable"}`
			assertAPI(t, api(h, tc.method, igdbSettingsPath, tc.body, admin), 503, unavailable)
			path := filepath.Join(authDir, igdbSettingsFile)
			if data, err := os.ReadFile(path); err != nil || string(data) != tc.persisted {
				t.Fatal("expected injected failure after atomic publication")
			}
			inode, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if s.onlineClient() != oldClient {
				t.Error("unconfirmed write changed the live connection")
			}
			before := calls
			assertAPI(t, api(h, "GET", igdbSettingsPath, "", admin), 503, unavailable)
			assertAPI(t, api(h, "PUT", igdbSettingsPath, `{"clientId":"retry-client","clientSecret":"retry-fixture-secret"}`, admin), 503, unavailable)
			if s.onlineClient() != oldClient || calls != before {
				t.Fatal("unconfirmed retry changed the connection or contacted upstream")
			}
			accounts.syncDir = syncAccountDirectory
			assertAPI(t, api(h, "GET", igdbSettingsPath, "", admin), 200, tc.view)
			if now, err := os.Lstat(path); err != nil || !os.SameFile(inode, now) || calls != before {
				t.Fatal("durability recovery rewrote the record or contacted upstream")
			}
			if client := s.onlineClient(); client == oldClient || (client == nil) != (tc.method == "DELETE") {
				t.Fatal("verified pending settings were not applied to the live connection")
			}
		})
	}
}

func TestIGDBSettingsRejectsUnsafeStorage(t *testing.T) {
	for _, variant := range []string{"symlink", "mode", "corrupt", "missing"} {
		t.Run(variant, func(t *testing.T) {
			authDir := authFixture(t)
			t.Setenv("GAMES_IGDB_CLIENT_ID", "legacy-fixture-client")
			t.Setenv("GAMES_IGDB_CLIENT_SECRET", "legacy-fixture-secret")
			libraryDir := t.TempDir()
			path := filepath.Join(authDir, igdbSettingsFile)
			const savedRecord = `{"format":1,"clientId":"saved-client","clientSecret":"saved-fixture-secret"}`
			if err := os.WriteFile(path, []byte(savedRecord), 0600); err != nil {
				t.Fatal(err)
			}
			calls := 0
			transport := igdbIntegrationTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				return igdbSuccessfulProbe(r)
			})
			h := applicationWithIGDBTransport(libraryDir, transport)
			admin := loginAccount(t, h, "fixture-admin", adminPassword)
			assertAPI(t, api(h, "GET", igdbSettingsPath, "", admin), 200, `{"configured":true,"source":"saved"}`)
			target := filepath.Join(t.TempDir(), "settings-target.json")
			if err := os.WriteFile(target, []byte(savedRecord), 0600); err != nil {
				t.Fatal(err)
			}
			switch variant {
			case "symlink", "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if variant == "symlink" {
					if err := os.Symlink(target, path); err != nil {
						t.Fatal(err)
					}
				}
			case "mode":
				if err := os.Chmod(path, 0644); err != nil {
					t.Fatal(err)
				}
			case "corrupt":
				if err := os.WriteFile(path, []byte(`{"format":1}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			const unavailable = `{"error":"igdb_storage_unavailable"}`
			put := api(h, "PUT", igdbSettingsPath, `{"clientId":"new-client","clientSecret":"new-fixture-secret"}`, admin)
			get := api(h, "GET", igdbSettingsPath, "", admin)
			if calls != 0 {
				t.Errorf("unsafe settings triggered %d upstream requests", calls)
			}
			assertAPI(t, get, 503, unavailable)
			assertAPI(t, put, 503, unavailable)
			assertAPI(t, api(h, "DELETE", igdbSettingsPath, "", admin), 503, unavailable)
			if data, err := os.ReadFile(target); err != nil || string(data) != savedRecord {
				t.Fatal("unsafe settings file target was modified")
			}
			if variant != "missing" {
				h = applicationWithIGDBTransport(libraryDir, transport)
				admin = loginAccount(t, h, "fixture-admin", adminPassword)
				assertAPI(t, api(h, "GET", igdbSettingsPath, "", admin), 503, unavailable)
			}
		})
	}
}

func TestIGDBSettingsRechecksRecordAfterProviderProbe(t *testing.T) {
	authDir := authFixture(t)
	path := filepath.Join(authDir, igdbSettingsFile)
	const savedRecord = `{"format":1,"clientId":"saved-client","clientSecret":"saved-fixture-secret"}`
	if err := os.WriteFile(path, []byte(savedRecord), 0600); err != nil {
		t.Fatal(err)
	}
	h := applicationWithIGDBTransport(t.TempDir(), igdbIntegrationTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.igdb.com" {
			if err := os.Chmod(path, 0644); err != nil {
				t.Fatal(err)
			}
		}
		return igdbSuccessfulProbe(r)
	}))
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	assertAPI(t, api(h, "PUT", igdbSettingsPath, `{"clientId":"new-client","clientSecret":"new-fixture-secret"}`, admin), 503, `{"error":"igdb_storage_unavailable"}`)
	if data, err := os.ReadFile(path); err != nil || string(data) != savedRecord {
		t.Fatal("settings changed after storage became unsafe during verification")
	}
}
