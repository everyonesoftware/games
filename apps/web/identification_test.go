package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIdentifyGameUsingConfiguredMetadata(t *testing.T) {
	authFixture(t)
	library := t.TempDir()
	for _, name := range []string{"Moon Harbor.sfc", "Pocket Trail (Rev 1).gba", "Unknown.sfc"} {
		if err := os.WriteFile(filepath.Join(library, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GAMES_METADATA_FILE", writeGameDetailsFixture(t, t.TempDir(), "metadata.json", `[
		{"id":"harbor-na","title":"Moon Harbor","platform":"snes","description":"North American edition","releases":[{"label":"SNES · North America","date":"1996-02-16"}]},
		{"id":"harbor-jp","title":"Moon Harbor","platform":"snes","description":"Japanese edition","releases":[{"label":"SNES · Japan","date":"1995-09-22"}]},
		{"id":"harbor-gba","title":"Moon Harbor","platform":"gba","description":"Wrong platform"},
		{"id":"pocket","title":"Pocket Trail","platform":"gba","description":"Automatic match"}
	]`))
	h := application(library)
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	games := readGameDetailsCatalog(t, h, admin)
	ids := map[string]string{}
	for _, game := range games {
		ids[game.Title] = game.ID
	}
	path := "/game-details/" + ids["Moon Harbor"]
	if ids["Moon Harbor"] == "" || ids["Pocket Trail (Rev 1)"] == "" {
		t.Fatalf("unexpected catalog: %+v", games)
	}
	assertAPI(t, api(h, "GET", path, "", admin), 200, `{}`)
	automatic := api(h, "GET", "/game-details/"+ids["Pocket Trail (Rev 1)"], "", admin)
	assertAPI(t, automatic, 200, "")
	if !strings.Contains(automatic.Body.String(), "Automatic match") {
		t.Fatal(automatic.Body.String())
	}
	assertAPI(t, api(h, "GET", path+"/matches?q=Moon+Japan", "", nil), 401, "")
	results := api(h, "GET", path+"/matches?q=Moon+Japan", "", admin)
	assertAPI(t, results, 200, "")
	var data struct{ Matches []struct{ ID, Title string } }
	if err := json.Unmarshal(results.Body.Bytes(), &data); err != nil || len(data.Matches) != 1 || data.Matches[0].ID != "harbor-jp" {
		t.Fatalf("unexpected matches: %s", results.Body.String())
	}
	assertAPI(t, api(h, "PUT", path, `{"matchId":"harbor-gba"}`, admin), 400, `{"error":"invalid_match"}`)
	assertAPI(t, api(h, "POST", "/accounts", `{"username":"reader","password":"`+memberPassword+`","canUpload":false}`, admin), 201, "")
	reader := loginAccount(t, h, "reader", memberPassword)
	assertAPI(t, api(h, "PUT", path, `{"matchId":"harbor-jp"}`, reader), 403, "")
	assertAPI(t, api(h, "PUT", path, `{"matchId":"harbor-jp"}`, admin), 200, "")
	check := func(h http.Handler, s *fixtureSession) {
		t.Helper()
		r := api(h, http.MethodGet, path, "", s)
		assertAPI(t, r, 200, "")
		if !strings.Contains(r.Body.String(), "Japanese edition") || !strings.Contains(r.Body.String(), `"matchedTitle":"Moon Harbor"`) {
			t.Fatal(r.Body.String())
		}
	}
	check(h, reader)
	h = application(library)
	check(h, loginAccount(t, h, "fixture-admin", adminPassword))
}

func TestIdentifyDuringImport(t *testing.T) {
	authFixture(t)
	loose, uploads := t.TempDir(), t.TempDir()
	t.Setenv("GAMES_UPLOAD_DIR", uploads)
	t.Setenv("GAMES_METADATA_FILE", writeGameDetailsFixture(t, t.TempDir(), "metadata.json", `[
		{"id":"jp","title":"Moon Harbor","platform":"snes","developer":"Japanese release"},
		{"id":"na","title":"Moon Harbor","platform":"snes","developer":"American release"},
		{"id":"trail","title":"Pocket Trail","platform":"gba","developer":"Automatic release"},
		{"id":"rev-1","title":"Harbor Racers (Rev 1)","platform":"gba","developer":"Revision one"}
	]`))
	h := application(loose)
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	preview := api(h, "GET", "/game-matches?platform=gba&title=Pocket+Trail", "", admin)
	assertAPI(t, preview, 200, "")
	if !strings.Contains(preview.Body.String(), `"current":"trail"`) {
		t.Fatal(preview.Body.String())
	}
	assertAPI(t, api(h, "GET", "/game-matches?platform=gba&title=Harbor+Racers+%28Rev+2%29", "", admin), 200, `{"current":"","matches":[],"more":false}`)
	uploader := asFixtureAdmin(t, h)
	assertAPI(t, importRequest(t, uploader, `{"games":[{"title":"Moon Harbor","platform":"snes","matchId":"trail","files":["one.sfc"]}]}`, "", "", "harbor bytes"), 400, `{"error":"invalid_match"}`)
	assertAPI(t, importRequest(t, uploader, `{"games":[{"title":"Moon Harbor","platform":"snes","matchId":"jp","files":["one.sfc"]},{"title":"Pocket Trail","platform":"gba","files":["two.gba"]}]}`, "", "", "harbor bytes", "trail bytes"), 201, "")
	h = application(loose)
	admin = loginAccount(t, h, "fixture-admin", adminPassword)
	games := readGameDetailsCatalog(t, h, admin)
	if len(games) != 2 {
		t.Fatalf("wrong library: %+v", games)
	}
	for _, game := range games {
		r := api(h, "GET", "/game-details/"+game.ID, "", admin)
		assertAPI(t, r, 200, "")
		if game.Platform == "gba" && !strings.Contains(r.Body.String(), "Automatic release") || game.Platform == "snes" && !strings.Contains(r.Body.String(), "Japanese release") {
			t.Fatal(r.Body.String())
		}
	}
}

func TestIdentifyDoesNotConfirmAnUnsyncedMatch(t *testing.T) {
	authDir := authFixture(t)
	accounts, err := openAccountStore(authDir, t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	path := writeGameDetailsFixture(t, t.TempDir(), "metadata.json", `[
		{"id":"old","title":"Harbor","platform":"snes"},
		{"id":"new","title":"Harbor Japan","platform":"snes"}
	]`)
	item := game{ID: strings.Repeat("b", 64), Title: "Harbor", Platform: "snes"}
	metadata := newGameMetadataStore(path, func() ([]game, error) { return []game{item}, nil })
	metadata.loadMatches(accounts)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) { accounts.login(w, r, "") })
	mux.HandleFunc("/api/v1/game-details/{id}", func(w http.ResponseWriter, r *http.Request) { metadata.serve(w, r, accounts) })
	h := accounts.authGate(mux, "")
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	detail := "/game-details/" + item.ID
	blocked := filepath.Join(authDir, matchFile)
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	assertAPI(t, api(h, "PUT", detail, `{"matchId":"new"}`, admin), 503, `{"error":"match_storage_unavailable"}`)
	if id := api(h, "GET", detail+"?match=1", "", admin).Header().Get("X-Games-Match-Id"); id != "old" {
		t.Fatalf("failed replace changed the match: %s", id)
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	accounts.syncDir = func(*os.Root) error { return errors.New("injected sync failure after rename") }
	assertAPI(t, api(h, "PUT", detail, `{"matchId":"new"}`, admin), 503, `{"error":"match_storage_unavailable"}`)
	data, err := os.ReadFile(filepath.Join(authDir, matchFile))
	if err != nil || !strings.Contains(string(data), `"new"`) {
		t.Fatalf("write did not reach rename: %s %v", data, err)
	}
	if id := api(h, "GET", detail+"?match=1", "", admin).Header().Get("X-Games-Match-Id"); id != "old" {
		t.Fatalf("unsynced match exposed: %s", id)
	}
	accounts.syncDir = syncAccountDirectory
	assertAPI(t, api(h, "PUT", detail, `{"matchId":"new","operation":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`, admin), 200, "")
	if id := api(h, "GET", detail+"?match=1", "", admin).Header().Get("X-Games-Match-Id"); id != "new" {
		t.Fatalf("confirmed match missing: %s", id)
	}
	accounts.syncDir = func(*os.Root) error { return errors.New("injected sync failure after rename") }
	assertAPI(t, api(h, "PUT", detail, `{"matchId":"new","operation":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}`, admin), 503, "")
	if operation := api(h, "GET", detail+"?match=1", "", admin).Header().Get("X-Games-Match-Operation"); operation != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("readback must confirm the earlier same-ID write only; got %q", operation)
	}
}
