package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIGDBIdentifyCapability(t *testing.T) {
	authFixture(t)
	t.Setenv("GAMES_METADATA_FILE", "")
	t.Setenv("GAMES_IGDB_CLIENT_ID", "fixture-client")
	t.Setenv("GAMES_IGDB_CLIENT_SECRET", "fixture-secret")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Moon Harbor.nes"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	h := application(dir)
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	games := readGameDetailsCatalog(t, h, admin)
	if len(games) != 1 {
		t.Fatalf("unexpected catalog: %+v", games)
	}
	path := "/game-details/" + games[0].ID
	detail := api(h, "GET", path, "", admin)
	assertAPI(t, detail, 200, `{}`)
	if detail.Header().Get("X-Games-Identify") != "1" {
		t.Fatal("Identify must be available with IGDB credentials and no local metadata file")
	}
	assertAPI(t, api(h, "POST", "/accounts", `{"username":"reader","password":"`+memberPassword+`","canUpload":false}`, admin), 201, "")
	reader := loginAccount(t, h, "reader", memberPassword)
	detail = api(h, "GET", path, "", reader)
	if detail.Header().Get("X-Games-Identify") != "" {
		t.Fatal("read-only users must not see Identify")
	}
	assertAPI(t, api(h, "GET", path+"/matches?q=Moon&source=IGDB", "", reader), 403, "")
	assertAPI(t, api(h, "GET", path+"/matches?q=Moon", "", nil), 401, "")
}

