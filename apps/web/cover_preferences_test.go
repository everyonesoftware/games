package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const preferencePath = "/cover-preferences"
const emptyCoverPreference = `{"selected":"automatic","urls":[],"revision":0}`

func preferenceFixture(t *testing.T) (http.Handler, string, string, *fixtureSession) {
	t.Helper()
	authFixture(t)
	t.Setenv("GAMES_DISABLE_COVERS", "")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Cover Fixture.nes"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	h := application(dir)
	session := loginAccount(t, h, "fixture-admin", adminPassword)
	catalog, err := catalog(dir, true)
	if err != nil || len(catalog) != 1 {
		t.Fatalf("expected one playable fixture: %v, %v", catalog, err)
	}
	return h, dir, preferencePath + "/" + catalog[0].ID, session
}

func TestCoverPreferencesPrivateCatalogReads(t *testing.T) {
	h, dir, item, session := preferenceFixture(t)
	assertAPI(t, api(h, "GET", preferencePath, "", session), 200, `{"games":{}}`)
	for _, path := range []string{preferencePath, item} {
		assertAPI(t, api(h, "GET", path, "", nil), 401, "")
		assertAPI(t, accountRequest(h, "GET", "localhost:8080", "/api/v1"+path, "", session.Cookie, nil), 401, "")
		assertAPI(t, api(h, "GET", path, "", &fixtureSession{session.Cookie, "wrong"}), 401, "")
	}
	assertAPI(t, api(h, "GET", item, "", session), 404, "")
	legacy := api(h, "GET", "/library", "", session)
	assertAPI(t, legacy, 200, `{"games":[]}`)
	if legacy.Header().Get("X-Games-Cover-Preferences") != "" || legacy.Header().Get("X-Games-Covers") != "" {
		t.Fatal("legacy catalog advertised a cover capability")
	}
	full := api(h, "GET", "/library?include=nes", "", session)
	assertAPI(t, full, 200, "")
	if full.Header().Get("X-Games-Cover-Preferences") != "1" || full.Header().Get("X-Games-Covers") != "1" {
		t.Fatal("missing cover capabilities on full catalog")
	}
	assertAPI(t, api(h, "GET", item, "", session), 200, emptyCoverPreference)
	assertAPI(t, api(h, "GET", preferencePath+"/not-a-game", "", session), 404, "")
	if err := os.Remove(filepath.Join(dir, "Cover Fixture.nes")); err != nil {
		t.Fatal(err)
	}
	assertAPI(t, api(h, "GET", "/library?include=nes", "", session), 200, `{"games":[]}`)
	assertAPI(t, api(h, "GET", item, "", session), 404, "")
}

