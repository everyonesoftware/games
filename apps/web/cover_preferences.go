package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
)

const (
	coverPreferencesFormat   = 1
	maxCoverPreferencesBytes = 4 << 20
	maxCoverPreferenceURLs   = 8
	maxCoverPreferenceURL    = 2048
	maxCoverPreferenceBody   = 128 << 10
	maxCoverRevision         = 1<<53 - 1 // JavaScript's largest exact integer.
)

var errCoverPreferences = errors.New("invalid cover preferences store")

type coverPreference struct {
	Selected string   `json:"selected"`
	URLs     []string `json:"urls"`
	Revision uint64   `json:"revision"`
}

func defaultCoverPreference() coverPreference {
	return coverPreference{Selected: "automatic", URLs: []string{}}
}

type coverPreferencesData struct {
	Format       int                        `json:"format"`
	Owner        string                     `json:"owner"`
	LastRevision uint64                     `json:"lastRevision"`
	Games        map[string]coverPreference `json:"games"`
}

func coverPreferencesFilename(owner string) string {
	return artworkPreferencesFilename(owner, boxArt)
}

func (kind artworkKind) preferencesResource() string {
	if kind == backgroundArt {
		return "background-preferences"
	}
	return "cover-preferences"
}

func artworkPreferencesFilename(owner string, kind artworkKind) string {
	// Use the immutable canonical username from the resolved account, never
	// a request-supplied owner or a raw username as a path component.
	hash := sha256.Sum256([]byte(owner))
	return kind.preferencesResource() + "-" + hex.EncodeToString(hash[:]) + ".json"
}

type coverPreferenceStore struct {
	accounts *accountStore
	covers   *coverStore
	kind     artworkKind
	mu       sync.Mutex
	// A publication may already be visible after a failed directory sync.
	// Confirm it before exposing that owner's revision, without blocking other owners' reads.
	needsSync map[string]bool
}

func (s *coverPreferenceStore) routes(mux *http.ServeMux) {
	path := "/api/v1/" + s.kind.preferencesResource()
	if s.kind == boxArt {
		mux.HandleFunc("GET "+path, s.serve)
	}
	mux.HandleFunc("GET "+path+"/{id}", s.serve)
	mux.HandleFunc("PUT "+path+"/{id}", s.serve)
}

