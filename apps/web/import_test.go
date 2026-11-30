package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const fixtureToken = "synthetic-upload-test-credential-001"

func importRequest(t *testing.T, app http.Handler, manifest, token, origin string, files ...string) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("manifest", manifest); err != nil {
		t.Fatal(err)
	}
	for _, content := range files {
		part, err := writer.CreateFormFile("file", "payload")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "http://localhost:8080/api/v1/imports", &body)
	r.Header.Set("Content-Type", writer.FormDataContentType())
	r.Header.Set("X-Games-Request", "1")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	return w
}

func TestUploadDirectoryConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, upload, legacy, want string
	}{
		{"new setting", "set", "", "upload"},
		{"legacy setting", "", "set", "legacy"},
		{"new setting wins", "set", "set", "upload"},
		{"blank falls back", "  ", "set", "legacy"},
		{"disabled by default", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			authFixture(t)
			loose, upload, legacy := t.TempDir(), t.TempDir(), t.TempDir()
			if tc.upload == "set" {
				tc.upload = " " + upload + " "
			}
			if tc.legacy == "set" {
				tc.legacy = legacy
			}
			t.Setenv("GAMES_UPLOAD_DIR", tc.upload)
			t.Setenv("GAMES_IMPORT_DIR", tc.legacy)
			h := asFixtureAdmin(t, application(loose))
			r := request(h, "GET", "/api/v1/imports", "localhost:8080")
			var capability struct{ Enabled bool }
			if err := json.Unmarshal(r.Body.Bytes(), &capability); r.Code != 200 || err != nil || capability.Enabled != (tc.want != "") {
				t.Fatalf("unexpected upload capability: %d %s", r.Code, r.Body)
			}
			manifest := `{"games":[{"title":"Upload Directory Test","platform":"snes","files":["one.sfc"]}]}`
			status := http.StatusCreated
			if tc.want == "" {
				status = http.StatusServiceUnavailable
			}
			assertAPI(t, importRequest(t, h, manifest, "", "", "test bytes"), status, "")
			for name, dir := range map[string]string{"upload": upload, "legacy": legacy} {
				entries, err := os.ReadDir(dir)
				if err != nil || (len(entries) != 0) != (name == tc.want) {
					t.Fatalf("unexpected contents of %s store: %v %v", name, entries, err)
				}
			}
		})
	}
}