func TestCoverPreferencesPersistAndIsolate(t *testing.T) {
	h, dir, item, admin := preferenceFixture(t)
	assertAPI(t, api(h, "POST", "/accounts", `{"username":"member","password":"`+memberPassword+`","canUpload":false}`, admin), 201, "")
	member := loginAccount(t, h, "member", memberPassword)
	assertAPI(t, api(h, "GET", "/library?include=nes", "", admin), 200, "")
	const write = `{"selected":"url:https://example.com/cover.png","urls":["https://example.com/cover.png"],"revision":0}`
	const saved = `{"selected":"url:https://example.com/cover.png","urls":["https://example.com/cover.png"],"revision":1}`
	assertAPI(t, api(h, "PUT", item, write, nil), 401, "")
	assertAPI(t, api(h, "PUT", item, write, &fixtureSession{member.Cookie, admin.ID}), 401, "")
	assertAPI(t, api(h, "PUT", preferencePath+"/unknown", write, member), 404, "")
	assertAPI(t, api(h, "PUT", item, write, member), 200, saved)
	assertAPI(t, api(h, "PUT", item, write, member), 409, `{"error":"cover_conflict"}`)
	assertAPI(t, api(h, "GET", item, "", member), 200, saved)
	assertAPI(t, api(h, "GET", item, "", admin), 200, emptyCoverPreference)
	assertAPI(t, api(h, "GET", preferencePath, "", admin), 200, `{"games":{}}`)
	const adminWrite = `{"selected":"suggestion:japan","urls":[],"revision":0}`
	const adminSaved = `{"selected":"suggestion:japan","urls":[],"revision":1}`
	assertAPI(t, api(h, "PUT", item, adminWrite, admin), 200, adminSaved)

	h = application(dir)
	assertAPI(t, api(h, "GET", preferencePath, "", member), 401, "")
	member = loginAccount(t, h, "member", memberPassword)
	admin = loginAccount(t, h, "fixture-admin", adminPassword)
	assertAPI(t, api(h, "GET", "/library?include=nes", "", member), 200, "")
	assertAPI(t, api(h, "GET", item, "", member), 200, saved)
	assertAPI(t, api(h, "GET", item, "", admin), 200, adminSaved)
	id, _ := json.Marshal(item[len(preferencePath)+1:])
	assertAPI(t, api(h, "GET", preferencePath, "", member), 200, `{"games":{`+string(id)+`:`+saved+`}}`)
	assertAPI(t, api(h, "PUT", item, write, member), 409, `{"error":"cover_conflict"}`)
	assertAPI(t, api(h, "PUT", item, `{"selected":"automatic","urls":[],"revision":1}`, member), 200, `{"selected":"automatic","urls":[],"revision":2}`)
}