func (s *coverPreferenceStore) serve(w http.ResponseWriter, r *http.Request) {
	// authGate validates supplied bindings and requires them for writes. The
	// browser-only reads also require the binding to be present.
	if r.Header.Get(sessionHeader) == "" {
		apiFailure(w, http.StatusUnauthorized, "authentication_required")
		return
	}
	if r.Method == http.MethodHead {
		w.Header().Set("Allow", "GET")
		if r.PathValue("id") != "" {
			w.Header().Set("Allow", "GET, PUT")
		}
		apiFailure(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	id := r.PathValue("id")
	var update coverPreference
	if r.Method == http.MethodPut {
		var input struct {
			Selected string   `json:"selected"`
			URLs     []string `json:"urls"`
			Revision *uint64  `json:"revision"`
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxCoverPreferenceBody))
		if err != nil || !strictAccountJSON(body, &input) || input.Revision == nil {
			apiFailure(w, http.StatusBadRequest, "invalid_request")
			return
		}
		update = coverPreference{input.Selected, input.URLs, *input.Revision}
		if !update.valid() {
			apiFailure(w, http.StatusBadRequest, "invalid_request")
			return
		}
	}
	// The transaction is serialized, but response writes stay outside the lock.
	status, payload := s.access(w.Header(), r, id, update)
	sendJSON(w, status, payload)
}

func coverPreferenceError(status int, code string) (int, any) {
	return status, map[string]string{"error": code}
}

func (s *coverPreferenceStore) access(header http.Header, r *http.Request, id string, update coverPreference) (int, any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Revalidate after reading the request body and waiting for other edits.
	session, ok := s.accounts.resolve(r)
	if !ok {
		return coverPreferenceError(http.StatusUnauthorized, "authentication_required")
	}
	if id != "" && !s.hasGame(id) {
		return coverPreferenceError(http.StatusNotFound, "cover_not_found")
	}
	root, err := s.accounts.openDirectory()
	if err != nil {
		return coverPreferenceError(http.StatusServiceUnavailable, "cover_unavailable")
	}
	defer root.Close()
	owner := session.Username
	filename := artworkPreferencesFilename(owner, s.kind)
	state, exists, err := readCoverPreferences(root, filename, owner)
	if err != nil {
		return coverPreferenceError(http.StatusServiceUnavailable, "cover_unavailable")
	}
	if s.needsSync[owner] {
		if err := s.accounts.syncDir(root); err != nil {
			return coverPreferenceError(http.StatusServiceUnavailable, "cover_unavailable")
		}
		delete(s.needsSync, owner)
	}
	games := state.Games
	if r.Method == http.MethodGet {
		// A missing preference still comes from an ordered owner snapshot.
		header.Set("X-Games-Cover-Revision", strconv.FormatUint(state.LastRevision, 10))
	}
	if id == "" {
		return http.StatusOK, struct {
			Games map[string]coverPreference `json:"games"`
		}{games}
	}
	current, ok := games[id]
	if !ok {
		current = defaultCoverPreference()
	}
	if r.Method == http.MethodGet {
		return http.StatusOK, current
	}
	if update.Revision != current.Revision {
		return coverPreferenceError(http.StatusConflict, "cover_conflict")
	}
	if state.LastRevision == maxCoverRevision {
		return coverPreferenceError(http.StatusServiceUnavailable, "cover_unavailable")
	}
	// Never reuse a nonzero revision, even if its game was reclaimed and returned.
	state.LastRevision++
	update.Revision = state.LastRevision
	games[id] = update
	data, err := json.Marshal(state)
	if err != nil {
		return coverPreferenceError(http.StatusServiceUnavailable, "cover_unavailable")
	}
	// Use the same latest confirmed full catalog to validate the target and any
	// evictions, and keep it stable until the atomic publication completes.
	s.covers.mu.Lock()
	defer s.covers.mu.Unlock()
	catalog := s.covers.games
	if _, ok := catalog[id]; !ok {
		return coverPreferenceError(http.StatusNotFound, "cover_not_found")
	}
	if len(games) > maxGames || len(data) > maxCoverPreferencesBytes {
		if !reclaimCoverPreferences(games, catalog, len(data)) {
			return coverPreferenceError(http.StatusServiceUnavailable, "cover_unavailable")
		}
		data, err = json.Marshal(state)
		if err != nil || len(data) > maxCoverPreferencesBytes {
			return coverPreferenceError(http.StatusServiceUnavailable, "cover_unavailable")
		}
	}
	if _, ok := s.accounts.resolve(r); !ok {
		return coverPreferenceError(http.StatusUnauthorized, "authentication_required")
	}
	published, err := writeAccountFile(root, filename, data, !exists, s.accounts.syncDir)
	if err != nil {
		if published {
			if s.needsSync == nil {
				s.needsSync = make(map[string]bool)
			}
			s.needsSync[owner] = true
		}
		return coverPreferenceError(http.StatusServiceUnavailable, "cover_unavailable")
	}
	return http.StatusOK, update
}

func (s *coverPreferenceStore) hasGame(id string) bool {
	s.covers.mu.Lock()
	defer s.covers.mu.Unlock()
	_, ok := s.covers.games[id]
	return ok
}

func reclaimCoverPreferences(games map[string]coverPreference, catalog map[string]game, size int) bool {
	// Absence can be temporary. Leave historical records alone until a save
	// needs room, then remove only as many absent records as needed, oldest first.
	var absent []string
	for id := range games {
		if _, exists := catalog[id]; !exists {
			absent = append(absent, id)
		}
	}
	sort.Slice(absent, func(i, j int) bool {
		a, b := games[absent[i]].Revision, games[absent[j]].Revision
		return a < b || a == b && absent[i] < absent[j]
	})
	for _, id := range absent {
		value, err := json.Marshal(games[id])
		if err != nil {
			return false
		}
		// IDs are safe ASCII and the write target stays in the map. Each removal
		// therefore saves the encoded value, ID, two quotes, colon and one comma.
		size -= len(value) + len(id) + 4
		delete(games, id)
		if len(games) <= maxGames && size <= maxCoverPreferencesBytes {
			return true
		}
	}
	return false
}

func readCoverPreferences(root *os.Root, filename, owner string) (coverPreferencesData, bool, error) {
	var state coverPreferencesData
	info, err := root.Lstat(filename)
	if errors.Is(err, os.ErrNotExist) {
		return coverPreferencesData{Format: coverPreferencesFormat, Owner: owner, Games: make(map[string]coverPreference)}, false, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > maxCoverPreferencesBytes {
		return state, false, errCoverPreferences
	}
	f, err := root.Open(filename)
	if err != nil {
		return state, false, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return state, false, errCoverPreferences
	}
	data, err := io.ReadAll(io.LimitReader(f, maxCoverPreferencesBytes+1))
	if err != nil || len(data) > maxCoverPreferencesBytes || !strictAccountJSON(data, &state) ||
		state.Format != coverPreferencesFormat || state.Owner != owner ||
		state.LastRevision == 0 || state.LastRevision > maxCoverRevision || state.Games == nil || len(state.Games) > maxGames {
		return state, false, errCoverPreferences
	}
	for id, preference := range state.Games {
		if !validCoverPreferenceID(id) || preference.Revision == 0 || preference.Revision > state.LastRevision || !preference.valid() {
			return state, false, errCoverPreferences
		}
	}
	return state, true, nil
}

func validCoverPreferenceID(id string) bool {
	hash := strings.TrimPrefix(id, "upload-")
	return len(hash) == 64 && !strings.ContainsFunc(hash, func(c rune) bool {
		return !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F')
	})
}

func (p coverPreference) valid() bool {
	if p.Revision > maxCoverRevision || p.URLs == nil || len(p.URLs) > maxCoverPreferenceURLs {
		return false
	}
	for i, link := range p.URLs {
		if !validCoverPreferenceURL(link) || slices.Contains(p.URLs[:i], link) {
			return false
		}
	}
	switch p.Selected {
	case "automatic", "suggestion:usa", "suggestion:world", "suggestion:europe", "suggestion:japan":
		return true
	default:
		link, ok := strings.CutPrefix(p.Selected, "url:")
		return ok && slices.Contains(p.URLs, link)
	}
}

// The browser submits a serialized HTTPS URL, not the raw text field. Do not
// trim or rewrite a selection independently of the exact stored list member.
func validCoverPreferenceURL(link string) bool {
	if len(link) > maxCoverPreferenceURL || !strings.HasPrefix(link, "https://") ||
		strings.ContainsFunc(link, func(c rune) bool { return c <= ' ' || c >= 127 || c == '\\' }) {
		return false
	}
	u, err := url.Parse(link)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.HasSuffix(u.Host, ":") {
		return false
	}
	// Reject malformed escapes even in the query (which url.Parse keeps raw).
	if _, err := url.PathUnescape(link); err != nil {
		return false
	}
	if port := u.Port(); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return false
		}
	}
	host := u.Hostname()
	if strings.HasPrefix(u.Host, "[") {
		ip, err := netip.ParseAddr(host)
		return err == nil && ip.Is6() && ip.Zone() == ""
	}
	return !strings.ContainsFunc(host, func(c rune) bool {
		return !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_')
	})
}
