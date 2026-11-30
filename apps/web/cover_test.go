package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func (s *coverStore) setCatalog(games []game) {
	s.publishCatalog(s.beginCatalogScan(), games)
}

func TestOlderCoverScanCannotReplaceNewerCatalog(t *testing.T) {
	covers := newCoverStore()
	old := covers.beginCatalogScan()
	newer := covers.beginCatalogScan()
	added := game{ID: "new", Title: "New game", Platform: "snes"}
	covers.publishCatalog(newer, []game{added})
	covers.publishCatalog(old, nil)
	if covers.games[added.ID] != added {
		t.Fatal("the older scan hid a game present in the newer catalog")
	}
}

func TestCoverRouteIsPrivateAndCatalogScoped(t *testing.T) {
	authFixture(t)
	t.Setenv("GAMES_DISABLE_COVERS", "")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Unknown Fixture.nes"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	covers := newCoverStore()
	h := applicationWithStores(dir, &importStore{}, covers)
	session := loginAccount(t, h, "fixture-admin", adminPassword)
	library := api(h, "GET", "/library?include=nes", "", session)
	var catalog struct{ Games []game }
	if err := json.Unmarshal(library.Body.Bytes(), &catalog); err != nil || len(catalog.Games) != 1 {
		t.Fatalf("expected one NES fixture: %s (%v)", library.Body, err)
	}
	path := "/covers/" + catalog.Games[0].ID
	assertAPI(t, api(h, "GET", path, "", nil), 401, "")
	assertAPI(t, accountRequest(h, "GET", "localhost:8080", "/api/v1"+path, "", session.Cookie, nil), 401, "")
	replacement := loginAccount(t, h, "fixture-admin", adminPassword)
	assertAPI(t, api(h, "GET", path, "", &fixtureSession{replacement.Cookie, session.ID}), 401, "")
	for i := 0; i < cap(covers.requests); i++ {
		covers.requests <- struct{}{}
	}
	assertAPI(t, api(h, "GET", path, "", session), 503, `{"error":"cover_unavailable"}`)
	for i := 0; i < cap(covers.requests); i++ {
		<-covers.requests
	}
	unknown := api(h, "GET", "/covers/"+strings.Repeat("0", 64), "", session)
	assertAPI(t, unknown, 404, `{"error":"cover_not_found"}`)
	if unknown.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("cover results must not enter a shared cache")
	}
	if err := os.Remove(filepath.Join(dir, "Unknown Fixture.nes")); err != nil {
		t.Fatal(err)
	}
	assertAPI(t, api(h, "GET", "/library?include=nes", "", session), 200, `{"games":[]}`)
	assertAPI(t, api(h, "GET", path, "", session), 404, `{"error":"cover_not_found"}`)
}

type coverTransport func(*http.Request) (*http.Response, error)

func (f coverTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func coverPNGFixture(t *testing.T, width int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, width, 4))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCoverVariantDoesNotChangeAutomaticCover(t *testing.T) {
	authFixture(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Fixture (Europe).nes"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	europe, japan := coverPNGFixture(t, 1), coverPNGFixture(t, 2)
	covers := newCoverStore()
	var requests []string
	covers.client.Transport = coverTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		filename := filepath.Base(r.URL.Path)
		requests = append(requests, filename)
		switch filename {
		case "Fixture (Europe).png":
			_, _ = w.Write(europe)
		case "Fixture (Japan).png":
			_, _ = w.Write(japan)
		default:
			w.WriteHeader(404)
		}
		return w.Result(), nil
	})
	h := applicationWithStores(dir, &importStore{}, covers)
	session := loginAccount(t, h, "fixture-admin", adminPassword)
	library := api(h, "GET", "/library?include=nes", "", session)
	var catalog struct{ Games []game }
	if err := json.Unmarshal(library.Body.Bytes(), &catalog); err != nil || len(catalog.Games) != 1 {
		t.Fatalf("expected one fixture: %s (%v)", library.Body, err)
	}
	path := "/covers/" + catalog.Games[0].ID
	for _, tc := range []struct {
		query string
		want  []byte
	}{
		{"", europe},
		{"?option=suggestion%3Ajapan", japan},
		{"", europe},
		{"?option=suggestion%3Ajapan", japan},
	} {
		r := api(h, "GET", path+tc.query, "", session)
		if r.Code != 200 || !bytes.Equal(r.Body.Bytes(), tc.want) || r.Header().Get("Content-Type") != "image/png" ||
			r.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" || r.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%q: unexpected cover response (%d, %v)", tc.query, r.Code, r.Header())
		}
	}
	assertAPI(t, api(h, "GET", path+"?option=suggestion%3Ajapan", "", nil), 401, "")
	assertAPI(t, api(h, "GET", path+"?option=suggestion%3Ajapan", "", &fixtureSession{session.Cookie, "wrong"}), 401, "")
	for _, query := range []string{"?option=", "?option=https%3A%2F%2Fexample.invalid", "?option=suggestion%3Ajapan&option=suggestion%3Ausa"} {
		assertAPI(t, api(h, "GET", path+query, "", session), 404, `{"error":"cover_not_found"}`)
	}
	assertAPI(t, api(h, "GET", path+"?option=suggestion%3Ausa", "", session), 404, `{"error":"cover_not_found"}`)
	if got := strings.Join(requests, ","); got != "Fixture (Europe).png,Fixture (Japan).png,Fixture (USA).png" {
		t.Fatalf("unexpected provider requests: %s", got)
	}
	options := api(h, "GET", path+"/options", "", session)
	assertAPI(t, options, 200, `{"options":[{"id":"suggestion:europe","label":"Europe"},{"id":"suggestion:japan","label":"Japan"}]}`)
	if options.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("cover options must not enter a shared cache")
	}
}

