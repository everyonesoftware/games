package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
)

const igdbSettingsURL = "/api/v1/settings/igdb"
const igdbStorageError = "igdb_storage_unavailable"
const igdbSettingsFile = "igdb-settings.json"
const igdbSettingsFormat = 1
const igdbTempPrefix = ".igdb-settings-"
const igdbTempNonceBytes = 16

type igdbCredentials struct {
	ClientID     string `json:"clientId,omitempty"`
	ClientSecret string `json:"clientSecret,omitempty"`
}

func (c igdbCredentials) valid() bool {
	for _, value := range []string{c.ClientID, c.ClientSecret} {
		if len(value) == 0 || len(value) > 256 {
			return false
		}
		for i := range len(value) {
			if value[i] < '!' || value[i] > '~' {
				return false
			}
		}
	}
	return true
}

type igdbSettingsRecord struct {
	Format   int  `json:"format"`
	Disabled bool `json:"disabled,omitempty"`
	igdbCredentials
}

type igdbSettingsView struct {
	Configured bool   `json:"configured"`
	Source     string `json:"source"`
}

type igdbConnection struct {
	view   igdbSettingsView
	client *igdbClient
	record igdbSettingsRecord // zero until a saved record exists
}

func newIGDBConnection(source string, client *igdbClient) *igdbConnection {
	return &igdbConnection{view: igdbSettingsView{Configured: client != nil, Source: source}, client: client}
}

// Only this writer uses the reserved IGDB stage filename format. Never scavenge
// the shared account writer's temporary files, even for older IGDB writes.
func cleanIGDBStages(root *os.Root) (bool, error) {
	dir, err := root.Open(".")
	if err != nil {
		return false, err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return false, err
	}
	removed := false
	for _, name := range names {
		suffix, ok := strings.CutPrefix(name, igdbTempPrefix)
		if !ok || len(suffix) != hex.EncodedLen(igdbTempNonceBytes) || strings.ToLower(suffix) != suffix {
			continue
		}
		if _, err := hex.DecodeString(suffix); err != nil {
			continue
		}
		info, err := root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		// A crash before chmod completes may leave a more restrictive mode.
		if !info.Mode().IsRegular() || info.Mode().Perm()&^0600 != 0 {
			continue
		}
		if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		removed = true
	}
	return removed, nil
}

func loadIGDBConnection(accounts *accountStore, transport http.RoundTripper) *igdbConnection {
	if accounts == nil {
		return nil
	}
	root, err := accounts.openDirectory()
	if err != nil {
		return nil
	}
	defer root.Close()
	removed, err := cleanIGDBStages(root)
	if err != nil {
		log.Print("Games IGDB settings unavailable: could not clean staged settings files")
		return nil
	}
	record, err := readIGDBSettingsRecord(root)
	if err != nil || accounts.validateDirectoryPath() != nil {
		// An unreadable or corrupt saved record does not reactivate the legacy credentials.
		log.Print("Games IGDB settings unavailable: check the saved settings file and mode 0600")
		return nil
	}
	// A previous process may have exited between rename and directory sync.
	if removed || record.Format != 0 {
		if err := accounts.syncDir(root); err != nil || accounts.validateIGDBRecord(root, record) != nil {
			log.Print("Games IGDB settings unavailable: could not confirm durable settings storage")
			return nil
		}
	}
	if record.Format == 0 {
		clientID := strings.TrimSpace(os.Getenv("GAMES_IGDB_CLIENT_ID"))
		clientSecret := strings.TrimSpace(os.Getenv("GAMES_IGDB_CLIENT_SECRET"))
		if client := newIGDBClient(clientID, clientSecret, transport); client != nil {
			return newIGDBConnection("environment", client)
		}
		if (clientID == "") != (clientSecret == "") {
			log.Print("Games IGDB environment fallback requires both credentials")
		}
		return newIGDBConnection("none", nil)
	}
	if record.Disabled {
		connection := newIGDBConnection("none", nil)
		connection.record = record
		return connection
	}
	connection := newIGDBConnection("saved", newIGDBClient(record.ClientID, record.ClientSecret, transport))
	connection.record = record
	return connection
}

