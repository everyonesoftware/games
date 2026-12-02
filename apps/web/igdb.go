package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	igdbSearchLimit = 30
	igdbInterval    = 250 * time.Millisecond
	igdbTimeout     = 8 * time.Second
	igdbGamesURL    = "https://api.igdb.com/v4/games"
	igdbTokenURL    = "https://id.twitch.tv/oauth2/token"
	igdbFields      = "fields id,name,summary,platforms.id,platforms.name,involved_companies.developer,involved_companies.company.name,release_dates.date,release_dates.date_format.format,release_dates.platform,release_dates.release_region.region; "
)

var errIGDBUnavailable = errors.New("IGDB metadata unavailable")
var errIGDBCredentials = errors.New("IGDB credentials rejected")

type igdbClient struct {
	clientID, secret string
	http             *http.Client
	active           chan struct{}
	startGate        chan struct{}
	nextStart        time.Time // guarded by startGate
	tokenGate        chan struct{}
	token            *igdbToken // guarded by tokenGate
}

type igdbToken struct {
	value string
	until time.Time
}

func newIGDBClient(clientID, secret string, transport http.RoundTripper) *igdbClient {
	clientID, secret = strings.TrimSpace(clientID), strings.TrimSpace(secret)
	if clientID == "" || secret == "" {
		return nil
	}
	return &igdbClient{
		clientID: clientID, secret: secret,
		http: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		active: make(chan struct{}, 4), startGate: make(chan struct{}, 1), tokenGate: make(chan struct{}, 1),
	}
}

func igdbPlatforms(platform string) []int {
	switch platform {
	case "nes":
		return []int{18, 99} // IGDB lists NES and Family Computer separately.
	case "snes":
		return []int{19, 58} // IGDB lists SNES and Super Famicom separately.
	case "psx":
		return []int{7}
	case "gba":
		return []int{24}
	default:
		return nil
	}
}

func igdbPlatformFilter(ids []int) string {
	values := make([]string, len(ids))
	for i, id := range ids {
		values[i] = strconv.Itoa(id)
	}
	return "platforms = (" + strings.Join(values, ",") + ")"
}

func (c *igdbClient) search(ctx context.Context, platform, query string) ([]metadataRecord, bool, error) {
	ids := igdbPlatforms(platform)
	if len(ids) == 0 || !validSearchQuery(query) {
		return nil, false, nil
	}
	// Use the local matcher's Unicode word characters only. Quotes, backslashes,
	// semicolons and other APICalypse syntax never enter the search literal.
	terms := searchText(baseMetadataTitle(strings.TrimSpace(query)))
	if !validSearchQuery(terms) {
		return nil, false, nil
	}
	body := igdbFields + fmt.Sprintf(`search "%s"; where %s; limit %d;`, terms, igdbPlatformFilter(ids), igdbSearchLimit+1)
	rows, err := c.games(ctx, body, igdbSearchLimit+1)
	if err != nil {
		return nil, false, err
	}
	matches := make([]metadataRecord, 0, len(rows))
	seen := make(map[string]bool)
	for _, row := range rows {
		rec := row.record(platform, ids)
		if rec.ID == "" || seen[rec.ID] {
			continue
		}
		seen[rec.ID] = true
		matches = append(matches, rec)
	}
	sort.SliceStable(matches, func(i, j int) bool {
		return exactMatchTitle(matches[i].key.title, query) && !exactMatchTitle(matches[j].key.title, query)
	})
	if len(matches) > igdbSearchLimit {
		matches = matches[:igdbSearchLimit]
	}
	// A full upstream page may have more rows even if some were discarded by
	// local validation. Do not make unbounded calls to fill those holes.
	return matches, len(rows) == igdbSearchLimit+1, nil
}

type igdbGame struct {
	ID        int64             `json:"id"`
	Name      string            `json:"name"`
	Summary   string            `json:"summary"`
	Platforms []igdbPlatformRef `json:"platforms"`
	Releases  []igdbRelease     `json:"release_dates"`
	Companies []struct {
		Developer bool `json:"developer"`
		Company   struct {
			Name string `json:"name"`
		} `json:"company"`
	} `json:"involved_companies"`
}

type igdbRelease struct {
	Date     *int64 `json:"date"`
	Platform int    `json:"platform"`
	Format   struct {
		Format string `json:"format"`
	} `json:"date_format"`
	ReleaseRegion struct {
		Region string `json:"region"`
	} `json:"release_region"`
}