func TestCoverPreferencesQuotaIsPerOwner(t *testing.T) {
	h, dir, _, admin := preferenceFixture(t)
	assertAPI(t, api(h, "POST", "/accounts", `{"username":"member","password":"`+memberPassword+`","canUpload":false}`, admin), 201, "")
	member := loginAccount(t, h, "member", memberPassword)
	for i := range 50 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("Quota %02d.nes", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	assertAPI(t, api(h, "GET", "/library?include=nes", "", admin), 200, "")
	assertAPI(t, api(h, "GET", preferencePath, "", admin), 200, `{"games":{}}`)
	if files, err := filepath.Glob(filepath.Join(os.Getenv("GAMES_AUTH_DIR"), "cover-preferences*.json")); err != nil || len(files) != 0 {
		t.Fatalf("read-only access created preference files: %v (%v)", files, err)
	}
	games, err := catalog(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	preference := defaultCoverPreference()
	for i := range maxCoverPreferenceURLs {
		// JSON escapes & to six bytes; reach the encoded quota with few real writes.
		preference.URLs = append(preference.URLs, fmt.Sprintf("https://example.com/%d?q=%s", i, strings.Repeat("&", 2000)))
	}
	body, err := json.Marshal(preference)
	if err != nil {
		t.Fatal(err)
	}
	for i, g := range games {
		item := preferencePath + "/" + g.ID
		r := api(h, "PUT", item, string(body), admin)
		if r.Code == http.StatusServiceUnavailable {
			if i == 0 {
				t.Fatal("quota rejected the first save")
			}
			assertAPI(t, r, 503, `{"error":"cover_unavailable"}`)
			r = api(h, "PUT", item, string(body), member)
			assertAPI(t, r, 200, "")
			if strings.TrimSpace(r.Body.String()) != strings.Replace(string(body), `"revision":0`, `"revision":1`, 1) {
				t.Fatal("member's first save did not return the requested preference at revision 1")
			}
			assertAPI(t, api(h, "GET", item, "", admin), 200, emptyCoverPreference)
			// Byte-limit recovery should also work when one saved game leaves the catalog.
			if err := os.Remove(filepath.Join(dir, games[0].Title+".nes")); err != nil {
				t.Fatal(err)
			}
			assertAPI(t, api(h, "GET", "/library?include=nes", "", admin), 200, "")
			assertAPI(t, api(h, "PUT", item, string(body), admin), 200, "")
			return
		}
		assertAPI(t, r, 200, "")
	}
	t.Fatal("owner never reached the encoded preference quota")
}

func TestCoverPreferencesReclaimGameLimitWithoutReusingRevisions(t *testing.T) {
	h, dir, oldItem, admin := preferenceFixture(t)
	oldPath := filepath.Join(dir, "Cover Fixture.nes")
	oldID := strings.TrimPrefix(oldItem, preferencePath+"/")
	for i := 1; i < maxGames; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("Retained %04d.nes", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	games, err := catalog(dir, true)
	if err != nil || len(games) != maxGames {
		t.Fatalf("expected full game-limit fixture: count=%d, err=%v", len(games), err)
	}
	state := coverPreferencesData{Format: coverPreferencesFormat, Owner: "fixture-admin", LastRevision: maxGames, Games: make(map[string]coverPreference)}
	for i, g := range games {
		pref := defaultCoverPreference()
		pref.Revision = uint64(i + 1)
		state.Games[g.ID] = pref
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("GAMES_AUTH_DIR"), coverPreferencesFilename(state.Owner)), data, 0600); err != nil {
		t.Fatal(err)
	}
	assertAPI(t, api(h, "GET", "/library?include=nes", "", admin), 200, "")
	stale := fmt.Sprintf(`{"selected":"suggestion:japan","urls":[],"revision":%d}`, state.Games[oldID].Revision)
	retainedItem := preferencePath + "/" + games[1].ID
	write := func(revision uint64) string {
		return fmt.Sprintf(`{"selected":"automatic","urls":[],"revision":%d}`, revision)
	}
	retainedRevision := state.Games[games[1].ID].Revision
	assertAPI(t, api(h, "GET", retainedItem, "", admin), 200, write(retainedRevision))
	spare := games[2]

	newPath := filepath.Join(dir, "New Fixture.nes")
	if err := os.WriteFile(newPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	// An invalid over-limit catalog is not published or treated as empty.
	assertAPI(t, api(h, "GET", "/library?include=nes", "", admin), 503, `{"error":"library_unavailable"}`)
	assertAPI(t, api(h, "GET", oldItem, "", admin), 200, `{"selected":"automatic","urls":[],"revision":1}`)
	if err := os.Remove(oldPath); err != nil {
		t.Fatal(err)
	}
	sparePath := filepath.Join(dir, spare.Title+".nes")
	if err := os.Remove(sparePath); err != nil {
		t.Fatal(err)
	}
	assertAPI(t, api(h, "GET", "/library?include=nes", "", admin), 200, "")
	// Neither a refresh, a read, nor a save that fits should erase an absent game.
	assertAPI(t, api(h, "GET", oldItem, "", admin), 404, "")
	assertAPI(t, api(h, "PUT", retainedItem, write(retainedRevision), admin), 200, write(maxGames+1))
	all := api(h, "GET", preferencePath, "", admin)
	assertAPI(t, all, 200, "")
	if !strings.Contains(all.Body.String(), `"`+oldID+`":`) {
		t.Fatal("temporarily absent preference was erased before quota pressure")
	}
	games, err = catalog(dir, true)
	if err != nil || len(games) != maxGames-1 || games[0].Title != "New Fixture" {
		t.Fatalf("new game not found in the full fixture: count=%d, err=%v", len(games), err)
	}
	newItem := preferencePath + "/" + games[0].ID
	assertAPI(t, api(h, "PUT", newItem, emptyCoverPreference, admin), 200, write(maxGames+2))
	assertAPI(t, api(h, "GET", retainedItem, "", admin), 200, write(maxGames+1))
	all = api(h, "GET", preferencePath, "", admin)
	assertAPI(t, all, 200, "")
	if strings.Contains(all.Body.String(), `"`+oldID+`":`) || !strings.Contains(all.Body.String(), `"`+spare.ID+`":`) {
		t.Fatal("quota pressure should remove only the oldest absent record needed to fit")
	}

	if err := os.Remove(newPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sparePath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	h = application(dir)
	admin = loginAccount(t, h, "fixture-admin", adminPassword)
	assertAPI(t, api(h, "GET", "/library?include=nes", "", admin), 200, "")
	assertAPI(t, api(h, "GET", oldItem, "", admin), 200, emptyCoverPreference)
	assertAPI(t, api(h, "PUT", oldItem, stale, admin), 409, `{"error":"cover_conflict"}`)
	assertAPI(t, api(h, "PUT", oldItem, emptyCoverPreference, admin), 200, write(maxGames+3))
	assertAPI(t, api(h, "PUT", oldItem, stale, admin), 409, `{"error":"cover_conflict"}`)
	assertAPI(t, api(h, "GET", oldItem, "", admin), 200, write(maxGames+3))
}

func TestCoverPreferencesFailedSyncIsScopedToPublishingOwner(t *testing.T) {
	h, dir, item, admin := preferenceFixture(t)
	assertAPI(t, api(h, "POST", "/accounts", `{"username":"member","password":"`+memberPassword+`","canUpload":false}`, admin), 201, "")
	authDir := os.Getenv("GAMES_AUTH_DIR")
	accounts, err := openAccountStore(authDir, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	covers := newCoverStore()
	covers.setCatalog([]game{{ID: strings.TrimPrefix(item, preferencePath+"/")}})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) { accounts.login(w, r, "") })
	(&coverPreferenceStore{accounts: accounts, covers: covers}).routes(mux)
	h = accounts.authGate(mux, "")
	admin = loginAccount(t, h, "fixture-admin", adminPassword)
	member := loginAccount(t, h, "member", memberPassword)
	accounts.syncDir = func(*os.Root) error { return errors.New("injected directory sync failure") }
	assertAPI(t, api(h, "PUT", item, emptyCoverPreference, admin), 503, `{"error":"cover_unavailable"}`)
	files, err := filepath.Glob(filepath.Join(authDir, "cover-preferences*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("expected published file despite sync failure: %v (%v)", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil || !strings.Contains(string(data), `"revision":1`) {
		t.Fatalf("published revision missing: %s (%v)", data, err)
	}
	assertAPI(t, api(h, "GET", item, "", member), 200, emptyCoverPreference)
	assertAPI(t, api(h, "GET", item, "", admin), 503, `{"error":"cover_unavailable"}`)
	accounts.syncDir = syncAccountDirectory
	assertAPI(t, api(h, "GET", item, "", admin), 200, `{"selected":"automatic","urls":[],"revision":1}`)
}

func TestCoverPreferencesRejectMalformedWrites(t *testing.T) {
	h, _, item, session := preferenceFixture(t)
	assertAPI(t, api(h, "GET", "/library?include=nes", "", session), 200, "")
	for _, body := range []string{
		`null`, `{}`, `{"selected":"automatic","urls":[]}`,
		`{"selected":"automatic","urls":[],"revision":null}`,
		`{"selected":"automatic","urls":[],"revision":1.2}`,
		`{"selected":"automatic","urls":[],"revision":-1}`,
		`{"selected":"automatic","urls":[],"revision":9007199254740992}`,
		`{"selected":"automatic","urls":[],"revision":0,"Revision":1}`,
		`{"selected":"automatic","urls":[],"revision":0,"owner":"other"}`,
		`{"selected":"automatic","urls":[],"revision":0} {}`,
		`{"selected":"automatic","urls":null,"revision":0}`,
		`{"selected":"automatic","urls":["https://example.com/a","https://example.com/a"],"revision":0}`,
		`{"selected":"suggestion:unknown","urls":[],"revision":0}`,
		`{"selected":"url:https://example.com/a","urls":["https://example.com/A"],"revision":0}`,
		strings.Repeat(" ", 130<<10) + `{"selected":"automatic","urls":[],"revision":0}`,
	} {
		assertAPI(t, api(h, "PUT", item, body, session), 400, `{"error":"invalid_request"}`)
	}
	for _, link := range []string{"//example.com/a", "http://example.com/a", "https:///a", "https://a@example.com/a", " https://example.com/a", "https://example.com/a b", "https://example.com\\a", "https://example.com:65536/a", "https://example.com/a?q=%xy", "https://example.com/" + strings.Repeat("a", 2048)} {
		body, _ := json.Marshal(map[string]any{"selected": "automatic", "urls": []string{link}, "revision": 0})
		assertAPI(t, api(h, "PUT", item, string(body), session), 400, `{"error":"invalid_request"}`)
	}
	assertAPI(t, api(h, "PUT", item, `{"selected":"automatic","urls":["https://example.com/1","https://example.com/2","https://example.com/3","https://example.com/4","https://example.com/5","https://example.com/6","https://example.com/7","https://example.com/8","https://example.com/9"],"revision":0}`, session), 400, `{"error":"invalid_request"}`)
	assertAPI(t, api(h, "GET", item, "", session), 200, emptyCoverPreference)
}

func TestCoverPreferencesCorruptStoreIsNotOverwritten(t *testing.T) {
	h, dir, item, session := preferenceFixture(t)
	assertAPI(t, api(h, "GET", "/library?include=nes", "", session), 200, "")
	assertAPI(t, api(h, "PUT", item, emptyCoverPreference, session), 200, "")
	path := filepath.Join(os.Getenv("GAMES_AUTH_DIR"), coverPreferencesFilename("fixture-admin"))
	const damaged = `{"format":1,"owner":"fixture-admin","lastRevision":1,"games":{},"games":{}}`
	if err := os.WriteFile(path, []byte(damaged), 0600); err != nil {
		t.Fatal(err)
	}
	h = application(dir)
	session = loginAccount(t, h, "fixture-admin", adminPassword)
	assertAPI(t, api(h, "GET", "/library?include=nes", "", session), 200, "")
	assertAPI(t, api(h, "GET", preferencePath, "", session), 503, `{"error":"cover_unavailable"}`)
	assertAPI(t, api(h, "GET", item, "", session), 503, `{"error":"cover_unavailable"}`)
	assertAPI(t, api(h, "PUT", item, emptyCoverPreference, session), 503, `{"error":"cover_unavailable"}`)
	data, err := os.ReadFile(path)
	if err != nil || string(data) != damaged {
		t.Fatalf("corrupt store was overwritten: %q (%v)", data, err)
	}
}

func TestCoverPreferencesDisabledRoutes(t *testing.T) {
	_, dir, item, _ := preferenceFixture(t)
	t.Setenv("GAMES_DISABLE_COVERS", "1")
	h := application(dir)
	session := loginAccount(t, h, "fixture-admin", adminPassword)
	full := api(h, "GET", "/library?include=nes", "", session)
	assertAPI(t, full, 200, "")
	if full.Header().Get("X-Games-Cover-Preferences") != "" || full.Header().Get("X-Games-Covers") != "" {
		t.Fatal("disabled catalog advertised covers")
	}
	assertAPI(t, api(h, "GET", preferencePath, "", session), 404, "")
	assertAPI(t, api(h, "GET", item, "", session), 404, "")
	assertAPI(t, api(h, "PUT", item, emptyCoverPreference, session), 404, "")
}

func TestCoverPickerServedWithImageOnlyCSPAllowance(t *testing.T) {
	// No account is needed to download a static module.
	emptyAuthFixture(t)
	h := application(t.TempDir())
	r := accountRequest(h, "GET", "localhost:8080", "/cover-picker.js", "", nil, nil)
	assertAPI(t, r, 200, "")
	if r.Header().Get("Content-Type") != "text/javascript; charset=utf-8" || r.Body.Len() == 0 {
		t.Fatal("picker module was not served as JavaScript")
	}
	const want = "default-src 'self'; img-src 'self' blob: https:; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
	if got := r.Header().Get("Content-Security-Policy"); got != want {
		t.Fatalf("got CSP %q, want %q", got, want)
	}
}
