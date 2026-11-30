package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGameDetailsExactCatalogMatchWithoutArtwork(t *testing.T) {
	authFixture(t)
	t.Setenv("GAMES_DISABLE_COVERS", "1")
	dir := t.TempDir()
	for _, name := range []string{"Field_Notes.nes", "Field_Notes.sfc", "FIELD_NOTES.gba", "Field Notes (USA).nes"} {
		writeGameDetailsFixture(t, dir, name, "")
	}
	path := writeGameDetailsFixture(t, t.TempDir(), "metadata.json", `[
		{"platform":"nes","title":"Field Notes","description":"A short field guide.","platforms":["NES","Famicom"],"releases":[{"label":"Japan","date":"1988-02-29"},{"label":"North America","date":"1989-03-17"}],"developer":"Fixture Studio"},
		{"platform":"snes","title":"Field Notes","developer":"Another fixture"},
		{"platform":"gba","title":"Field Notes","developer":"Do not match a different case"}
	]`)
	t.Setenv("GAMES_METADATA_FILE", path)
	h := application(dir)
	s := loginAccount(t, h, "fixture-admin", adminPassword)
	games := readGameDetailsCatalog(t, h, s)
	want := map[string]string{
		"nes/Field Notes":       `{"description":"A short field guide.","platforms":["NES","Famicom"],"releases":[{"label":"Japan","date":"1988-02-29"},{"label":"North America","date":"1989-03-17"}],"developer":"Fixture Studio"}`,
		"snes/Field Notes":      `{"developer":"Another fixture"}`,
		"gba/FIELD NOTES":       "{}",
		"nes/Field Notes (USA)": "{}",
	}
	if len(games) != len(want) {
		t.Fatalf("wrong fixture catalog: %+v", games)
	}
	for _, g := range games {
		t.Run(g.Platform+"/"+g.Title, func(t *testing.T) {
			r := api(h, http.MethodGet, "/game-details/"+g.ID, "", s)
			assertAPI(t, r, 200, want[g.Platform+"/"+g.Title])
			if r.Header().Get("Content-Type") != "application/json" || r.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("wrong metadata response headers: %v", r.Header())
			}
		})
	}
}

func TestGameDetailsRequireAnExplicitSessionBinding(t *testing.T) {
	authFixture(t)
	t.Setenv("GAMES_METADATA_FILE", "")
	dir := t.TempDir()
	writeGameDetailsFixture(t, dir, "One.nes", "")
	h := application(dir)
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	assertAPI(t, api(h, http.MethodPost, "/accounts", `{"username":"reader","password":"`+memberPassword+`","canUpload":false}`, admin), 201, "")
	reader := loginAccount(t, h, "reader", memberPassword)
	path := "/game-details/" + readGameDetailsCatalog(t, h, reader)[0].ID
	const authError = `{"error":"authentication_required"}`
	assertAPI(t, api(h, http.MethodGet, path, "", nil), 401, authError)
	assertAPI(t, accountRequest(h, http.MethodGet, "localhost", "/api/v1"+path, "", reader.Cookie, nil), 401, authError)
	assertAPI(t, accountRequest(h, http.MethodGet, "localhost", "/api/v1"+path, "", reader.Cookie, map[string]string{sessionHeader: admin.ID}), 401, authError)
	r := httptest.NewRequest(http.MethodGet, "http://localhost/api/v1"+path, nil)
	r.AddCookie(reader.Cookie)
	r.Header[sessionHeader] = []string{reader.ID, reader.ID}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	assertAPI(t, w, 401, authError)
	assertAPI(t, api(h, http.MethodGet, path, "", reader), 200, `{}`)
	w = api(h, http.MethodHead, path, "", reader)
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET" {
		t.Fatalf("unexpected HEAD response: %d %v", w.Code, w.Header())
	}
	assertAPI(t, api(h, http.MethodPost, "/auth/logout", "", reader), 204, "")
	assertAPI(t, api(h, http.MethodGet, path, "", reader), 401, authError)
}