func coverOptionsFixture(t *testing.T, covers *coverStore) (http.Handler, *fixtureSession) {
	t.Helper()
	authDir := authFixture(t)
	accounts, err := openAccountStore(authDir, t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		accounts.login(w, r, "")
	})
	mux.HandleFunc("GET /api/v1/covers/{id}/options", func(w http.ResponseWriter, r *http.Request) {
		covers.serveOptions(w, r, accounts)
	})
	h := accounts.authGate(mux, "")
	return h, loginAccount(t, h, "fixture-admin", adminPassword)
}

func TestCoverOptionsReturnsExactRegionalArtInStableOrder(t *testing.T) {
	usa, europe, japan := coverPNGFixture(t, 1), coverPNGFixture(t, 2), coverPNGFixture(t, 3)
	covers := newCoverStore()
	covers.setCatalog([]game{{ID: "fixture", Title: "Package & Play (Europe) (Disc 2)", Platform: "psx"}})
	var names []string
	covers.client.Transport = coverTransport(func(r *http.Request) (*http.Response, error) {
		const prefix = "/libretro-thumbnails/Sony_-_PlayStation/master/Named_Boxarts/"
		if r.Method != http.MethodGet || r.URL.Scheme != "https" || r.URL.Host != "raw.githubusercontent.com" ||
			!strings.HasPrefix(r.URL.Path, prefix) || len(r.Header) != 0 {
			t.Fatalf("unexpected provider request: %s %s", r.Method, r.URL)
		}
		name := strings.TrimPrefix(r.URL.Path, prefix)
		names = append(names, name)
		w := httptest.NewRecorder()
		switch name {
		case "Package _ Play (USA).png":
			_, _ = w.Write(usa)
		case "Package _ Play (World).png":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.WriteString("Package _ Play (USA).png")
		case "Package _ Play (Europe).png":
			_, _ = w.Write(europe)
		case "Package _ Play (Japan).png":
			_, _ = w.Write(japan)
		default:
			w.WriteHeader(404)
		}
		return w.Result(), nil
	})
	h, session := coverOptionsFixture(t, covers)
	for range 2 {
		assertAPI(t, api(h, "GET", "/covers/fixture/options", "", session), 200, `{"options":[{"id":"suggestion:usa","label":"USA"},{"id":"suggestion:europe","label":"Europe"},{"id":"suggestion:japan","label":"Japan"}]}`)
	}
	if got := strings.Join(names, ","); got != "Package _ Play (USA).png,Package _ Play (World).png,Package _ Play (USA).png,Package _ Play (Europe).png,Package _ Play (Japan).png" {
		t.Fatalf("unexpected provider requests: %s", got)
	}
}

