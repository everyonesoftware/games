package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

type igdbFixtureTransport func(*http.Request) (*http.Response, error)

func (f igdbFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	return f(r)
}

func igdbFixtureResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

const igdbFixtureToken = `{"access_token":"fixture-token","expires_in":3600,"token_type":"bearer"}`

func TestIGDBSearchProtocolAndPlatformFilter(t *testing.T) {
	tokens, games := 0, 0
	client := newIGDBClient("fixture-app", "fixture+secret&value", igdbFixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.Scheme != "https" || r.URL.RawQuery != "" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL)
		}
		switch r.URL.Host + r.URL.Path {
		case "id.twitch.tv/oauth2/token":
			tokens++
			if err := r.ParseForm(); err != nil || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("client_id") != "fixture-app" || r.PostForm.Get("client_secret") != "fixture+secret&value" {
				t.Fatal("unexpected client credentials form")
			}
			return igdbFixtureResponse(200, igdbFixtureToken), nil
		case "api.igdb.com/v4/games":
			games++
			if r.Header.Get("Client-ID") != "fixture-app" || r.Header.Get("Authorization") != "Bearer fixture-token" {
				t.Fatal("missing IGDB app authentication")
			}
			body, err := io.ReadAll(r.Body)
			if err != nil || !strings.Contains(string(body), `search "l été fields id";`) || !strings.Contains(string(body), "where platforms = (19,58);") || !strings.Contains(string(body), "limit 31;") {
				t.Fatalf("unexpected search body: %s", body)
			}
			return igdbFixtureResponse(200, `[
				{"id":41,"name":"L’été","platforms":[{"id":19,"name":"SNES"}]},
				{"id":42,"name":"Wrong platform","platforms":[{"id":18,"name":"NES"}]},
				{"id":43,"name":"Unverified platform"},
				{"id":41,"name":"Duplicate","platforms":[{"id":19}]}
			]`), nil
		default:
			t.Fatalf("unexpected host or path: %s", r.URL)
			return nil, nil
		}
	}))
	for range 2 {
		matches, more, err := client.search(context.Background(), "snes", `L’été"; fields id;\ (Rev 1)`)
		if err != nil || more || len(matches) != 1 || matches[0].ID != "igdb-41" || matches[0].key.title != "L’été" {
			t.Fatalf("search = %#v, %v, %v", matches, more, err)
		}
	}
	if tokens != 1 || games != 2 {
		t.Fatalf("auth requests=%d, game requests=%d", tokens, games)
	}
}

func TestIGDBReauthenticatesOnlyOnceAfterUnauthorized(t *testing.T) {
	for _, again := range []bool{false, true} {
		t.Run(fmt.Sprintf("unauthorized again=%t", again), func(t *testing.T) {
			tokens, games := 0, 0
			client := newIGDBClient("fixture-app", "fixture-secret", igdbFixtureTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "id.twitch.tv" {
					tokens++
					return igdbFixtureResponse(200, strings.Replace(igdbFixtureToken, "fixture-token", fmt.Sprintf("fixture-token-%d", tokens), 1)), nil
				}
				games++
				if r.Header.Get("Authorization") != fmt.Sprintf("Bearer fixture-token-%d", games) {
					t.Fatal("expected a new bearer token")
				}
				if games == 1 || again {
					return igdbFixtureResponse(401, "private upstream details"), nil
				}
				return igdbFixtureResponse(200, `[]`), nil
			}))
			_, _, err := client.search(context.Background(), "nes", "Moon")
			if tokens != 2 || games != 2 || (!again && err != nil) || (again && err != errIGDBUnavailable) {
				t.Fatalf("token calls=%d, game calls=%d, error=%v", tokens, games, err)
			}
		})
	}
}

func TestIGDBLookupMapsOnlyExactReleaseDates(t *testing.T) {
	client := newIGDBClient("fixture-app", "fixture-secret", igdbFixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "id.twitch.tv" {
			return igdbFixtureResponse(200, igdbFixtureToken), nil
		}
		return igdbFixtureResponse(200, `[{"id":45,"name":"Moon Harbor","summary":"A game.","platforms":[{"id":18,"name":"NES"},{"id":19,"name":"SNES"}],
			"involved_companies":[{"developer":false,"company":{"name":"Publisher"}},{"developer":true,"company":{"name":"Studio"}}],
			"release_dates":[
			{"date":694224000,"platform":18,"date_format":{"format":"YYYY MMMM DD"},"release_region":{"region":"Japan"}},
			{"date":694224000,"platform":18,"date_format":{"format":"YYYY"}},
			{"date":694224000,"platform":18,"date_format":{"format":"YYYY-MM"}},
			{"date":694224000,"platform":18,"date_format":{"format":"YYYYQ1"}},
			{"date":694224000,"platform":18},
			{"date":694310400,"platform":19,"date_format":{"format":"YYYY-MM-DD"},"release_region":{"region":"Europe"}}
		]}]`), nil
	}))
	rec, err := client.lookup(context.Background(), "nes", "igdb-45")
	want := gameDetails{Description: "A game.", Developer: "Studio", Platforms: []string{"NES", "SNES"}, Releases: []gameRelease{{"NES · Japan", "1992-01-01"}, {"SNES · Europe", "1992-01-02"}}}
	if err != nil || !reflect.DeepEqual(rec.details, want) || !validMetadataEntry(rec.key, rec.details) {
		t.Fatalf("lookup details = %#v, %v", rec.details, err)
	}
}

func TestIGDBBoundsAndRedactsUpstreamFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"throttled", 429, `{"message":"private upstream details"}`},
		{"malformed", 200, `[private upstream details]`},
		{"oversize", 200, `[]` + strings.Repeat(" ", maxMetadataBytes)},
		{"trailing JSON", 200, `[] {}`},
		{"null", 200, `null`},
		{"redirect", 307, "private upstream details"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			games := 0
			client := newIGDBClient("fixture-app", "fixture-secret", igdbFixtureTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "id.twitch.tv" {
					return igdbFixtureResponse(200, igdbFixtureToken), nil
				}
				games++
				res := igdbFixtureResponse(tc.status, tc.body)
				res.Header = http.Header{"Location": {"https://other.invalid/"}}
				return res, nil
			}))
			if _, _, err := client.search(context.Background(), "nes", "Moon"); err != errIGDBUnavailable || games != 1 {
				t.Fatalf("games=%d, error=%v", games, err)
			}
		})
	}
}

func TestIGDBRateWaitHonorsCancellation(t *testing.T) {
	games := 0
	client := newIGDBClient("fixture-app", "fixture-secret", igdbFixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "id.twitch.tv" {
			return igdbFixtureResponse(200, igdbFixtureToken), nil
		}
		games++
		return igdbFixtureResponse(200, `[]`), nil
	}))
	if _, _, err := client.search(context.Background(), "nes", "Moon"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, _, err := client.search(ctx, "nes", "Moon"); !errors.Is(err, context.DeadlineExceeded) || games != 1 {
		t.Fatalf("games=%d, error=%v", games, err)
	}
}

func TestIGDBBoundsSearchPage(t *testing.T) {
	for _, count := range []int{30, 31, 32} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			client := newIGDBClient("fixture-app", "fixture-secret", igdbFixtureTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "id.twitch.tv" {
					return igdbFixtureResponse(200, igdbFixtureToken), nil
				}
				rows := make([]map[string]any, 0, count)
				for i := 1; i <= count; i++ {
					rows = append(rows, map[string]any{"id": i, "name": "Moon", "platforms": []int{18}})
				}
				data, err := json.Marshal(rows)
				if err != nil {
					t.Fatal(err)
				}
				return igdbFixtureResponse(200, string(data)), nil
			}))
			rows, more, err := client.search(context.Background(), "nes", "Moon")
			if count == 32 {
				if err != errIGDBUnavailable || len(rows) != 0 || more {
					t.Fatalf("rows=%d, more=%t, err=%v", len(rows), more, err)
				}
			} else if err != nil || len(rows) != 30 || more != (count == 31) {
				t.Fatalf("rows=%d, more=%t, err=%v", len(rows), more, err)
			}
		})
	}
}

func TestIGDBConcurrentRequestsShareTokenAndCancelWhenAtCapacity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started := make(chan time.Time, 5)
	release := make(chan struct{})
	var tokens int // read after all searches finish
	client := newIGDBClient("fixture-app", "fixture-secret", igdbFixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "id.twitch.tv" {
			tokens++
			return igdbFixtureResponse(200, igdbFixtureToken), nil
		}
		started <- time.Now()
		select {
		case <-release:
			return igdbFixtureResponse(200, `[]`), nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}))
	done := make(chan error, 4)
	for range 4 {
		go func() {
			_, _, err := client.search(ctx, "nes", "Moon")
			done <- err
		}()
	}
	var last time.Time
	for range 4 {
		select {
		case start := <-started:
			if !last.IsZero() && start.Sub(last) < 200*time.Millisecond {
				t.Fatalf("IGDB starts too close together: %v", start.Sub(last))
			}
			last = start
		case <-ctx.Done():
			t.Fatal("four concurrent requests did not reach transport")
		}
	}
	wait, stop := context.WithTimeout(ctx, 350*time.Millisecond)
	defer stop()
	if _, _, err := client.search(wait, "nes", "Moon"); !errors.Is(err, context.DeadlineExceeded) || len(started) != 0 {
		t.Fatalf("saturated search reached transport or did not cancel: %v", err)
	}
	close(release)
	for range 4 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if tokens != 1 {
		t.Fatalf("concurrent searches granted %d tokens", tokens)
	}
}