func TestGameDetailsRevalidateSessionAfterCatalogBootstrap(t *testing.T) {
	authFixture(t)
	dir := t.TempDir()
	accounts, err := openAccountStore(os.Getenv("GAMES_AUTH_DIR"), dir, "")
	if err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	store := newGameMetadataStore("", func() ([]game, error) {
		close(started)
		<-release
		return []game{{ID: "known", Title: "Known", Platform: "snes"}}, nil
	})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) { accounts.login(w, r, "") })
	mux.HandleFunc("POST /api/v1/auth/logout", func(w http.ResponseWriter, r *http.Request) { accounts.logout(w, r, "") })
	mux.HandleFunc("GET /api/v1/game-details/{id}", func(w http.ResponseWriter, r *http.Request) { store.serve(w, r, accounts) })
	h := accounts.authGate(mux, "")
	session := loginAccount(t, h, "fixture-admin", adminPassword)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- api(h, http.MethodGet, "/game-details/known", "", session) }()
	<-started
	logout := api(h, http.MethodPost, "/auth/logout", "", session)
	close(release)
	assertAPI(t, logout, 204, "")
	assertAPI(t, <-done, 401, `{"error":"authentication_required"}`)
}

func TestInvalidGameMetadataDoesNotBreakTheLibrary(t *testing.T) {
	authFixture(t)
	dir := t.TempDir()
	writeGameDetailsFixture(t, dir, "One.nes", "")
	const identity = `"platform":"nes","title":"One"`
	for _, tc := range []struct{ name, input string }{
		{"syntax", `[`},
		{"not an array", `null`},
		{"trailing data", `[] {}`},
		{"unknown field", `[{` + identity + `,"path":"/private/One.nes"}]`},
		{"wrong case field", `[{"Platform":"nes","title":"One"}]`},
		{"duplicate member", `[{` + identity + `,"title":"Another"}]`},
		{"duplicate catalog key", `[{` + identity + `},{` + identity + `}]`},
		{"unknown catalog platform", `[{"platform":"Nes","title":"One"}]`},
		{"missing catalog title", `[{"platform":"nes"}]`},
		{"missing date", `[{` + identity + `,"releases":[{"label":"Japan"}]}]`},
		{"missing release label", `[{` + identity + `,"releases":[{"date":"1988-01-01"}]}]`},
		{"invalid calendar date", `[{` + identity + `,"releases":[{"label":"Japan","date":"1989-02-29"}]}]`},
		{"non-canonical date", `[{` + identity + `,"releases":[{"label":"Japan","date":"1988-2-9"}]}]`},
		{"null platform", `[{` + identity + `,"platforms":[null]}]`},
		{"null description", `[{` + identity + `,"description":null}]`},
		{"long description", `[{` + identity + `,"description":"` + strings.Repeat("a", 8193) + `"}]`},
		{"too many platforms", `[{` + identity + `,"platforms":[` + strings.Repeat(`"Platform",`, 32) + `"One more"]}]`},
		{"too many releases", `[{` + identity + `,"releases":[` + strings.Repeat(`{"label":"Japan","date":"1988-01-01"},`, 32) + `{"label":"One more","date":"1988-01-01"}]}]`},
		{"oversized file", `[]` + strings.Repeat(" ", 1<<20)},
		{"invalid utf-8", `[{` + identity + `,"developer":"` + "\xff" + `"}]`},
		{"missing file", ""},
		{"directory", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fileDir := t.TempDir()
			file := filepath.Join(fileDir, "metadata.json")
			switch tc.name {
			case "directory":
				file = fileDir
			case "missing file":
			default:
				writeGameDetailsFixture(t, fileDir, "metadata.json", tc.input)
			}
			t.Setenv("GAMES_METADATA_FILE", file)
			h := application(dir)
			s := loginAccount(t, h, "fixture-admin", adminPassword)
			games := readGameDetailsCatalog(t, h, s)
			if len(games) != 1 {
				t.Fatalf("bad metadata changed the library: %+v", games)
			}
			assertAPI(t, api(h, http.MethodGet, "/game-details/"+games[0].ID, "", s), 503, `{"error":"metadata_unavailable"}`)
		})
	}
}