func readIGDBSettingsRecord(root *os.Root) (igdbSettingsRecord, error) {
	data, err := readPrivateAccountFile(root, igdbSettingsFile, authBodyLimit)
	if errors.Is(err, os.ErrNotExist) {
		return igdbSettingsRecord{}, nil
	}
	var record igdbSettingsRecord
	if err != nil || !strictAccountJSON(data, &record) || record.Format != igdbSettingsFormat {
		return igdbSettingsRecord{}, errAccountConfig
	}
	if record.Disabled && record.igdbCredentials == (igdbCredentials{}) || !record.Disabled && record.igdbCredentials.valid() {
		return record, nil
	}
	return igdbSettingsRecord{}, errAccountConfig
}

func (s *accountStore) validateIGDBRecord(root *os.Root, expected igdbSettingsRecord) error {
	if record, err := readIGDBSettingsRecord(root); err != nil || record != expected {
		return errAccountConfig
	}
	return s.validateDirectoryPath()
}

func (s *gameMetadataStore) onlineClient() *igdbClient {
	if connection := s.igdb.Load(); connection != nil {
		return connection.client
	}
	return nil
}

// The publication check holds the account lock through the write and swap so
// the authorization decision cannot race with revocation or grant changes.
func (s *accountStore) igdbSettingsAccessLocked(r *http.Request) int {
	digest, _ := sessionDigest(r)
	actor, ok := s.resolveLocked(digest)
	binding := r.Header.Values(sessionHeader)
	if !ok || len(binding) != 1 || binding[0] != actor.SessionID {
		return http.StatusUnauthorized
	}
	if !actor.Admin {
		return http.StatusForbidden
	}
	return 0
}

func denyIGDBSettings(w http.ResponseWriter, status int) {
	switch status {
	case http.StatusForbidden:
		apiFailure(w, status, "admin_required")
	case http.StatusUnauthorized:
		apiFailure(w, status, "authentication_required")
	case http.StatusConflict:
		apiFailure(w, status, "igdb_settings_changed")
	default:
		apiFailure(w, status, igdbStorageError)
	}
}

func (s *gameMetadataStore) inspectIGDBSettings(accounts *accountStore, r *http.Request, expected *igdbConnection) (*igdbConnection, int) {
	accounts.mu.Lock()
	defer accounts.mu.Unlock()
	if denied := accounts.igdbSettingsAccessLocked(r); denied != 0 {
		return nil, denied
	}
	connection := s.igdb.Load()
	if connection == nil {
		return nil, http.StatusServiceUnavailable
	}
	if expected != nil && connection != expected {
		return nil, http.StatusConflict
	}
	root, err := accounts.openDirectory()
	if err != nil {
		return nil, http.StatusServiceUnavailable
	}
	defer root.Close()
	if s.igdbPending != nil {
		if err := s.confirmPendingIGDBSettings(accounts, root); err != nil {
			return nil, http.StatusServiceUnavailable
		}
		connection = s.igdb.Load()
		if expected != nil && connection != expected {
			return nil, http.StatusConflict
		}
	} else if accounts.validateIGDBRecord(root, connection.record) != nil {
		return nil, http.StatusServiceUnavailable
	}
	return connection, 0
}

