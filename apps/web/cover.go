package main

import (
	"bytes"
	"container/list"
	"context"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const maxCoverBytes = 1 << 20
const maxCoverCacheBytes = 32 << 20

var coverSystems = map[string]string{
	"nes":  "Nintendo_-_Nintendo_Entertainment_System",
	"snes": "Nintendo_-_Super_Nintendo_Entertainment_System",
	"psx":  "Sony_-_PlayStation",
	"gba":  "Nintendo_-_Game_Boy_Advance",
}

// Follow Libretro's Named_Boxarts filename rules.
var coverFilename = strings.NewReplacer("&", "_", "*", "_", "/", "_", ":", "_", "`", "_", "<", "_", ">", "_", "?", "_", "\\", "_", "|", "_")
var coverDisc = regexp.MustCompile(`(?i) \(Disc [1-9][0-9]*\)$`)

func coverNames(g game) []string {
	title := coverFilename.Replace(g.Title)
	names := []string{title}
	if g.Platform == "psx" {
		if base := coverDisc.ReplaceAllString(title, ""); base != title && base != "" {
			names = append(names, base)
			title = base
		}
	}
	// Bare titles may omit a region. Never replace an explicit region or
	// arbitrary edition tag, or do a fuzzy substring match against sequels.
	if !strings.HasSuffix(title, ")") && !strings.HasSuffix(title, "]") {
		for _, region := range []string{"USA", "World", "Europe"} {
			names = append(names, title+" ("+region+")")
		}
	}
	return names
}

type coverResult struct {
	game    game
	png     []byte
	status  int
	expires time.Time
}

type coverStore struct {
	client   *http.Client
	slots    chan struct{}
	requests chan struct{}
	mu       sync.Mutex
	games    map[string]game
	cache    map[game]*list.Element
	lru      list.List
	bytes    int
	active   map[game]chan struct{}
}

func newCoverStore() *coverStore {
	return &coverStore{
		client:   &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		slots:    make(chan struct{}, 4),
		requests: make(chan struct{}, 32),
		cache:    make(map[game]*list.Element),
		active:   make(map[game]chan struct{}),
	}
}

func (s *coverStore) setCatalog(games []game) {
	snapshot := make(map[string]game, len(games))
	for _, g := range games {
		snapshot[g.ID] = g
	}
	s.mu.Lock()
	s.games = snapshot
	s.mu.Unlock()
}

func (s *coverStore) serve(w http.ResponseWriter, r *http.Request, accounts *accountStore) {
	if r.Header.Get(sessionHeader) == "" {
		apiFailure(w, 401, "authentication_required")
		return
	}
	id := r.PathValue("id")
	s.mu.Lock()
	g, known := s.games[id]
	s.mu.Unlock()
	if !known {
		apiFailure(w, 404, "cover_not_found")
		return
	}
	if r.Method == http.MethodHead {
		w.Header().Set("Allow", "GET")
		apiFailure(w, 405, "method_not_allowed")
		return
	}
	select {
	case s.requests <- struct{}{}:
		defer func() { <-s.requests }()
	default:
		apiFailure(w, 503, "cover_unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	result := s.get(ctx, g)
	// An upstream request may outlive the signed-in session or catalog item.
	if _, ok := accounts.resolve(r); !ok {
		apiFailure(w, 401, "authentication_required")
		return
	}
	s.mu.Lock()
	current := s.games[id] == g
	s.mu.Unlock()
	if !current || result.status == 404 {
		apiFailure(w, 404, "cover_not_found")
		return
	}
	if result.status != 200 {
		apiFailure(w, 503, "cover_unavailable")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	_, _ = w.Write(result.png)
}

func (s *coverStore) get(ctx context.Context, g game) coverResult {
	for ctx.Err() == nil {
		s.mu.Lock()
		if entry := s.cache[g]; entry != nil {
			result := entry.Value.(coverResult)
			if time.Now().Before(result.expires) {
				s.lru.MoveToFront(entry)
				s.mu.Unlock()
				return result
			}
			s.evict(entry)
		}
		done, pending := s.active[g]
		if !pending {
			done = make(chan struct{})
			s.active[g] = done
		}
		s.mu.Unlock()
		if pending {
			select {
			case <-done:
			case <-ctx.Done():
			}
			continue
		}

		result := coverResult{game: g, status: 503}
		select {
		case s.slots <- struct{}{}:
			fetchCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			result = s.download(fetchCtx, g)
			cancel()
			<-s.slots
		case <-ctx.Done():
		}
		s.mu.Lock()
		if ctx.Err() == nil && !result.expires.IsZero() {
			s.cache[g] = s.lru.PushFront(result)
			s.bytes += len(result.png)
			for s.bytes > maxCoverCacheBytes || s.lru.Len() > maxGames {
				s.evict(s.lru.Back())
			}
		}
		delete(s.active, g)
		close(done)
		s.mu.Unlock()
		return result
	}
	return coverResult{status: 503}
}

// Called under mu.
func (s *coverStore) evict(entry *list.Element) {
	result := entry.Value.(coverResult)
	s.bytes -= len(result.png)
	delete(s.cache, result.game)
	s.lru.Remove(entry)
}

func (s *coverStore) download(ctx context.Context, g game) coverResult {
	result := coverResult{game: g, status: 404, expires: time.Now().Add(6 * time.Hour)}
	system, supported := coverSystems[g.Platform]
	if !supported {
		return result
	}
	base := "https://raw.githubusercontent.com/libretro-thumbnails/" + system + "/master/Named_Boxarts/"
	for _, title := range coverNames(g) {
		data, status := s.fetchPNG(ctx, base, title+".png", true)
		switch status {
		case 200:
			result.png, result.status, result.expires = data, 200, time.Now().Add(24*time.Hour)
			return result
		case 404:
			continue
		default:
			result.status, result.expires = 503, time.Now().Add(time.Minute)
			return result
		}
	}
	return result
}

func (s *coverStore) fetchPNG(ctx context.Context, base, filename string, allowAlias bool) ([]byte, int) {
	// Filenames can only occupy a single escaped segment below Named_Boxarts.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+url.PathEscape(filename), nil)
	if err != nil {
		return nil, 503
	}
	res, err := s.client.Do(req)
	if err != nil {
		return nil, 503
	}
	defer res.Body.Close()
	if res.StatusCode == 404 {
		return nil, 404
	}
	if res.StatusCode != 200 || res.ContentLength > maxCoverBytes {
		return nil, 503
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxCoverBytes+1))
	if err != nil || len(data) > maxCoverBytes {
		return nil, 503
	}
	// GitHub Raw returns a repository symlink as plain text, e.g. a disc's
	// cover pointing to the same edition's box art. Allow one local hop only.
	if allowAlias && strings.SplitN(res.Header.Get("Content-Type"), ";", 2)[0] == "text/plain" && len(data) <= 255 && utf8.Valid(data) {
		alias := string(data)
		if len(alias) > len(".png") && strings.HasSuffix(alias, ".png") && alias != filename &&
			!strings.ContainsAny(alias, `/\`) && strings.IndexFunc(alias, unicode.IsControl) < 0 {
			return s.fetchPNG(ctx, base, alias, false)
		}
	}
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width < 1 || config.Height < 1 || config.Width > 2048 || config.Height > 2048 {
		return nil, 503
	}
	if _, err := png.Decode(bytes.NewReader(data)); err != nil {
		return nil, 503
	}
	return data, 200
}