func TestGameDetailsUseFullCatalogSnapshots(t *testing.T) {
	authFixture(t)
	t.Setenv("GAMES_DISABLE_COVERS", "1")
	dir := t.TempDir()
	t.Setenv("GAMES_UPLOAD_DIR", t.TempDir())
	rom := writeGameDetailsFixture(t, dir, "Loose.nes", "")
	t.Setenv("GAMES_METADATA_FILE", writeGameDetailsFixture(t, t.TempDir(), "metadata.json", `[
		{"platform":"nes","title":"Loose","developer":"Loose fixture"},
		{"platform":"gba","title":"Imported","developer":"Imported fixture"}
	]`))
	h := application(dir)
	s := loginAccount(t, h, "fixture-admin", adminPassword)
	const manifest = `{"games":[{"title":"Imported","platform":"gba","files":["rom.gba"]}]}`
	assertAPI(t, importRequest(t, withSession(h, s), manifest, "", "", "fixture payload"), 201, "")
	ids := map[string]string{}
	for _, g := range readGameDetailsCatalog(t, h, s) {
		ids[g.Title] = g.ID
	}
	if len(ids) != 2 || ids["Loose"] == "" || ids["Imported"] == "" {
		t.Fatalf("expected loose and imported fixture games, got %v", ids)
	}
	// A fresh server can verify known IDs without a prior catalog request.
	h = application(dir)
	s = loginAccount(t, h, "fixture-admin", adminPassword)
	for title, id := range ids {
		assertAPI(t, api(h, http.MethodGet, "/game-details/"+id, "", s), 200, `{"developer":"`+title+` fixture"}`)
	}
	if err := os.Remove(rom); err != nil {
		t.Fatal(err)
	}
	loosePath := "/game-details/" + ids["Loose"]
	assertAPI(t, api(h, http.MethodGet, "/library", "", s), 200, "")
	assertAPI(t, api(h, http.MethodGet, loosePath, "", s), 200, `{"developer":"Loose fixture"}`)
	if games := readGameDetailsCatalog(t, h, s); len(games) != 1 || games[0].ID != ids["Imported"] {
		t.Fatalf("expected refreshed catalog to only include the imported game: %+v", games)
	}
	assertAPI(t, api(h, http.MethodGet, loosePath, "", s), 404, `{"error":"game_not_found"}`)
	assertAPI(t, api(h, http.MethodGet, "/game-details/"+strings.Repeat("0", 64), "", s), 404, `{"error":"game_not_found"}`)
}

func TestGameDetailsRecoverWhenAFullCatalogBecomesAvailable(t *testing.T) {
	authFixture(t)
	t.Setenv("GAMES_METADATA_FILE", "")
	dir := filepath.Join(t.TempDir(), "library")
	h := application(dir)
	s := loginAccount(t, h, "fixture-admin", adminPassword)
	assertAPI(t, api(h, http.MethodGet, "/game-details/"+strings.Repeat("0", 64), "", s), 503, `{"error":"library_unavailable"}`)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writeGameDetailsFixture(t, dir, "Restored.nes", "")
	game := readGameDetailsCatalog(t, h, s)[0]
	assertAPI(t, api(h, http.MethodGet, "/game-details/"+game.ID, "", s), 200, `{}`)
}

func writeGameDetailsFixture(t *testing.T, dir, name, contents string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func readGameDetailsCatalog(t *testing.T, h http.Handler, s *fixtureSession) []game {
	t.Helper()
	r := api(h, http.MethodGet, "/library?include=nes", "", s)
	var result struct{ Games []game }
	if err := json.Unmarshal(r.Body.Bytes(), &result); r.Code != 200 || err != nil || result.Games == nil {
		t.Fatalf("invalid full catalog: %d %s (%v)", r.Code, r.Body, err)
	}
	return result.Games
}
