package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const matchFile = "game-matches.json"
const maxSavedMatches = maxGames * 4
const maxSavedMatchBytes = 32 << 20
const igdbSource = "IGDB"

var metadataID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)
var matchOperation = regexp.MustCompile(`^[a-f0-9]{32}$`)
var metadataGameID = regexp.MustCompile(`^(upload-)?[a-f0-9]{64}$`)
var revisionSuffix = regexp.MustCompile(`(?i) \((?:rev|disc) [A-Za-z0-9.]+\)$`)

type metadataRecord struct {
	ID             string
	key            gameMetadataKey
	details        gameDetails
	keywords       string
	primaryRelease *gameRelease // IGDB can identify compatible releases by platform ID.
}

type metadataDatabase struct {
	records map[string]metadataRecord
	ordered []metadataRecord
	byTitle map[gameMetadataKey][]metadataRecord
}

func (db *metadataDatabase) add(record metadataRecord) bool {
	if record.ID == "" {
		h := sha256.Sum256([]byte(record.key.platform + "\x00" + record.key.title))
		record.ID = "legacy-" + hex.EncodeToString(h[:])
	}
	if _, exists := db.records[record.ID]; exists || !metadataID.MatchString(record.ID) {
		return false
	}
	var keywords strings.Builder
	keywords.WriteString(record.key.title + " " + record.details.Developer)
	for _, release := range record.details.Releases {
		keywords.WriteString(" " + release.Label + " " + release.Date)
	}
	record.keywords = searchText(keywords.String())
	db.records[record.ID] = record
	return true
}

func searchText(value string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(value), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
	}), " ")
}

func baseMetadataTitle(title string) string {
	for {
		base := revisionSuffix.ReplaceAllString(title, "")
		if base == title {
			return title
		}
		title = base
	}
}

func (db *metadataDatabase) index() {
	db.byTitle = make(map[gameMetadataKey][]metadataRecord)
	for _, rec := range db.records {
		key := gameMetadataKey{rec.key.platform, baseMetadataTitle(rec.key.title)}
		db.byTitle[key] = append(db.byTitle[key], rec)
		db.ordered = append(db.ordered, rec)
	}
	sort.Slice(db.ordered, func(i, j int) bool {
		a, b := db.ordered[i], db.ordered[j]
		if a.key.title != b.key.title {
			return a.key.title < b.key.title
		}
		return a.ID < b.ID
	})
}

func (db *metadataDatabase) automatic(key gameMetadataKey) (metadataRecord, bool) {
	candidates := db.byTitle[gameMetadataKey{key.platform, baseMetadataTitle(key.title)}]
	var exact metadataRecord
	for _, candidate := range candidates {
		if candidate.key.title != key.title {
			continue
		}
		if exact.ID != "" {
			return metadataRecord{}, true
		}
		exact = candidate
	}
	if exact.ID != "" {
		return exact, false
	}
	// Never substitute one explicitly tagged release for another, even if
	// there is only one entry with this base title.
	if len(candidates) == 1 && candidates[0].key.title == baseMetadataTitle(key.title) {
		return candidates[0], false
	}
	return metadataRecord{}, len(candidates) > 1
}

type gameMatchStore struct {
	mu          sync.RWMutex
	saved       map[string]matchSelection
	unavailable bool
}

type matchSelection struct {
	ID        string        `json:"matchId"`
	Operation string        `json:"operation,omitempty"`
	Online    *igdbSnapshot `json:"igdb,omitempty"`
}

type igdbSnapshot struct {
	Platform string      `json:"platform"`
	Details  gameDetails `json:"details"`
}

func (m matchSelection) valid() bool {
	return metadataID.MatchString(m.ID) && (m.Operation == "" || matchOperation.MatchString(m.Operation)) &&
		(m.Online == nil || validIGDBID(m.ID) && m.Online.Details.Source == igdbSource &&
			validMetadataEntry(gameMetadataKey{m.Online.Platform, m.Online.Details.MatchedTitle}, m.Online.Details))
}

func (s *gameMetadataStore) loadMatches(accounts *accountStore) {
	if accounts == nil {
		return
	}
	root, err := accounts.openDirectory()
	if err == nil {
		defer root.Close()
		var saved map[string]matchSelection
		saved, err = readSavedMatches(root)
		if err == nil && saved != nil {
			err = accounts.syncDir(root)
		}
		if err == nil {
			s.matches.saved = saved
		}
	}
	if err != nil {
		s.matches.unavailable = true
		log.Print("Games match selections unavailable: check the account volume")
	}
}

func readSavedMatches(root *os.Root) (map[string]matchSelection, error) {
	info, err := root.Lstat(matchFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > maxSavedMatchBytes {
		return nil, errAccountConfig
	}
	f, err := root.Open(matchFile)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errAccountConfig
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSavedMatchBytes+1))
	var saved map[string]matchSelection
	if err != nil || len(data) > maxSavedMatchBytes || !utf8.Valid(data) || json.Unmarshal(data, &saved) != nil || saved == nil || len(saved) > maxSavedMatches {
		return nil, errAccountConfig
	}
	for gameID, selection := range saved {
		if !metadataGameID.MatchString(gameID) || !selection.valid() {
			return nil, errAccountConfig
		}
	}
	return saved, nil
}