func (r igdbRelease) exactDate() string {
	if r.Date == nil || *r.Date < -62135596800 || *r.Date >= 253402300800 {
		return ""
	}
	// The timestamp alone has no precision information; unknown formats and
	// month/year/quarter releases cannot become ISO day-level dates.
	switch strings.Map(func(r rune) rune {
		switch r {
		case '-', '/', ' ', '_':
			return -1
		default:
			return r
		}
	}, strings.ToUpper(r.Format.Format)) {
	case "YYYYMMDD", "YYYYMMMDD", "YYYYMMMMDD":
		return time.Unix(*r.Date, 0).UTC().Format(time.DateOnly)
	default:
		return ""
	}
}

type igdbPlatformRef struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

func (p *igdbPlatformRef) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '{' {
		type expanded igdbPlatformRef
		return json.Unmarshal(data, (*expanded)(p))
	}
	return json.Unmarshal(data, &p.ID)
}

func (g igdbGame) record(platform string, platformIDs []int) metadataRecord {
	if g.ID <= 0 || !validMetadataText(g.Name, maxMetadataTitle, false) {
		return metadataRecord{}
	}
	var details gameDetails
	found := false
	platformNames := make(map[int]string, maxMetadataList)
	for _, p := range g.Platforms {
		found = found || slices.Contains(platformIDs, p.ID)
		if p.ID > 0 && platformNames[p.ID] == "" && len(details.Platforms) < maxMetadataList && validMetadataText(p.Name, maxMetadataLabel, false) {
			platformNames[p.ID] = p.Name
			details.Platforms = append(details.Platforms, p.Name)
		}
	}
	if !found {
		return metadataRecord{}
	}
	if validMetadataText(g.Summary, maxMetadataDescription, true) {
		details.Description = g.Summary
	}
	for _, entry := range g.Companies {
		if entry.Developer && validMetadataText(entry.Company.Name, maxMetadataDeveloper, false) {
			details.Developer = entry.Company.Name
			break
		}
	}
	var primary *gameRelease
	seenReleases := make(map[gameRelease]bool)
	for _, release := range g.Releases {
		label, date := platformNames[release.Platform], release.exactDate()
		if label == "" || date == "" {
			continue
		}
		if region := release.ReleaseRegion.Region; validMetadataText(region, maxMetadataLabel-len(label)-len(" · "), false) {
			label += " · " + region
		}
		value := gameRelease{Label: label, Date: date}
		if slices.Contains(platformIDs, release.Platform) && (primary == nil || value.Date < primary.Date) {
			primary = &value
		}
		if len(details.Releases) < maxMetadataList && !seenReleases[value] {
			details.Releases = append(details.Releases, value)
			seenReleases[value] = true
		}
	}
	if primary != nil && !seenReleases[*primary] {
		// Keep the supported release in the saved details even if ports filled the list.
		details.Releases[maxMetadataList-1] = *primary
	}
	return metadataRecord{ID: fmt.Sprintf("igdb-%d", g.ID), key: gameMetadataKey{platform, g.Name}, details: details, primaryRelease: primary}
}

func (c *igdbClient) games(ctx context.Context, body string, limit int) ([]igdbGame, error) {
	ctx, cancel := context.WithTimeout(ctx, igdbTimeout)
	defer cancel()
	token, err := c.accessToken(ctx, nil)
	if err != nil {
		return nil, err
	}
	var rows []igdbGame
	status, err := c.gameRequest(ctx, token, body, &rows)
	if status == http.StatusUnauthorized {
		token, err = c.accessToken(ctx, token)
		if err != nil {
			return nil, err
		}
		status, err = c.gameRequest(ctx, token, body, &rows)
		if status == http.StatusUnauthorized && igdbAcquire(ctx, c.tokenGate) == nil {
			if c.token == token {
				c.token = nil
			}
			<-c.tokenGate
		}
	}
	if err != nil {
		return nil, err
	}
	if rows == nil || len(rows) > limit {
		return nil, errIGDBUnavailable
	}
	return rows, nil
}

// Verify a new pair without retrying a freshly issued token IGDB rejected.
func (c *igdbClient) verify(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, igdbTimeout)
	defer cancel()
	token, err := c.accessToken(ctx, nil)
	if err != nil {
		return err
	}
	var rows []igdbGame
	status, err := c.gameRequest(ctx, token, "fields id; limit 1;", &rows)
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return errIGDBCredentials
	}
	if err != nil || rows == nil || len(rows) > 1 || len(rows) == 1 && rows[0].ID <= 0 {
		return errIGDBUnavailable
	}
	return nil
}