func TestIGDBOnlineSearchAndOfflineReadback(t *testing.T) {
	authFixture(t)
	t.Setenv("GAMES_METADATA_FILE", "")
	t.Setenv("GAMES_IGDB_CLIENT_ID", "fixture-client")
	t.Setenv("GAMES_IGDB_CLIENT_SECRET", "fixture-secret")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Moon Harbor.nes"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	var calls int
	var offline bool
	transport := igdbIntegrationTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if offline {
			return nil, io.ErrUnexpectedEOF
		}
		var answer string
		switch r.URL.String() {
		case "https://id.twitch.tv/oauth2/token":
			answer = `{"access_token":"fixture-token","expires_in":3600,"token_type":"bearer"}`
		case "https://api.igdb.com/v4/games":
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(body), "platforms = (18,99);") {
				t.Fatalf("NES and Famicom platform filter missing: %s", body)
			}
			if strings.Contains(string(body), "id = 52") {
				answer = `[{"id":52,"name":"Wrong platform","platforms":[19]}]`
			} else if strings.Contains(string(body), `search "final fantasy"`) {
				answer = `[
					{"id":61,"name":"Final Fantasy ++","platforms":[18]},
					{"id":62,"name":"Final Fantasy","platforms":[{"id":5,"name":"Wii"},{"id":18,"name":"Nintendo Entertainment System"},{"id":99,"name":"Family Computer"}],"release_dates":[
						{"date":1273190400,"platform":5,"date_format":{"format":"YYYY-MM-DD"},"release_region":{"region":"Europe"}},
						{"date":1243296000,"platform":5,"date_format":{"format":"YYYY-MM-DD"},"release_region":{"region":"Japan"}},
						{"date":1273190400,"platform":5,"date_format":{"format":"YYYY-MM-DD"},"release_region":{"region":"Australia"}},
						{"date":647740800,"platform":18,"date_format":{"format":"YYYY-MM-DD"}},
						{"date":566784000,"platform":99,"date_format":{"format":"YYYY-MM-DD"},"release_region":{"region":"Japan"}}
					]}
				]`
			} else {
				answer = `[{"id":51,"name":"Moon Harbor Online","summary":"IGDB description.","platforms":[99]}]`
			}
		default:
			t.Fatalf("unexpected upstream destination: %s%s", r.URL.Host, r.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(answer))}, nil
	})
	h := applicationWithIGDBTransport(dir, transport)
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	assertAPI(t, api(h, "POST", "/accounts", `{"username":"reader","password":"`+memberPassword+`","canUpload":false}`, admin), 201, "")
	reader := loginAccount(t, h, "reader", memberPassword)
	games := readGameDetailsCatalog(t, h, admin)
	if len(games) != 1 {
		t.Fatalf("unexpected catalog: %+v", games)
	}
	path := "/game-details/" + games[0].ID
	assertAPI(t, api(h, "GET", path, "", admin), 200, `{}`)
	assertAPI(t, api(h, "GET", path+"/matches?q=Moon&source=IGDB", "", reader), 403, "")
	assertAPI(t, api(h, "PUT", path, `{"matchId":"igdb-51","source":"IGDB"}`, reader), 403, "")
	if calls != 0 {
		t.Fatalf("upstream called before authorized search: %d", calls)
	}
	search := api(h, "GET", path+"/matches?q=Moon&source=IGDB", "", admin)
	assertAPI(t, search, 200, "")
	var results matchResults
	if err := json.Unmarshal(search.Body.Bytes(), &results); err != nil || results.Source != "IGDB" || len(results.Matches) != 1 || results.Matches[0].ID != "igdb-51" {
		t.Fatalf("unexpected search results: %s", search.Body)
	}
	search = api(h, "GET", path+"/matches?q=Final+Fantasy&source=IGDB", "", admin)
	assertAPI(t, search, 200, "")
	if err := json.Unmarshal(search.Body.Bytes(), &results); err != nil || len(results.Matches) != 2 || results.Matches[0].ID != "igdb-62" ||
		!results.Matches[0].ExactTitle || results.Matches[0].PrimaryRelease == nil ||
		*results.Matches[0].PrimaryRelease != (gameRelease{Label: "Family Computer · Japan", Date: "1987-12-18"}) ||
		len(results.Matches[0].Releases) != 5 || results.Matches[1].ExactTitle || results.Matches[1].PrimaryRelease != nil {
		t.Fatalf("expected the exact-title Famicom release ahead of the fan version: %s", search.Body)
	}
	assertAPI(t, api(h, "GET", path, "", admin), 200, `{}`)
	assertAPI(t, api(h, "PUT", path, `{"matchId":"igdb-51","igdb":{"platform":"nes"}}`, admin), 400, `{"error":"invalid_request"}`)
	assertAPI(t, api(h, "PUT", path, `{"matchId":"igdb-52","source":"IGDB"}`, admin), 400, `{"error":"invalid_match"}`)
	const operation = "fd29cbfd340988b33f266992bb43782b"
	assertAPI(t, api(h, "PUT", path, `{"matchId":"igdb-51","source":"IGDB","operation":"`+operation+`"}`, admin), 200, "")
	offline = true
	assertAPI(t, api(h, "GET", path+"/matches?q=Moon&source=IGDB", "", admin), 502, `{"error":"igdb_unavailable"}`)
	before := calls
	check := func(h http.Handler, session *fixtureSession) {
		t.Helper()
		detail := api(h, "GET", path+"?match=1", "", session)
		assertAPI(t, detail, 200, "")
		if detail.Header().Get("X-Games-Match-Id") != "igdb-51" || detail.Header().Get("X-Games-Match-Operation") != operation || detail.Header().Get("X-Games-Match-Source") != "IGDB" ||
			!strings.Contains(detail.Body.String(), `"matchedTitle":"Moon Harbor Online"`) || !strings.Contains(detail.Body.String(), `"description":"IGDB description."`) ||
			!strings.Contains(detail.Body.String(), `"source":"IGDB"`) {
			t.Fatalf("wrong saved result: %v %s", detail.Header(), detail.Body)
		}
	}
	check(h, reader)
	t.Setenv("GAMES_IGDB_CLIENT_ID", "")
	t.Setenv("GAMES_IGDB_CLIENT_SECRET", "")
	h = applicationWithIGDBTransport(dir, transport)
	check(h, loginAccount(t, h, "reader", memberPassword))
	if calls != before {
		t.Fatal("offline readback unexpectedly reached IGDB")
	}
}