func TestIGDBReplacesExpiredToken(t *testing.T) {
	tokens, games := 0, 0
	client := newIGDBClient("fixture-app", "fixture-secret", igdbFixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "id.twitch.tv" {
			tokens++
			return igdbFixtureResponse(200, strings.Replace(igdbFixtureToken, "fixture-token", fmt.Sprintf("fixture-token-%d", tokens), 1)), nil
		}
		games++
		if r.Header.Get("Authorization") != fmt.Sprintf("Bearer fixture-token-%d", games) {
			t.Error("used expired bearer token")
		}
		return igdbFixtureResponse(200, `[]`), nil
	}))
	if _, _, err := client.search(context.Background(), "nes", "Moon"); err != nil {
		t.Fatal(err)
	}
	// Move the cached expiry into the past without a sleep or a live token.
	client.token.until = time.Now().Add(-time.Second)
	if _, _, err := client.search(context.Background(), "nes", "Moon"); err != nil || tokens != 2 {
		t.Fatalf("tokens=%d, err=%v", tokens, err)
	}
}

func TestIGDBDisablesUnconfiguredClient(t *testing.T) {
	if newIGDBClient("fixture-app", "", nil) != nil || newIGDBClient(" ", "fixture-secret", nil) != nil {
		t.Fatal("configured a client without both Twitch credentials")
	}
}

func TestIGDBLookupConfirmsIDAndPlatform(t *testing.T) {
	cases := []struct {
		name, platform, platformID, response string
		want                                 bool
	}{
		{"NES", "nes", "18,99", `[{"id":45,"name":"Moon Harbor","platforms":[18]}]`, true},
		{"Famicom", "nes", "18,99", `[{"id":45,"name":"Moon Harbor","platforms":[99]}]`, true},
		{"Famicom Disk System only", "nes", "18,99", `[{"id":45,"name":"Disk game","platforms":[51]}]`, false},
		{"SNES", "snes", "19,58", `[{"id":45,"name":"Moon Harbor","platforms":[{"id":19}]}]`, true},
		{"Super Famicom", "snes", "19,58", `[{"id":45,"name":"Bahamut Lagoon","platforms":[58]}]`, true},
		{"SNES wrong platform", "snes", "19,58", `[{"id":45,"name":"Wii only","platforms":[5]}]`, false},
		{"PSX wrong ID", "psx", "7", `[{"id":46,"name":"Wrong ID","platforms":[7]}]`, false},
		{"GBA wrong platform", "gba", "24", `[{"id":45,"name":"Wrong platform","platforms":[19]}]`, false},
		{"Missing", "gba", "24", `[]`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := newIGDBClient("fixture-app", "fixture-secret", igdbFixtureTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "id.twitch.tv" {
					return igdbFixtureResponse(200, igdbFixtureToken), nil
				}
				body, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(body), "where id = 45 & platforms = ("+tc.platformID+"); limit 1;") || strings.Contains(string(body), "search ") {
					t.Fatalf("unexpected lookup body: %s", body)
				}
				return igdbFixtureResponse(200, tc.response), nil
			}))
			rec, err := client.lookup(context.Background(), tc.platform, "igdb-45")
			if err != nil || (tc.want && (rec.ID != "igdb-45" || rec.key.platform != tc.platform)) || (!tc.want && !reflect.DeepEqual(rec, metadataRecord{})) {
				t.Fatalf("lookup = %#v, %v", rec, err)
			}
		})
	}
}

func TestIGDBIDValidation(t *testing.T) {
	for _, id := range []string{"igdb-1", "igdb-9223372036854775807"} {
		if !validIGDBID(id) {
			t.Errorf("invalidated %q", id)
		}
	}
	client := newIGDBClient("fixture-app", "fixture-secret", igdbFixtureTransport(func(_ *http.Request) (*http.Response, error) {
		t.Fatal("invalid ID triggered upstream request")
		return nil, nil
	}))
	for _, id := range []string{"igdb-0", "igdb-01", "igdb--1", "igdb-+1", "igdb-1 ", "igdb-１", "igdb-9223372036854775808", "IGDB-1", "1", "igdb-1;"} {
		if validIGDBID(id) {
			t.Errorf("accepted %q", id)
		}
		if rec, err := client.lookup(context.Background(), "nes", id); rec.ID != "" || err != nil {
			t.Errorf("lookup of %q = %#v, %v", id, rec, err)
		}
	}
}
