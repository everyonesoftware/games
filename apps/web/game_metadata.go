package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxMetadataBytes       = 1 << 20
	maxMetadataDescription = 8192
	maxMetadataTitle       = 960
	maxMetadataLabel       = 128
	maxMetadataDeveloper   = 256
	maxMetadataList        = 32
)

type gameDetails struct {
	MatchedTitle string        `json:"matchedTitle,omitempty"`
	Source       string        `json:"source,omitempty"`
	Description  string        `json:"description,omitempty"`
	Platforms    []string      `json:"platforms,omitempty"`
	Releases     []gameRelease `json:"releases,omitempty"`
	Developer    string        `json:"developer,omitempty"`
}

type gameRelease struct {
	Label string `json:"label"`
	Date  string `json:"date"`
}

type gameMetadataKey struct {
	platform string
	title    string
}

type gameMetadataStore struct {
	database       *metadataDatabase
	igdb           atomic.Pointer[igdbConnection]
	igdbPending    *igdbConnection // protected by accountStore.mu; not yet directory-synced
	matches        gameMatchStore
	unavailable    bool
	initialCatalog func() ([]game, error)
	initialize     sync.Once
	sequence       atomic.Uint64
	mu             sync.RWMutex
	published      uint64
	games          map[string]game
}

func newGameMetadataStore(path string, fullCatalog func() ([]game, error)) *gameMetadataStore {
	s := &gameMetadataStore{initialCatalog: fullCatalog}
	if path != "" {
		var err error
		s.database, err = readGameMetadata(path)
		if err != nil {
			s.unavailable = true
			log.Print("Games metadata unavailable: check GAMES_METADATA_FILE")
		}
	}
	return s
}

func readGameMetadata(path string) (*metadataDatabase, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxMetadataBytes {
		return nil, errors.New("metadata must be a regular file of at most 1 MiB")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxMetadataBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxMetadataBytes || !utf8.Valid(data) {
		return nil, errors.New("metadata must be UTF-8 and at most 1 MiB")
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(data, &entries); err != nil || entries == nil || len(entries) > maxGames {
		return nil, errors.New("metadata must be one bounded JSON array")
	}
	db := &metadataDatabase{records: make(map[string]metadataRecord, len(entries))}
	for _, raw := range entries {
		var record metadataRecord
		if err := decodeMetadataObject(raw, map[string]any{
			"id": &record.ID, "platform": &record.key.platform, "title": &record.key.title,
			"description": &record.details.Description, "platforms": &record.details.Platforms,
			"releases": &record.details.Releases, "developer": &record.details.Developer,
		}); err != nil {
			return nil, err
		}
		if !validMetadataEntry(record.key, record.details) || !db.add(record) {
			return nil, errors.New("invalid metadata entry")
		}
	}
	db.index()
	return db, nil
}

// Unlike decoding into a struct, this enforces exact field names and rejects
// duplicate and null fields rather than silently applying the last value.
func decodeMetadataObject(data []byte, fields map[string]any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return errors.New("expected a metadata object")
	}
	for decoder.More() {
		token, err := decoder.Token()
		name, ok := token.(string)
		target, allowed := fields[name]
		if err != nil || !ok || !allowed {
			return errors.New("unknown or duplicate metadata field")
		}
		delete(fields, name)
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil || bytes.Equal(raw, []byte("null")) {
			return errors.New("expected a non-null metadata field")
		}
		if err := json.Unmarshal(raw, target); err != nil {
			return err
		}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return errors.New("invalid metadata object")
	}
	return nil
}

func (r *gameRelease) UnmarshalJSON(data []byte) error {
	return decodeMetadataObject(data, map[string]any{"label": &r.Label, "date": &r.Date})
}

func validMetadataEntry(key gameMetadataKey, value gameDetails) bool {
	knownPlatform := false
	for _, p := range platforms {
		knownPlatform = knownPlatform || p == key.platform
	}
	if !knownPlatform || !validMetadataText(key.title, maxMetadataTitle, false) ||
		(value.Description != "" && !validMetadataText(value.Description, maxMetadataDescription, true)) ||
		(value.Developer != "" && !validMetadataText(value.Developer, maxMetadataDeveloper, false)) ||
		len(value.Platforms) > maxMetadataList || len(value.Releases) > maxMetadataList {
		return false
	}
	for _, platform := range value.Platforms {
		if !validMetadataText(platform, maxMetadataLabel, false) {
			return false
		}
	}
	for _, release := range value.Releases {
		if !validMetadataText(release.Label, maxMetadataLabel, false) || len(release.Date) != len(time.DateOnly) {
			return false
		}
		date, err := time.Parse(time.DateOnly, release.Date)
		if err != nil || date.Year() == 0 || date.Format(time.DateOnly) != release.Date {
			return false
		}
	}
	return true
}

func validMetadataText(s string, maxBytes int, multiline bool) bool {
	return len(s) <= maxBytes && strings.TrimSpace(s) != "" && strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\r' || r == '	'))
	}) < 0
}