func TestIGDBIdentifiesSuperFamicomROM(t *testing.T) {
	authFixture(t)
	t.Setenv("GAMES_METADATA_FILE", "")
	t.Setenv("GAMES_IGDB_CLIENT_ID", "fixture-client")
	t.Setenv("GAMES_IGDB_CLIENT_SECRET", "fixture-secret")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Bahamut Lagoon (J) [TEng1.3-Emu DeJap][h1].sfc"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	const match = `{"id":101,"name":"Bahamut Lagoon","platforms":[{"id":58,"name":"Super Famicom"},{"id":5,"name":"Wii"}]}`
	transport := igdbIntegrationTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case igdbTokenURL:
			return igdbFixtureResponse(200, igdbFixtureToken), nil
		case igdbGamesURL:
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case strings.Contains(string(body), `search "bahamut lagoon"; where platforms = (19,58);`):
				return igdbFixtureResponse(200, `[`+match+`,{"id":102,"name":"Wii only","platforms":[5]}]`), nil
			case strings.Contains(string(body), "where id = 101 & platforms = (19,58);"):
				return igdbFixtureResponse(200, `[`+match+`]`), nil
			}
			return igdbFixtureResponse(200, `[]`), nil
		default:
			t.Fatalf("unexpected upstream: %s", r.URL.Host)
			return nil, io.ErrUnexpectedEOF
		}
	})
	h := applicationWithIGDBTransport(dir, transport)
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	games := readGameDetailsCatalog(t, h, admin)
	if len(games) != 1 || games[0].Platform != "snes" {
		t.Fatalf("expected one SNES catalog game: %+v", games)
	}
	path := "/game-details/" + games[0].ID
	search := api(h, "GET", path+"/matches?q=Bahamut+Lagoon&source=IGDB", "", admin)
	assertAPI(t, search, 200, "")
	var results matchResults
	if err := json.Unmarshal(search.Body.Bytes(), &results); err != nil || len(results.Matches) != 1 || results.Matches[0].ID != "igdb-101" {
		t.Fatalf("expected only the Super Famicom match: %s", search.Body)
	}
	assertAPI(t, api(h, "PUT", path, `{"matchId":"igdb-101","source":"IGDB"}`, admin), 200, "")
	detail := api(h, "GET", path+"?match=1", "", admin)
	assertAPI(t, detail, 200, "")
	if detail.Header().Get("X-Games-Match-Id") != "igdb-101" || !strings.Contains(detail.Body.String(), `"matchedTitle":"Bahamut Lagoon"`) {
		t.Fatalf("unexpected saved match: %s", detail.Body)
	}
}

func TestIGDBPreservesLocalMatchIDsAndSearch(t *testing.T) {
	authFixture(t)
	t.Setenv("GAMES_METADATA_FILE", writeGameDetailsFixture(t, t.TempDir(), "metadata.json", `[{"id":"igdb-51","title":"Local Harbor","platform":"nes"}]`))
	t.Setenv("GAMES_IGDB_CLIENT_ID", "fixture-client")
	t.Setenv("GAMES_IGDB_CLIENT_SECRET", "fixture-secret")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Moon Harbor.nes"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	transport := igdbIntegrationTransport(func(r *http.Request) (*http.Response, error) {
		response := `[{"id":51,"name":"Online Harbor","platforms":[18]}]`
		if r.URL.Host == "id.twitch.tv" {
			response = `{"access_token":"fixture-token","expires_in":3600,"token_type":"bearer"}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(response))}, nil
	})
	h := applicationWithIGDBTransport(dir, transport)
	admin := loginAccount(t, h, "fixture-admin", adminPassword)
	assertAPI(t, api(h, "POST", "/accounts", `{"username":"reader","password":"`+memberPassword+`","canUpload":false}`, admin), 201, "")
	reader := loginAccount(t, h, "reader", memberPassword)
	path := "/game-details/" + readGameDetailsCatalog(t, h, admin)[0].ID
	t.Run("legacy ID", func(t *testing.T) {
		assertAPI(t, api(h, "PUT", path, `{"matchId":"igdb-51"}`, admin), 200, `{"matchedTitle":"Local Harbor"}`)
		online := api(h, "GET", path+"/matches?q=Harbor&source=IGDB", "", admin)
		assertAPI(t, online, 200, "")
		if !strings.Contains(online.Body.String(), `"title":"Online Harbor"`) || !strings.Contains(online.Body.String(), `"source":"IGDB"`) || !strings.Contains(online.Body.String(), `"current":""`) {
			t.Fatalf("local match conflated with an online result: %s", online.Body)
		}
	})
	t.Run("reader search", func(t *testing.T) {
		local := api(h, "GET", path+"/matches?q=Harbor", "", reader)
		assertAPI(t, local, 200, "")
		if !strings.Contains(local.Body.String(), `"title":"Local Harbor"`) || strings.Contains(local.Body.String(), `"source":"IGDB"`) {
			t.Fatalf("wrong local search: %s", local.Body)
		}
	})
}

type igdbIntegrationTransport func(*http.Request) (*http.Response, error)

func (fn igdbIntegrationTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}
