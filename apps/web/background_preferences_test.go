package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestBackgroundPreferencesPersistIndependently(t *testing.T) {
	authDir := authFixture(t)
	dir := t.TempDir()
	for _, name := range []string{"First.nes", "Second.nes"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	games, err := catalog(dir, true)
	if err != nil || len(games) != 2 {
		t.Fatalf("fixture catalog: %v (%v)", games, err)
	}
	store := newCoverStore()
	png := coverPNGFixture(t, 1)
	providerCalls := 0
	store.client.Transport = coverTransport(func(r *http.Request) (*http.Response, error) {
		const want = "https://raw.githubusercontent.com/libretro-thumbnails/Nintendo_-_Nintendo_Entertainment_System/master/Named_Snaps/First.png"
		if r.URL.String() != want {
			t.Fatalf("unexpected provider URL: %s", r.URL)
		}
		providerCalls++
		w := httptest.NewRecorder()
		_, _ = w.Write(png)
		return w.Result(), nil
	})
	h := applicationWithStores(dir, &importStore{}, store)
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	assertAPI(t, api(h, "POST", "/accounts", `{"username":"member","password":"`+memberPassword+`","canUpload":false}`, admin), 201, "")
	member := loginAccount(t, h, "member", memberPassword)
	item := "/background-preferences/" + games[0].ID
	coverItem := "/cover-preferences/" + games[0].ID
	secondItem := "/background-preferences/" + games[1].ID
	assertAPI(t, api(h, "GET", item, "", admin), 404, `{"error":"cover_not_found"}`)
	legacy := api(h, "GET", "/library", "", admin)
	assertAPI(t, legacy, 200, "")
	if legacy.Header().Get("X-Games-Background-Preferences") != "" {
		t.Fatal("legacy catalog advertised background preferences")
	}
	full := api(h, "GET", "/library?include=nes", "", admin)
	assertAPI(t, full, 200, "")
	if full.Header().Get("X-Games-Background-Preferences") != "1" {
		t.Fatal("full catalog did not advertise background preferences")
	}
	assertAPI(t, api(h, "GET", item, "", nil), 401, "")
	assertAPI(t, accountRequest(h, "GET", "localhost:8080", "/api/v1"+item, "", admin.Cookie, nil), 401, "")
	assertAPI(t, api(h, "PUT", item, emptyCoverPreference, &fixtureSession{member.Cookie, admin.ID}), 401, "")
	assertAPI(t, api(h, "GET", "/background-preferences", "", admin), 404, "")
	assertAPI(t, api(h, "PUT", item, `{"selected":"automatic","urls":[]}`, admin), 400, `{"error":"invalid_request"}`)
	assertAPI(t, api(h, "PUT", item, `{"selected":"url:https://example.com/unlisted.png","urls":[],"revision":0}`, admin), 400, `{"error":"invalid_request"}`)
	checkRead := func(path string, who *fixtureSession, body, revision string) {
		t.Helper()
		r := api(h, "GET", path, "", who)
		assertAPI(t, r, 200, body)
		if got := r.Header().Get("X-Games-Cover-Revision"); got != revision {
			t.Fatalf("%s snapshot revision: got %q, want %q", path, got, revision)
		}
	}
	checkRead(item, admin, emptyCoverPreference, "0")
	const coverWrite = `{"selected":"suggestion:europe","urls":[],"revision":0}`
	const coverSaved = `{"selected":"suggestion:europe","urls":[],"revision":1}`
	assertAPI(t, api(h, "PUT", coverItem, coverWrite, admin), 200, coverSaved)
	checkRead(item, admin, emptyCoverPreference, "0")
	const snapWrite = `{"selected":"url:https://example.com/snap.png","urls":["https://example.com/snap.png"],"revision":0}`
	const snapSaved = `{"selected":"url:https://example.com/snap.png","urls":["https://example.com/snap.png"],"revision":1}`
	write := api(h, "PUT", item, snapWrite, admin)
	assertAPI(t, write, 200, snapSaved)
	if write.Header().Get("X-Games-Cover-Revision") != "" {
		t.Fatal("PUT unexpectedly returned a snapshot revision header")
	}
	assertAPI(t, api(h, "PUT", item, snapWrite, admin), 409, `{"error":"cover_conflict"}`)
	checkRead(item, member, emptyCoverPreference, "0")
	checkRead(secondItem, admin, emptyCoverPreference, "1")
	assertAPI(t, api(h, "PUT", secondItem, emptyCoverPreference, admin), 200, `{"selected":"automatic","urls":[],"revision":2}`)
	checkRead(coverItem, admin, coverSaved, "1")
	checkRead(item, admin, snapSaved, "2")
	if providerCalls != 0 {
		t.Fatal("editing preferences contacted the artwork provider")
	}
	image := api(h, "GET", "/backgrounds/"+games[0].ID, "", admin)
	if image.Code != 200 || !bytes.Equal(image.Body.Bytes(), png) || providerCalls != 1 {
		t.Fatalf("automatic image did not come directly from the fixed provider: %d", image.Code)
	}
	for _, glob := range []string{"cover-preferences-*.json", "background-preferences-*.json"} {
		files, err := filepath.Glob(filepath.Join(authDir, glob))
		if err != nil || len(files) != 1 {
			t.Fatalf("expected distinct owner file (%s): %v (%v)", glob, files, err)
		}
	}
	h = applicationWithStores(dir, &importStore{}, newCoverStore())
	admin = loginAccount(t, h, "fixture-admin", adminPassword)
	member = loginAccount(t, h, "member", memberPassword)
	assertAPI(t, api(h, "GET", "/library?include=nes", "", admin), 200, "")
	checkRead(item, admin, snapSaved, "2")
	checkRead(item, member, emptyCoverPreference, "0")
	checkRead(coverItem, admin, coverSaved, "1")

	t.Setenv("GAMES_DISABLE_COVERS", "1")
	h = application(dir)
	admin = loginAccount(t, h, "fixture-admin", adminPassword)
	disabled := api(h, "GET", "/library?include=nes", "", admin)
	assertAPI(t, disabled, 200, "")
	for _, capability := range []string{"X-Games-Backgrounds", "X-Games-Background-Preferences"} {
		if disabled.Header().Get(capability) != "" {
			t.Fatalf("disabled library advertised %s", capability)
		}
	}
	assertAPI(t, api(h, "GET", item, "", admin), 404, "")
	assertAPI(t, api(h, "PUT", item, snapWrite, admin), 404, "")
	assertAPI(t, api(h, "GET", "/backgrounds/"+games[0].ID, "", admin), 404, "")
	assertAPI(t, api(h, "GET", "/backgrounds/"+games[0].ID+"/options", "", admin), 404, "")
}