func (s *gameMetadataStore) publishCatalog(generation uint64, games []game) {
	snapshot := make(map[string]game, len(games))
	for _, g := range games {
		snapshot[g.ID] = g
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Overlapping library reads can finish out of order.
	if generation > s.published {
		s.published = generation
		s.games = snapshot
	}
}

func (s *gameMetadataStore) catalogGame(id string) (item game, known, ready bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	item, known = s.games[id]
	return item, known, s.games != nil
}

func (s *gameMetadataStore) serve(w http.ResponseWriter, r *http.Request, accounts *accountStore) {
	// authGate validates the cookie and rejects incorrect or duplicate bindings.
	if r.Header.Get(sessionHeader) == "" {
		apiFailure(w, http.StatusUnauthorized, "authentication_required")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPut {
		w.Header().Set("Allow", "GET")
		apiFailure(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	id := r.PathValue("id")
	item, known, ready := s.catalogGame(id)
	if !ready {
		// A direct link can arrive before /library. Allow at most one fallback
		// scan; a failed bootstrap can recover on a later full library read.
		s.initialize.Do(func() {
			generation := s.sequence.Add(1)
			if _, _, ready := s.catalogGame(id); ready {
				return
			}
			games, err := s.initialCatalog()
			if err != nil {
				return
			}
			if _, err := catalogBody(games); err == nil {
				s.publishCatalog(generation, games)
			}
		})
		item, known, ready = s.catalogGame(id)
	}
	account, ok := accounts.resolve(r)
	if !ok {
		apiFailure(w, http.StatusUnauthorized, "authentication_required")
		return
	}
	if !ready {
		apiFailure(w, http.StatusServiceUnavailable, "library_unavailable")
		return
	}
	if !known {
		apiFailure(w, http.StatusNotFound, "game_not_found")
		return
	}
	if r.Method == http.MethodPut {
		s.saveMatch(w, r, accounts, account, item)
		return
	}
	if r.PathValue("action") == "matches" {
		source := r.URL.Query().Get("source")
		if source != "" && source != igdbSource {
			apiFailure(w, http.StatusBadRequest, "invalid_source")
			return
		}
		if source == igdbSource && !account.CanUpload {
			apiFailure(w, http.StatusForbidden, "upload_forbidden")
			return
		}
		s.searchMatches(w, r, item, source == igdbSource)
		return
	}

	detail, match := s.matchedDetails(item)
	client := s.onlineClient()
	if s.unavailable && client == nil && match.Online == nil {
		apiFailure(w, http.StatusServiceUnavailable, "metadata_unavailable")
		return
	}
	if s.identifyAvailable(client) && account.CanUpload {
		w.Header().Set("X-Games-Identify", "1")
		if client != nil {
			w.Header().Set("X-Games-Identify-Source", igdbSource)
		}
	}
	if match.ID != "" && r.URL.Query().Get("match") == "1" {
		w.Header().Set("X-Games-Match-Id", match.ID)
		if match.Online != nil {
			w.Header().Set("X-Games-Match-Source", igdbSource)
		}
		if match.Operation != "" {
			w.Header().Set("X-Games-Match-Operation", match.Operation)
		}
		if detail.MatchedTitle == "" {
			detail.MatchedTitle = item.Title
		}
	}
	sendJSON(w, http.StatusOK, detail)
}
