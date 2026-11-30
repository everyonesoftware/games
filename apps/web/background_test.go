package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackgroundImageUsesSeparateBoundedProviderCache(t *testing.T) {
	authFixture(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Fixture (Europe).nes"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	games, err := catalog(dir, true)
	if err != nil || len(games) != 1 {
		t.Fatalf("fixture catalog: %v (%v)", games, err)
	}
	box, snap, japan := coverPNGFixture(t, 1), coverPNGFixture(t, 2), coverPNGFixture(t, 3)
	store := newCoverStore()
	requests := make(map[string]int)
	store.client.Transport = coverTransport(func(r *http.Request) (*http.Response, error) {
		const base = "/libretro-thumbnails/Nintendo_-_Nintendo_Entertainment_System/master/"
		if r.Method != "GET" || r.URL.Scheme != "https" || r.URL.Host != "raw.githubusercontent.com" || !strings.HasPrefix(r.URL.Path, base) || len(r.Header) != 0 {
			t.Fatalf("unexpected provider request: %s %s", r.Method, r.URL)
		}
		name := strings.TrimPrefix(r.URL.Path, base)
		requests[name]++
		w := httptest.NewRecorder()
		switch name {
		case "Named_Boxarts/Fixture (Europe).png":
			_, _ = w.Write(box)
		case "Named_Snaps/Fixture (Europe).png":
			_, _ = w.Write(snap)
		case "Named_Snaps/Fixture (Japan).png":
			_, _ = w.Write(japan)
		case "Named_Snaps/Fixture (World).png":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.WriteString("Fixture (Europe).png")
		default:
			w.WriteHeader(404)
		}
		return w.Result(), nil
	})
	h := applicationWithStores(dir, &importStore{}, store)
	owner := loginAccount(t, h, "fixture-admin", adminPassword)
	path := "/backgrounds/" + games[0].ID
	assertAPI(t, api(h, "GET", path, "", owner), 404, `{"error":"cover_not_found"}`)
	legacy := api(h, "GET", "/library", "", owner)
	assertAPI(t, legacy, 200, `{"games":[]}`)
	if legacy.Header().Get("X-Games-Backgrounds") != "" {
		t.Fatal("legacy catalog advertised backgrounds")
	}
	full := api(h, "GET", "/library?include=nes", "", owner)
	assertAPI(t, full, 200, "")
	if full.Header().Get("X-Games-Backgrounds") != "1" {
		t.Fatal("full catalog did not advertise backgrounds")
	}
	assertAPI(t, api(h, "GET", path, "", nil), 401, "")
	assertAPI(t, accountRequest(h, "GET", "localhost:8080", "/api/v1"+path, "", owner.Cookie, nil), 401, "")
	assertAPI(t, api(h, "GET", path, "", &fixtureSession{owner.Cookie, "wrong"}), 401, "")
	assertAPI(t, api(h, "HEAD", path, "", owner), 405, "")
	assertAPI(t, api(h, "GET", path+"?option=https%3A%2F%2Fexample.invalid", "", owner), 404, `{"error":"cover_not_found"}`)
	for range cap(store.requests) {
		store.requests <- struct{}{}
	}
	assertAPI(t, api(h, "GET", path, "", owner), 503, `{"error":"cover_unavailable"}`)
	for range cap(store.requests) {
		<-store.requests
	}
	if len(requests) != 0 {
		t.Fatalf("gated requests contacted provider: %v", requests)
	}
	for range 2 {
		for _, tc := range []struct {
			path string
			want []byte
		}{
			{"/covers/" + games[0].ID, box},
			{path, snap},
			{path + "?option=suggestion%3Ajapan", japan},
		} {
			r := api(h, "GET", tc.path, "", owner)
			if r.Code != 200 || !bytes.Equal(r.Body.Bytes(), tc.want) || r.Header().Get("Content-Type") != "image/png" ||
				r.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" || r.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%s: unexpected image response (%d, %v)", tc.path, r.Code, r.Header())
			}
		}
	}
	if len(requests) != 3 || requests["Named_Boxarts/Fixture (Europe).png"] != 1 || requests["Named_Snaps/Fixture (Europe).png"] != 1 || requests["Named_Snaps/Fixture (Japan).png"] != 1 {
		t.Fatalf("automatic/variant or cover/background cache collision or miss: %v", requests)
	}
	t.Run("Options", func(t *testing.T) {
		optionsPath := path + "/options"
		assertAPI(t, api(h, "GET", optionsPath, "", nil), 401, "")
		assertAPI(t, accountRequest(h, "GET", "localhost:8080", "/api/v1"+optionsPath, "", owner.Cookie, nil), 401, "")
		const want = `{"options":[{"id":"suggestion:world","label":"World"},{"id":"suggestion:japan","label":"Japan"}]}`
		for range 2 {
			r := api(h, "GET", optionsPath, "", owner)
			assertAPI(t, r, 200, want)
			if r.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("options response is cacheable")
			}
		}
		if len(requests) != 5 || requests["Named_Snaps/Fixture (World).png"] != 1 || requests["Named_Snaps/Fixture (USA).png"] != 1 ||
			requests["Named_Snaps/Fixture (Europe).png"] != 3 || requests["Named_Snaps/Fixture (Japan).png"] != 1 {
			t.Fatalf("unexpected background regional probes: %v", requests)
		}
	})
}