func TestNESImportAndCatalogCompatibility(t *testing.T) {
	authFixture(t)
	loose := t.TempDir()
	t.Setenv("GAMES_IMPORT_DIR", t.TempDir())
	for _, name := range []string{"Existing.NES", "Classic.sfc"} {
		if err := os.WriteFile(filepath.Join(loose, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	h := asFixtureAdmin(t, application(loose))
	const manifest = `{"games":[{"title":"Uploaded NES","platform":"nes","files":["upload.nes"]}]}`
	if r := importRequest(t, h, manifest, "", "", "NES upload fixture"); r.Code != 201 {
		t.Fatalf("NES upload failed: %d %s", r.Code, r.Body)
	}
	if r := importRequest(t, h, strings.Replace(manifest, `"nes"`, `"snes"`, 1), "", "", "wrong platform fixture"); r.Code != 400 {
		t.Fatalf("NES extension accepted as SNES: %d %s", r.Code, r.Body)
	}
	fresh := asFixtureAdmin(t, application(loose))
	for _, check := range []struct {
		path string
		want map[string]string
	}{
		{"/api/v1/library", map[string]string{"Classic": "snes"}},
		{"/api/v1/library?include=nes", map[string]string{"Classic": "snes", "Existing": "nes", "Uploaded NES": "nes"}},
	} {
		r := request(fresh, "GET", check.path, "localhost:8080")
		var library struct{ Games []game }
		if err := json.Unmarshal(r.Body.Bytes(), &library); r.Code != 200 || err != nil || len(library.Games) != len(check.want) {
			t.Fatalf("%s: wrong catalog: %d %s", check.path, r.Code, r.Body)
		}
		for _, item := range library.Games {
			if check.want[item.Title] != item.Platform {
				t.Fatalf("%s: unexpected record: %v", check.path, item)
			}
			delete(check.want, item.Title)
		}
	}
}

func TestBulkImportSurvivesNewApplication(t *testing.T) {
	authFixture(t)
	loose, store := t.TempDir(), t.TempDir()
	t.Setenv("GAMES_IMPORT_DIR", store)
	if err := os.WriteFile(filepath.Join(loose, "Classic.sfc"), []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	m := `{"games":[{"title":"New <&> Game","platform":"gba","files":["new.bin"]},{"title":"Two Disc Set","platform":"psx","files":["disc1.chd","disc2.chd"]}]}`
	r := importRequest(t, asFixtureAdmin(t, application(loose)), m, "", "http://localhost:8080", "cartridge", "disc one", "disc two")
	if r.Code != 201 {
		t.Fatalf("expected committed import, got %d %s", r.Code, r.Body)
	}
	var receipt struct {
		Added   []game
		Skipped int
	}
	if err := json.Unmarshal(r.Body.Bytes(), &receipt); err != nil || len(receipt.Added) != 2 || receipt.Skipped != 0 {
		t.Fatalf("bad receipt: %s", r.Body)
	}
	fresh := asFixtureAdmin(t, application(loose))
	r = request(fresh, "GET", "/api/v1/library", "localhost:8080")
	var library struct{ Games []game }
	if err := json.Unmarshal(r.Body.Bytes(), &library); r.Code != 200 || err != nil || len(library.Games) != 3 {
		t.Fatalf("wrong readback: %d %s", r.Code, r.Body)
	}
	for _, g := range receipt.Added {
		found := false
		for _, item := range library.Games {
			found = found || item == g
		}
		if !found {
			t.Fatalf("missing %v in %v", g, library.Games)
		}
	}
	var payloads []string
	if err := filepath.WalkDir(store, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) == ".json" {
			return err
		}
		data, err := os.ReadFile(path)
		payloads = append(payloads, string(data))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(payloads) != 3 || !strings.Contains(strings.Join(payloads, "|"), "cartridge") || !strings.Contains(strings.Join(payloads, "|"), "disc two") {
		t.Fatalf("wrong stored bytes: %q", payloads)
	}
	if r := request(fresh, "GET", "/new.bin", "localhost:8080"); r.Code != 404 {
		t.Fatalf("game bytes exposed: %d", r.Code)
	}
	files, err := filepath.Glob(filepath.Join(store, "batch-*", "*.bin"))
	if err != nil || len(files) != 1 {
		t.Fatalf("expected one stored cartridge: %v %v", files, err)
	}
	if err := os.Remove(files[0]); err != nil {
		t.Fatal(err)
	}
	if r := request(fresh, "GET", "/api/v1/library", "localhost:8080"); r.Code != 503 {
		t.Fatalf("missing stored payload was indexed: %d %s", r.Code, r.Body)
	}
}

func TestBulkImportAuthorizationAndRejectedBatches(t *testing.T) {
	authFixture(t)
	loose, store := t.TempDir(), t.TempDir()
	m := `{"games":[{"title":"One","platform":"snes","files":["one.sfc"]}]}`
	t.Setenv("GAMES_IMPORT_DIR", "")
	if r := importRequest(t, asFixtureAdmin(t, application(loose)), m, "", "", "bytes"); r.Code != 503 {
		t.Fatalf("disabled route accepted request: %d", r.Code)
	}
	t.Setenv("GAMES_IMPORT_DIR", store)
	t.Setenv("GAMES_UPLOAD_TOKEN", fixtureToken)
	h := application(loose)
	admin := asFixtureAdmin(t, h)
	for _, tc := range []struct {
		name, token, origin, manifest string
		files                         []string
		status                        int
	}{
		{"missing bearer", "", "", m, []string{"bytes"}, 401},
		{"wrong bearer", "wrong", "", m, []string{"bytes"}, 401},
		{"obsolete bearer", fixtureToken, "", m, []string{"bytes"}, 401},
		{"foreign origin", fixtureToken, "https://outside.invalid", m, []string{"bytes"}, 403},
		{"missing file", fixtureToken, "", m, nil, 400},
		{"extra file", fixtureToken, "", m, []string{"bytes", "unexpected"}, 400},
		{"empty file", fixtureToken, "", m, []string{""}, 400},
		{"platform mismatch", fixtureToken, "", strings.Replace(m, "snes", "psx", 1), []string{"bytes"}, 400},
		{"invalid filename", fixtureToken, "", strings.Replace(m, "one.sfc", "../one.sfc", 1), []string{"bytes"}, 400},
		{"unknown manifest key", fixtureToken, "", strings.Replace(m, `"games":`, `"unknown":true,"games":`, 1), []string{"bytes"}, 400},
		{"too many files", fixtureToken, "", `{"games":[` + strings.Repeat(`{"title":"One","platform":"snes","files":["one.sfc"]},`, 32) + `{"title":"Two","platform":"snes","files":["two.sfc"]}]}`, nil, 413},
		{"oversized manifest", fixtureToken, "", strings.Repeat(" ", (64<<10)+1-len(m)) + m, nil, 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, bearer := admin, ""
			if tc.status == 401 {
				handler, bearer = h, tc.token
			}
			r := importRequest(t, handler, tc.manifest, bearer, tc.origin, tc.files...)
			if r.Code != tc.status {
				t.Fatalf("got %d %s; want %d", r.Code, r.Body, tc.status)
			}
			if entries, err := os.ReadDir(store); err != nil || len(entries) != 0 {
				t.Fatalf("rejected batch left files: %v %v", entries, err)
			}
		})
	}
}

func TestBulkImportAcceptsLargeBrowserManifest(t *testing.T) {
	authFixture(t)
	t.Setenv("GAMES_IMPORT_DIR", t.TempDir())
	input := struct {
		Games []proposedGame `json:"games"`
	}{}
	var files []string
	for i := range 32 {
		stem := strings.Repeat(`"`, 249) + strconv.Itoa(i)
		input.Games = append(input.Games, proposedGame{
			Title: stem[:240], Platform: "gba", Files: []string{stem + ".gba"},
		})
		files = append(files, stem)
	}
	manifest, err := json.Marshal(input)
	if err != nil || len(manifest) <= 32<<10 {
		t.Fatalf("expected valid manifest over 32 KiB: %d bytes, %v", len(manifest), err)
	}
	r := importRequest(t, asFixtureAdmin(t, application(t.TempDir())), string(manifest), "", "", files...)
	var receipt importReceipt
	if err := json.Unmarshal(r.Body.Bytes(), &receipt); r.Code != 201 || err != nil || len(receipt.Added) != len(files) || receipt.Skipped != 0 {
		t.Fatalf("browser-valid large manifest rejected: %d %s", r.Code, r.Body)
	}
}

func TestBulkImportSkipsContentAlreadyImported(t *testing.T) {
	authFixture(t)
	loose, store := t.TempDir(), t.TempDir()
	t.Setenv("GAMES_IMPORT_DIR", store)
	const first = `{"games":[{"title":"First title","platform":"gba","files":["first.gba"]}]}`
	const second = `{"games":[{"title":"Other title","platform":"gba","files":["other.gba"]},{"title":"New title","platform":"gba","files":["new.gba"]}]}`
	if r := importRequest(t, asFixtureAdmin(t, application(loose)), first, "", "", "same bytes"); r.Code != 201 {
		t.Fatalf("first import: %d %s", r.Code, r.Body)
	}
	r := importRequest(t, asFixtureAdmin(t, application(loose)), second, "", "", "same bytes", "different bytes")
	var receipt struct {
		Added   []game
		Skipped int
	}
	if err := json.Unmarshal(r.Body.Bytes(), &receipt); r.Code != 201 || err != nil || receipt.Skipped != 1 || len(receipt.Added) != 1 || receipt.Added[0].Title != "New title" {
		t.Fatalf("wrong receipt: %d %s", r.Code, r.Body)
	}
	r = importRequest(t, asFixtureAdmin(t, application(loose)), first, "", "", "same bytes")
	if r.Code != 200 || r.Body.String() != "{\"added\":[],\"skipped\":1}\n" {
		t.Fatalf("wrong retry: %d %s", r.Code, r.Body)
	}
}

func TestBulkImportThroughPrivateHTTPSProxy(t *testing.T) {
	authFixture(t)
	t.Setenv("GAMES_IMPORT_DIR", t.TempDir())
	t.Setenv("GAMES_ALLOWED_HOST", "games.private.example")
	h := asFixtureAdmin(t, application(t.TempDir()))
	manifest := `{"games":[{"title":"Proxy test","platform":"snes","files":["game.sfc"]}]}`
	for _, invalid := range []string{"https://wrong.private.example", "http://games.private.example", "https://games.private.example:8443"} {
		if r := importRequest(t, h, manifest, "", invalid, "fixture bytes"); r.Code != 403 {
			t.Fatalf("unexpected result for %s: %d %s", invalid, r.Code, r.Body)
		}
	}
	if r := importRequest(t, h, manifest, "", "https://games.private.example", "fixture bytes"); r.Code != 201 {
		t.Fatalf("private HTTPS proxy with loopback Host: %d %s", r.Code, r.Body)
	}
	preserved := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "games.private.example:8443"
		h.ServeHTTP(w, r)
	})
	if r := importRequest(t, preserved, manifest, "", "https://games.private.example:8443", "fixture bytes"); r.Code != 200 {
		t.Fatalf("private HTTPS proxy with preserved custom-port Host: %d %s", r.Code, r.Body)
	}
	t.Setenv("GAMES_ALLOWED_HOST", "")
	direct := asFixtureAdmin(t, application(t.TempDir()))
	forwarded := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Forwarded", "host=games.private.example;proto=https")
		r.Header.Set("X-Forwarded-Host", "games.private.example")
		r.Header.Set("X-Forwarded-Proto", "https")
		direct.ServeHTTP(w, r)
	})
	if r := importRequest(t, forwarded, manifest, "", "https://games.private.example", "fixture bytes"); r.Code != 403 {
		t.Fatalf("forwarded headers cannot replace explicit configuration: %d %s", r.Code, r.Body)
	}
}