func igdbAcquire(ctx context.Context, gate chan struct{}) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case gate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-gate
			return err
		}
		return nil
	}
}

func (c *igdbClient) pace(ctx context.Context) error {
	if err := igdbAcquire(ctx, c.startGate); err != nil {
		return err
	}
	defer func() { <-c.startGate }()
	if delay := time.Until(c.nextStart); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	c.nextStart = time.Now().Add(igdbInterval)
	return ctx.Err()
}

func (c *igdbClient) gameRequest(ctx context.Context, token *igdbToken, body string, rows *[]igdbGame) (int, error) {
	if err := igdbAcquire(ctx, c.active); err != nil {
		return 0, err
	}
	defer func() { <-c.active }()
	if err := c.pace(ctx); err != nil {
		return 0, err
	}
	return c.post(ctx, igdbGamesURL, "text/plain", body, token.value, maxMetadataBytes, rows)
}

func (c *igdbClient) accessToken(ctx context.Context, rejected *igdbToken) (*igdbToken, error) {
	if err := igdbAcquire(ctx, c.tokenGate); err != nil {
		return nil, err
	}
	defer func() { <-c.tokenGate }()
	if c.token != nil && c.token != rejected && time.Now().Before(c.token.until) {
		return c.token, nil
	}
	c.token = nil
	form := url.Values{"client_id": {c.clientID}, "client_secret": {c.secret}, "grant_type": {"client_credentials"}}
	var grant struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		TokenType   string `json:"token_type"`
	}
	start := time.Now()
	status, err := c.post(ctx, igdbTokenURL, "application/x-www-form-urlencoded", form.Encode(), "", 16<<10, &grant)
	if status == http.StatusBadRequest || status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil, errIGDBCredentials
	}
	if err != nil {
		return nil, err
	}
	if !validIGDBToken(grant.AccessToken) || !strings.EqualFold(grant.TokenType, "bearer") || grant.ExpiresIn <= 0 || grant.ExpiresIn > int64((1<<63-1)/time.Second) {
		return nil, errIGDBUnavailable
	}
	lifetime := time.Duration(grant.ExpiresIn) * time.Second
	c.token = &igdbToken{grant.AccessToken, start.Add(lifetime - min(lifetime/10, 30*time.Second))}
	return c.token, nil
}

func validIGDBToken(token string) bool {
	return token != "" && strings.IndexFunc(token, func(r rune) bool {
		return !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.ContainsRune("-._~+/=", r))
	}) < 0
}

func (c *igdbClient) post(ctx context.Context, endpoint, contentType, body, token string, maxBytes int64, result any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return 0, errIGDBUnavailable
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", contentType)
	if token != "" {
		req.Header.Set("Client-ID", c.clientID)
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, errIGDBUnavailable
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return res.StatusCode, errIGDBUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if ctx.Err() != nil {
		return res.StatusCode, ctx.Err()
	}
	if err != nil || int64(len(data)) > maxBytes || !utf8.Valid(data) || json.Unmarshal(data, result) != nil {
		return res.StatusCode, errIGDBUnavailable
	}
	return res.StatusCode, nil
}

func (c *igdbClient) lookup(ctx context.Context, platform, id string) (metadataRecord, error) {
	platformIDs := igdbPlatforms(platform)
	gameID := parseIGDBID(id)
	if len(platformIDs) == 0 || gameID == 0 {
		return metadataRecord{}, nil
	}
	body := igdbFields + fmt.Sprintf("where id = %d & %s; limit 1;", gameID, igdbPlatformFilter(platformIDs))
	rows, err := c.games(ctx, body, 1)
	if err != nil {
		return metadataRecord{}, err
	}
	if len(rows) == 1 && rows[0].ID == gameID {
		return rows[0].record(platform, platformIDs), nil
	}
	return metadataRecord{}, nil
}

func validIGDBID(id string) bool { return parseIGDBID(id) > 0 }

func parseIGDBID(id string) int64 {
	digits, ok := strings.CutPrefix(id, "igdb-")
	if !ok || len(digits) == 0 || len(digits) > 19 || digits[0] < '1' || digits[0] > '9' {
		return 0
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0
	}
	return n
}