func (s *gameMetadataStore) matchedDetails(item game) (gameDetails, matchSelection) {
	s.matches.mu.RLock()
	selected := s.matches.saved[item.ID]
	s.matches.mu.RUnlock()
	if selected.Online != nil && selected.Online.Platform == item.Platform {
		return selected.Online.Details, selected
	}
	if s.database == nil {
		return gameDetails{}, matchSelection{}
	}
	for _, selection := range []matchSelection{selected, {ID: item.importMatch}} {
		if record, ok := s.database.records[selection.ID]; selection.Online == nil && ok && record.key.platform == item.Platform {
			data := record.details
			data.MatchedTitle = record.key.title
			return data, selection
		}
	}
	record, _ := s.database.automatic(gameMetadataKey{item.Platform, item.Title})
	data := record.details
	if record.ID != "" && record.key.title != item.Title {
		data.MatchedTitle = record.key.title
	}
	return data, matchSelection{ID: record.ID}
}

type matchCandidate struct {
	ID             string        `json:"id"`
	Title          string        `json:"title"`
	Developer      string        `json:"developer,omitempty"`
	Releases       []gameRelease `json:"releases,omitempty"`
	PrimaryRelease *gameRelease  `json:"primaryRelease,omitempty"`
	ExactTitle     bool          `json:"exactTitle,omitempty"`
}

func (s *gameMetadataStore) identifyAvailable(client *igdbClient) bool {
	return (s.database != nil || client != nil) && !s.matches.unavailable
}

func (s *gameMetadataStore) searchMatches(w http.ResponseWriter, r *http.Request, item game, online bool) {
	client := s.onlineClient()
	if online && client == nil || !online && s.database == nil {
		apiFailure(w, 503, "metadata_unavailable")
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if !validSearchQuery(query) {
		apiFailure(w, 400, "invalid_query")
		return
	}
	_, current := s.matchedDetails(item)
	result := matchResults{Matches: make([]matchCandidate, 0)}
	if (current.Online != nil) == online {
		result.Current = current.ID
	}
	if online {
		records, more, err := client.search(r.Context(), item.Platform, query)
		if err != nil {
			apiFailure(w, http.StatusBadGateway, "igdb_unavailable")
			return
		}
		result.Source, result.More = igdbSource, more
		for _, record := range records {
			result.Matches = append(result.Matches, record.searchSummary(query, true))
		}
	} else {
		s.database.search(item.Platform, query, &result)
	}
	sendJSON(w, 200, result)
}

type matchResults struct {
	Source    string           `json:"source,omitempty"`
	Current   string           `json:"current"`
	Matches   []matchCandidate `json:"matches"`
	More      bool             `json:"more"`
	Suggested *matchCandidate  `json:"suggested,omitempty"`
	Ambiguous bool             `json:"ambiguous,omitempty"`
}

func (rec metadataRecord) summary() matchCandidate {
	releases := rec.details.Releases
	if len(releases) > 3 {
		releases = releases[:3]
	}
	return matchCandidate{ID: rec.ID, Title: rec.key.title, Developer: rec.details.Developer, Releases: releases}
}

func exactMatchTitle(a, b string) bool {
	return strings.EqualFold(strings.Join(strings.Fields(a), " "), strings.Join(strings.Fields(b), " "))
}

func (rec metadataRecord) searchSummary(query string, online bool) matchCandidate {
	candidate := rec.summary()
	candidate.Releases = rec.details.Releases
	candidate.ExactTitle = exactMatchTitle(rec.key.title, query)
	candidate.PrimaryRelease = rec.primaryRelease
	if !online {
		for _, release := range rec.details.Releases {
			if localReleaseMatchesPlatform(release.Label, rec.key.platform) &&
				(candidate.PrimaryRelease == nil || release.Date < candidate.PrimaryRelease.Date) {
				candidate.PrimaryRelease = &release
			}
		}
	}
	return candidate
}

func localReleaseMatchesPlatform(label, platform string) bool {
	name, _, qualified := strings.Cut(label, "·")
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "nes", "nintendo entertainment system", "family computer", "famicom", "family computer (famicom)":
		return platform == "nes"
	case "snes", "super nintendo entertainment system", "super nintendo", "super famicom":
		return platform == "snes"
	case "playstation", "psx", "ps1":
		return platform == "psx"
	case "game boy advance", "gba":
		return platform == "gba"
	case "worldwide", "japan", "north america", "europe", "australia", "new zealand", "asia", "china", "south korea", "korea", "brazil", "south america", "latin america":
		// Legacy region-only labels describe the entry's assigned platform.
		return !qualified
	}
	return false
}

func (s *gameMetadataStore) validMatch(id, platform string) bool {
	if s.database == nil {
		return false
	}
	record, ok := s.database.records[id]
	return ok && record.key.platform == platform
}

