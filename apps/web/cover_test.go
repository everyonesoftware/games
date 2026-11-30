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
			result := covers.get(context.Background(), g)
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