func (s *gameMetadataStore) igdbSettingsRoutes(mux *http.ServeMux, accounts *accountStore, transport http.RoundTripper) {
	serve := func(w http.ResponseWriter, r *http.Request) {
		connection, denied := s.inspectIGDBSettings(accounts, r, nil)
		if denied != 0 {
			denyIGDBSettings(w, denied)
			return
		}
		switch r.Method {
		case http.MethodPut:
			var input igdbCredentials
			if !readAuthJSON(w, r, &input) || !input.valid() {
				apiFailure(w, http.StatusBadRequest, "invalid_credentials")
				return
			}
			// The request body may have taken time to arrive; recheck before
			// sending credentials out of process.
			if _, denied := s.inspectIGDBSettings(accounts, r, connection); denied != 0 {
				denyIGDBSettings(w, denied)
				return
			}
			client := newIGDBClient(input.ClientID, input.ClientSecret, transport)
			if err := client.verify(r.Context()); err != nil {
				if errors.Is(err, errIGDBCredentials) {
					apiFailure(w, http.StatusBadRequest, "invalid_credentials")
				} else {
					apiFailure(w, http.StatusBadGateway, "igdb_unavailable")
				}
				return
			}
			next := newIGDBConnection("saved", client)
			s.publishIGDBSettings(w, r, accounts, igdbSettingsRecord{Format: igdbSettingsFormat, igdbCredentials: input}, connection, next)
		case http.MethodDelete:
			s.publishIGDBSettings(w, r, accounts, igdbSettingsRecord{Format: igdbSettingsFormat, Disabled: true}, connection, newIGDBConnection("none", nil))
		default:
			sendJSON(w, http.StatusOK, connection.view)
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		mux.HandleFunc(method+" "+igdbSettingsURL, serve)
	}
}

func (s *gameMetadataStore) publishIGDBSettings(w http.ResponseWriter, r *http.Request, accounts *accountStore, record igdbSettingsRecord, expected, next *igdbConnection) {
	next.record = record
	data, err := json.Marshal(record)
	if err != nil {
		apiFailure(w, http.StatusServiceUnavailable, igdbStorageError)
		return
	}
	accounts.mu.Lock()
	denied := accounts.igdbSettingsAccessLocked(r)
	changed := s.igdb.Load() != expected
	if denied == 0 && !changed {
		if err = r.Context().Err(); err == nil {
			err = s.persistIGDBSettings(accounts, data, expected, next)
		}
	}
	accounts.mu.Unlock()
	if denied != 0 {
		denyIGDBSettings(w, denied)
	} else if changed {
		denyIGDBSettings(w, http.StatusConflict)
	} else if err != nil {
		apiFailure(w, http.StatusServiceUnavailable, igdbStorageError)
	} else {
		sendJSON(w, http.StatusOK, next.view)
	}
}

func (s *gameMetadataStore) persistIGDBSettings(accounts *accountStore, data []byte, expected, next *igdbConnection) error {
	// Another writer may have renamed a record while this request verified
	// credentials. Never overwrite that unconfirmed record using an old snapshot.
	if s.igdbPending != nil {
		return errAccountConfig
	}
	root, err := accounts.openDirectory()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := accounts.validateIGDBRecord(root, expected.record); err != nil {
		return err
	}
	var nonce [igdbTempNonceBytes]byte
	rand.Read(nonce[:])
	name := igdbTempPrefix + hex.EncodeToString(nonce[:])
	if err := stagePrivateAccountFile(root, name, data); err != nil {
		return err
	}
	defer root.Remove(name)
	if err := accounts.validateIGDBRecord(root, expected.record); err != nil {
		return err
	}
	if err := root.Rename(name, igdbSettingsFile); err != nil {
		return err
	}
	s.igdbPending = next
	return s.confirmPendingIGDBSettings(accounts, root)
}

// Keep serving the last confirmed client until the exact visible record has
// been confirmed durable. Later settings requests can retry without rewriting it.
func (s *gameMetadataStore) confirmPendingIGDBSettings(accounts *accountStore, root *os.Root) error {
	next := s.igdbPending
	if err := accounts.validateIGDBRecord(root, next.record); err != nil {
		return err
	}
	if err := accounts.syncDir(root); err != nil {
		return err
	}
	if err := accounts.validateIGDBRecord(root, next.record); err != nil {
		return err
	}
	s.igdb.Store(next)
	s.igdbPending = nil
	return nil
}
