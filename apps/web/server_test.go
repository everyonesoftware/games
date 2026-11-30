package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLibrary(t *testing.T) {
	authFixture(t)
	dir := t.TempDir()
	h := asFixtureAdmin(t, application(dir))
	read := func() []map[string]string {
		t.Helper()
		r := request(h, "GET", "/api/v1/library", "localhost:8080")
		var result struct{ Games []map[string]string }
		if r.Code != 200 || r.Header().Get("Content-Type") != "application/json" || r.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(r.Body.Bytes(), &result) != nil || result.Games == nil {
			t.Fatalf("invalid library response: %d %q", r.Code, r.Body)
		}
		return result.Games
	}
	if games := read(); len(games) != 0 {
		t.Fatalf("new library has games: %v", games)
	}
	for _, name := range []string{"A_Lantern.SFC", "B Disc.chd", "C & Clover.gba", "B Disc.bin", "README.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("private fixture bytes"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "A_Lantern.SFC"), filepath.Join(dir, "D Link.sfc")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "E Directory.gba"), 0700); err != nil {
		t.Fatal(err)
	}
	got := read()
	if len(got) != 3 {
		t.Fatalf("wrong index: %v", got)
	}
	again := read()
	for i, title := range []string{"A Lantern", "B Disc", "C & Clover"} {
		g := got[i]
		if len(g) != 3 || g["title"] != title || g["platform"] != []string{"snes", "psx", "gba"}[i] || g["id"] == "" || strings.Contains(g["id"], title) || g["id"] != again[i]["id"] {
			t.Fatalf("wrong record %v", g)
		}
	}
}

func TestCatalogOutsideNativeBoundsFailsRatherThanTruncating(t *testing.T) {
	authFixture(t)
	dir := t.TempDir()
	for i := 0; i < 2001; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("game-%04d.sfc", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	r := request(asFixtureAdmin(t, application(dir)), "GET", "/api/v1/library", "localhost")
	if r.Code != 503 {
		t.Fatalf("expected 503 for an oversized catalog, got %d", r.Code)
	}
}

func TestLegacyCatalogIgnoresLooseNESWhenApplyingGameLimit(t *testing.T) {
	authFixture(t)
	dir := t.TempDir()
	for i := 0; i < maxGames; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("game-%04d.NES", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "Classic.sfc"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	h := asFixtureAdmin(t, application(dir))
	r := request(h, "GET", "/api/v1/library", "localhost")
	var library struct{ Games []game }
	if err := json.Unmarshal(r.Body.Bytes(), &library); r.Code != 200 || err != nil || len(library.Games) != 1 || library.Games[0].Platform != "snes" {
		t.Fatalf("legacy catalog should retain its SNES record: %d %s", r.Code, r.Body)
	}
	if r := request(h, "GET", "/api/v1/library?include=nes", "localhost"); r.Code != 503 || !strings.Contains(r.Body.String(), `"library_unavailable"`) {
		t.Fatalf("oversized NES-aware catalog should fail rather than truncate: %d %s", r.Code, r.Body)
	}
}

func TestCatalogNormalizesTitleForNativeClients(t *testing.T) {
	dir := t.TempDir()
	name := strings.Repeat("a", 241) + "\x01.sfc"
	if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
		t.Fatal(err)
	}
	games, err := catalog(dir, true)
	if err != nil || len(games) != 1 || games[0].Title != strings.Repeat("a", 240) {
		t.Fatalf("invalid catalog title: %#v, %v", games, err)
	}
}

func TestUnavailableLibraryIsNotEmpty(t *testing.T) {
	authFixture(t)
	h := asFixtureAdmin(t, application(filepath.Join(t.TempDir(), "missing")))
	r := request(h, "GET", "/api/v1/library", "127.0.0.1:8080")
	if r.Code != 503 || !strings.Contains(r.Body.String(), `"library_unavailable"`) || strings.Contains(r.Body.String(), "missing") {
		t.Fatalf("wrong error response: %d %s", r.Code, r.Body)
	}
}

func TestGamesGamepadFavicon(t *testing.T) {
	t.Setenv("GAMES_AUTH_DIR", "")
	t.Setenv("GAMES_ALLOWED_HOST", "")
	r := request(application(t.TempDir()), "GET", "/favicon.svg", "localhost")
	if r.Code != http.StatusOK || r.Header().Get("Content-Type") != "image/svg+xml" ||
		!strings.Contains(r.Body.String(), "Games — Gamepad") {
		t.Fatalf("expected the Games Gamepad SVG, got %d %q", r.Code, r.Body)
	}
}

func TestRoutesAndLocalHostBoundary(t *testing.T) {
	authFixture(t)
	h := asFixtureAdmin(t, application(t.TempDir()))
	for _, tc := range []struct {
		method, path, host string
		status             int
		body               string
	}{
		{"GET", "/api/v1/version", "127.0.0.1:8080", 200, `{"version":"0.1.0"}`},
		{"GET", "/healthz", "127.0.0.1:8080", 200, `{"status":"ok"}`},
		{"GET", "/", "[::1]:8080", 200, "<title>Games</title>"},
		{"GET", "/app.js", "localhost:8080", 200, "/api/v1/library"},
		{"GET", "/styles.css", "localhost:8080", 200, "color-scheme"},
		{"GET", "/some-secret.sfc", "localhost:8080", 404, ""},
		{"POST", "/api/v1/library", "localhost:8080", 405, ""},
		{"GET", "/api/v1/library", "private.evil.test:8080", 403, ""},
	} {
		t.Run(tc.method+tc.path+tc.host, func(t *testing.T) {
			r := request(h, tc.method, tc.path, tc.host)
			if r.Code != tc.status || !strings.Contains(r.Body.String(), tc.body) {
				t.Fatalf("got %d %q", r.Code, r.Body.String())
			}
			if r.Header().Get("X-Content-Type-Options") != "nosniff" || r.Header().Get("Content-Security-Policy") == "" || r.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatalf("wrong response headers: %v", r.Header())
			}
		})
	}
}

func TestConfiguredTailnetHost(t *testing.T) {
	authFixture(t)
	const hostname = "games.example-tailnet.ts.net"
	t.Setenv("GAMES_ALLOWED_HOST", hostname)
	h := asFixtureAdmin(t, application(t.TempDir()))
	for _, tc := range []struct {
		path, host, body string
		status           int
	}{
		{"/", hostname, "<title>Games</title>", 200},
		{"/api/v1/library", "GAMES.EXAMPLE-TAILNET.TS.NET:8443", `{"games":[]}`, 200},
		{"/healthz", "127.0.0.1:8080", `{"status":"ok"}`, 200},
		{"/api/v1/library", "other.example-tailnet.ts.net", "Local Games access only", 403},
		{"/", hostname + ".example.org", "Local Games access only", 403},
	} {
		t.Run(tc.path+tc.host, func(t *testing.T) {
			r := httptest.NewRequest("GET", tc.path, nil)
			r.Host = tc.host
			r.Header.Set("X-Forwarded-Host", hostname)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.body) {
				t.Fatalf("got %d %q, want %d containing %q", w.Code, w.Body, tc.status, tc.body)
			}
		})
	}
}

func TestTailnetHostRequiresExplicitConfiguration(t *testing.T) {
	t.Setenv("GAMES_AUTH_DIR", "")
	t.Setenv("GAMES_ALLOWED_HOST", "")
	r := request(application(t.TempDir()), "GET", "/", "games.example-tailnet.ts.net")
	if r.Code != 403 {
		t.Fatalf("got %d, want 403", r.Code)
	}
}

func request(h http.Handler, method, path, host string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.Host = host
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