func TestCoverOptionsDistinguishesMissingFromUnavailable(t *testing.T) {
	covers := newCoverStore()
	covers.setCatalog([]game{
		{ID: "missing", Title: "Missing", Platform: "gba"},
		{ID: "unavailable", Title: "Unavailable", Platform: "gba"},
		{ID: "edition", Title: "Missing (Unrecognized)", Platform: "gba"},
	})
	var calls int
	providerFailed := true
	covers.client.Transport = coverTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		w := httptest.NewRecorder()
		if providerFailed && strings.HasSuffix(r.URL.Path, "Unavailable (World).png") {
			w.WriteHeader(502)
		} else {
			w.WriteHeader(404)
		}
		return w.Result(), nil
	})
	h, session := coverOptionsFixture(t, covers)
	assertAPI(t, api(h, "GET", "/covers/missing/options", "", nil), 401, "")
	assertAPI(t, accountRequest(h, "GET", "localhost:8080", "/api/v1/covers/missing/options", "", session.Cookie, nil), 401, "")
	assertAPI(t, api(h, "GET", "/covers/missing/options", "", &fixtureSession{session.Cookie, "wrong"}), 401, "")
	assertAPI(t, api(h, "GET", "/covers/unknown/options", "", session), 404, `{"error":"cover_not_found"}`)
	assertAPI(t, api(h, "HEAD", "/covers/missing/options", "", session), 405, "")
	for range cap(covers.requests) {
		covers.requests <- struct{}{}
	}
	assertAPI(t, api(h, "GET", "/covers/missing/options", "", session), 503, `{"error":"cover_unavailable"}`)
	for range cap(covers.requests) {
		<-covers.requests
	}
	if calls != 0 {
		t.Fatalf("gated requests made %d provider calls", calls)
	}
	for range 2 {
		assertAPI(t, api(h, "GET", "/covers/missing/options", "", session), 200, `{"options":[]}`)
	}
	assertAPI(t, api(h, "GET", "/covers/edition/options", "", session), 200, `{"options":[]}`)
	if calls != 4 {
		t.Fatalf("expected only four exact regional probes, got %d", calls)
	}
	assertAPI(t, api(h, "GET", "/covers/unavailable/options", "", session), 503, `{"error":"cover_unavailable"}`)
	providerFailed = false
	assertAPI(t, api(h, "GET", "/covers/unavailable/options", "", session), 200, `{"options":[]}`)
}

func TestCoverOptionsDropsInFlightResultsAfterCatalogChange(t *testing.T) {
	covers := newCoverStore()
	covers.setCatalog([]game{{ID: "fixture", Title: "Original", Platform: "nes"}})
	art := coverPNGFixture(t, 1)
	covers.client.Transport = coverTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if strings.HasSuffix(r.URL.Path, "Original (USA).png") {
			covers.setCatalog([]game{{ID: "fixture", Title: "Replacement", Platform: "nes"}})
			_, _ = w.Write(art)
		} else {
			w.WriteHeader(404)
		}
		return w.Result(), nil
	})
	h, session := coverOptionsFixture(t, covers)
	assertAPI(t, api(h, "GET", "/covers/fixture/options", "", session), 404, `{"error":"cover_not_found"}`)
	assertAPI(t, api(h, "GET", "/covers/fixture/options", "", session), 200, `{"options":[]}`)
}

func TestCoverProviderAndCache(t *testing.T) {
	var fixture bytes.Buffer
	if err := png.Encode(&fixture, image.NewRGBA(image.Rect(0, 0, 3, 4))); err != nil {
		t.Fatal(err)
	}
	var requests []string
	covers := newCoverStore()
	covers.client.Transport = coverTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.Scheme != "https" || r.URL.Host != "raw.githubusercontent.com" || len(r.Header) != 0 {
			t.Fatalf("unexpected provider request: %s %s", r.Method, r.URL)
		}
		requests = append(requests, r.URL.Path)
		w := httptest.NewRecorder()
		switch filepath.Base(r.URL.Path) {
		case "Fixture Game (USA).png", "Package (USA).png":
			_, _ = w.Write(fixture.Bytes())
		case "Package (USA) (Disc 1).png":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.WriteString("Package (USA).png")
		case "Bad Link.png":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.WriteString("../outside.png")
		case "Broken Artwork.png":
			_, _ = w.WriteString("not an image")
		case "Truncated Artwork.png":
			// IHDR and the start of IDAT are valid, but the pixels and IEND are missing.
			_, _ = w.Write(fixture.Bytes()[:45])
		case "Redirected.png":
			w.Header().Set("Location", "https://example.invalid/elsewhere.png")
			w.WriteHeader(302)
		default:
			w.WriteHeader(404)
		}
		return w.Result(), nil
	})
	for _, tc := range []struct {
		title            string
		second           string
		status, attempts int
	}{
		{"Fixture Game", "Fixture Game (USA).png", 200, 2},
		{"Package (USA) (Disc 1)", "Package (USA).png", 200, 2},
		{"Other Game", "", 404, 4},
		{"Broken Artwork", "", 503, 1},
		{"Truncated Artwork", "", 503, 1},
		{"Bad Link", "", 503, 1},
		{"Redirected", "", 503, 1},
	} {
		before := len(requests)
		g := game{Title: tc.title, Platform: "nes"}
		for i := 0; i < 2; i++ {
			result := covers.get(context.Background(), g, "")
			if result.status != tc.status || (result.status == 200 && !bytes.Equal(result.png, fixture.Bytes())) {
				t.Fatalf("%s: unexpected cover result %d", tc.title, result.status)
			}
		}
		const nes = "/libretro-thumbnails/Nintendo_-_Nintendo_Entertainment_System/master/Named_Boxarts/"
		if len(requests)-before != tc.attempts || requests[before] != nes+tc.title+".png" || (tc.second != "" && requests[before+1] != nes+tc.second) {
			t.Fatalf("%s: unexpected provider requests: %v", tc.title, requests[before:])
		}
	}
}