func validSearchQuery(query string) bool {
	return utf8.ValidString(query) && validMetadataText(query, maxMetadataTitle, false)
}

func (s *gameMetadataStore) previewImportMatch(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(sessionHeader) == "" {
		apiFailure(w, 401, "authentication_required")
		return
	}
	if !r.Context().Value(currentSessionKey{}).(sessionView).CanUpload {
		apiFailure(w, 403, "upload_forbidden")
		return
	}
	if s.database == nil {
		apiFailure(w, 503, "metadata_unavailable")
		return
	}
	params := r.URL.Query()
	key := gameMetadataKey{params.Get("platform"), params.Get("title")}
	query := strings.TrimSpace(params.Get("q"))
	if !validImportPlatform(key.platform) || !validImportTitle(key.title) || (params.Has("q") && !validSearchQuery(query)) {
		apiFailure(w, 400, "invalid_query")
		return
	}
	record, ambiguous := s.database.automatic(key)
	result := matchResults{Current: record.ID, Ambiguous: ambiguous, Matches: make([]matchCandidate, 0)}
	if record.ID != "" {
		candidate := record.summary()
		result.Suggested = &candidate
	}
	if query != "" {
		s.database.search(key.platform, query, &result)
	}
	sendJSON(w, 200, result)
}

func (db *metadataDatabase) search(platform, query string, result *matchResults) {
	terms := strings.Fields(searchText(baseMetadataTitle(query)))
	if len(terms) == 0 {
		return
	}
	for _, exact := range []bool{true, false} {
		for _, record := range db.ordered {
			if record.key.platform != platform || exactMatchTitle(record.key.title, query) != exact {
				continue
			}
			found := true
			for _, word := range terms {
				if !strings.Contains(record.keywords, word) {
					found = false
					break
				}
			}
			if !found {
				continue
			}
			if len(result.Matches) == 30 {
				result.More = true
				return
			}
			result.Matches = append(result.Matches, record.searchSummary(query, false))
		}
	}
}

func (s *gameMetadataStore) saveMatch(w http.ResponseWriter, r *http.Request, accounts *accountStore, actor sessionView, item game) {
	if !actor.CanUpload {
		apiFailure(w, 403, "upload_forbidden")
		return
	}
	client := s.onlineClient()
	if !s.identifyAvailable(client) {
		apiFailure(w, 503, "metadata_unavailable")
		return
	}
	var request struct {
		ID        string `json:"matchId"`
		Operation string `json:"operation,omitempty"`
		Source    string `json:"source,omitempty"`
	}
	if !readAuthJSON(w, r, &request) {
		apiFailure(w, 400, "invalid_request")
		return
	}
	input := matchSelection{ID: request.ID, Operation: request.Operation}
	if !input.valid() || !metadataGameID.MatchString(item.ID) || (request.Source != "" && request.Source != igdbSource) {
		apiFailure(w, 400, "invalid_match")
		return
	}
	var record metadataRecord
	if request.Source == igdbSource {
		if client == nil {
			apiFailure(w, 503, "metadata_unavailable")
			return
		}
		if !validIGDBID(input.ID) {
			apiFailure(w, 400, "invalid_match")
			return
		}
		var err error
		record, err = client.lookup(r.Context(), item.Platform, input.ID)
		if err != nil {
			apiFailure(w, http.StatusBadGateway, "igdb_unavailable")
			return
		}
		if record.ID != "" {
			record.details.MatchedTitle = record.key.title
			record.details.Source = igdbSource
			input.Online = &igdbSnapshot{Platform: record.key.platform, Details: record.details}
		}
	} else if s.database != nil {
		record = s.database.records[input.ID]
	}
	if record.ID != input.ID || record.key.platform != item.Platform || !input.valid() {
		apiFailure(w, 400, "invalid_match")
		return
	}
	s.matches.mu.Lock()
	defer s.matches.mu.Unlock()
	root, err := accounts.openDirectory()
	if err != nil {
		apiFailure(w, 503, "match_storage_unavailable")
		return
	}
	defer root.Close()
	next := maps.Clone(s.matches.saved)
	if next == nil {
		next = make(map[string]matchSelection)
	}
	next[item.ID] = input
	if len(next) > maxSavedMatches {
		apiFailure(w, 503, "match_storage_unavailable")
		return
	}
	data, err := json.Marshal(next)
	if err != nil || len(data) > maxSavedMatchBytes {
		apiFailure(w, 503, "match_storage_unavailable")
		return
	}
	// Confirm the game stayed in the library while the request was prepared.
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.games[item.ID] != item {
		apiFailure(w, 404, "game_not_found")
		return
	}
	allowed, err := accounts.publishImport(w, r, func() error {
		_, err := writeAccountFile(root, matchFile, data, false, accounts.syncDir)
		if err == nil {
			s.matches.saved = next
		}
		return err
	})
	if !allowed {
		return
	}
	if err != nil {
		apiFailure(w, 503, "match_storage_unavailable")
		return
	}
	detail := record.details
	detail.MatchedTitle = record.key.title
	sendJSON(w, 200, detail)
}