func TestBulkImportRetryConfirmsDirectorySync(t *testing.T) {
	authFixture(t)
	failSync := true
	store := &importStore{dir: t.TempDir(), syncRoot: func(root *os.Root) error {
		if failSync {
			return errors.New("injected import directory sync failure")
		}
		return syncImportDir(root, ".")
	}}
	h := asFixtureAdmin(t, applicationWithImportStore(t.TempDir(), store))
	const manifest = `{"games":[{"title":"Retry test","platform":"gba","files":["game.gba"]}]}`
	post := func() *httptest.ResponseRecorder {
		return importRequest(t, h, manifest, "", "", "fixture bytes")
	}
	readGame := func() game {
		t.Helper()
		r := request(h, "GET", "/api/v1/library", "localhost:8080")
		var library struct{ Games []game }
		if err := json.Unmarshal(r.Body.Bytes(), &library); r.Code != 200 || err != nil || len(library.Games) != 1 || library.Games[0].Title != "Retry test" {
			t.Fatalf("expected exactly one renamed record: %d %s", r.Code, r.Body)
		}
		return library.Games[0]
	}
	if r := post(); r.Code != 503 || r.Body.String() != "{\"error\":\"upload_not_confirmed\"}\n" {
		t.Fatalf("initial sync failure: %d %s", r.Code, r.Body)
	}
	original := readGame()
	if r := post(); r.Code != 503 || r.Body.String() != "{\"error\":\"upload_not_confirmed\"}\n" {
		t.Fatalf("ongoing sync failure on duplicate retry: %d %s", r.Code, r.Body)
	}
	failSync = false
	if r := post(); r.Code != 200 || r.Body.String() != "{\"added\":[],\"skipped\":1}\n" {
		t.Fatalf("duplicate retry after sync recovery: %d %s", r.Code, r.Body)
	}
	if readGame() != original {
		t.Fatal("retry changed the renamed record")
	}
}
