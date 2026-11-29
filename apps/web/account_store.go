package main

import (
	"bytes"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	accountFile           = "accounts.json"
	accountFormat         = 1 // PBKDF2-HMAC-SHA256, 600,000 iterations, 16-byte salt, 32-byte key.
	passwordIterations    = 600_000
	maxAccounts           = 256
	maxAccountFile        = 128 << 10
	maxPassword           = 256
	maxSessionsPerAccount = 16
	sessionLifetime       = 24 * time.Hour
)

var errAccountConfig = errors.New("invalid Games account configuration")

type account struct {
	Username  string `json:"username"`
	Admin     bool   `json:"admin"`
	CanUpload bool   `json:"canUpload"`
}

type credential struct {
	account
	Salt []byte `json:"salt"`
	Key  []byte `json:"key"`
}

type accountFileData struct {
	Format   int          `json:"format"`
	Accounts []credential `json:"accounts"`
}

type authSession struct {
	username string
	id       string
	expires  time.Time
}

type accountStore struct {
	dir           string
	mu            sync.Mutex
	mutation      sync.Mutex
	accounts      map[string]credential
	sessions      map[[sha256.Size]byte]authSession
	attemptWindow time.Time
	attempts      int
	activeHashes  int
	failedNames   map[string]int
	failedPeers   map[string]int
}

func normalizeUsername(raw string) string {
	if len(raw) < 3 || len(raw) > 64 {
		return ""
	}
	for _, c := range []byte(raw) {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return ""
		}
	}
	return strings.ToLower(raw)
}

func validPassword(password string) bool {
	return len(password) >= 12 && len(password) <= maxPassword && utf8.ValidString(password)
}

func passwordKey(password string, salt []byte) ([]byte, error) {
	return pbkdf2.Key(sha256.New, password, salt, passwordIterations, sha256.Size)
}

func newCredential(a account, password string) (credential, error) {
	salt := make([]byte, 16)
	rand.Read(salt)
	key, err := passwordKey(password, salt)
	return credential{a, salt, key}, err
}

func readRegularFile(path string, max int, private bool) ([]byte, error) {
	// Bootstrap can be a mounted secret symlink; the writable account store cannot.
	stat := os.Stat
	if private {
		stat = os.Lstat
	}
	info, err := stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > int64(max) || (private && info.Mode().Perm() != 0600) {
		return nil, errAccountConfig
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errAccountConfig
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil || len(data) > max || !utf8.Valid(data) {
		return nil, errAccountConfig
	}
	return data, nil
}

func decodeCredentials(data []byte) (map[string]credential, error) {
	var state accountFileData
	if !strictAccountJSON(data, &state) || state.Format != accountFormat || len(state.Accounts) == 0 || len(state.Accounts) > maxAccounts {
		return nil, errAccountConfig
	}
	accounts := make(map[string]credential, len(state.Accounts))
	admins := 0
	for _, c := range state.Accounts {
		if c.Username == "" || normalizeUsername(c.Username) != c.Username || len(c.Salt) != 16 || len(c.Key) != sha256.Size {
			return nil, errAccountConfig
		}
		if _, exists := accounts[c.Username]; exists {
			return nil, errAccountConfig
		}
		if c.Admin {
			admins++
		}
		accounts[c.Username] = c
	}
	if admins != 1 {
		return nil, errAccountConfig
	}
	return accounts, nil
}

func strictAccountJSON(data []byte, target any) bool {
	data = bytes.Trim(data, " \r\n	")
	if len(data) == 0 || data[0] != '{' || !utf8.Valid(data) {
		return false
	}
	scan := json.NewDecoder(bytes.NewReader(data))
	if !uniqueAccountFields(scan, 0) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	return d.Decode(target) == nil && d.Decode(new(any)) == io.EOF
}

func uniqueAccountFields(scan *json.Decoder, depth int) bool {
	if depth > 8 {
		return false
	}
	token, err := scan.Token()
	if err != nil {
		return false
	}
	switch token {
	case json.Delim('{'):
		seen := make(map[string]bool)
		for scan.More() {
			key, err := scan.Token()
			name, ok := key.(string)
			if err != nil || !ok || strings.IndexFunc(name, func(r rune) bool { return r > 127 }) >= 0 {
				return false
			}
			name = strings.ToLower(name) // encoding/json matches fields case-insensitively.
			if seen[name] || !uniqueAccountFields(scan, depth+1) {
				return false
			}
			seen[name] = true
		}
	case json.Delim('['):
		for scan.More() {
			if !uniqueAccountFields(scan, depth+1) {
				return false
			}
		}
	default:
		return true
	}
	_, err = scan.Token()
	return err == nil
}

// Resolve missing leaf components as well, to catch aliasing of the library/import directories.
func directoryPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if !errors.Is(err, os.ErrNotExist) {
		return resolved, err
	}
	if filepath.Dir(abs) == abs {
		return "", err
	}
	parent, err := directoryPath(filepath.Dir(abs))
	return filepath.Join(parent, filepath.Base(abs)), err
}

func containsDirectory(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func openAccountStore(dir, username, passwordFile, libraryDir, importDir string) (*accountStore, error) {
	if dir == "" {
		return nil, errAccountConfig
	}
	dir, err := directoryPath(dir)
	if err != nil {
		return nil, err
	}
	for _, other := range []string{libraryDir, importDir} {
		if other == "" {
			continue
		}
		path, err := directoryPath(other)
		if err != nil {
			return nil, err
		}
		if containsDirectory(dir, path) || containsDirectory(path, dir) {
			return nil, errAccountConfig
		}
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return nil, errAccountConfig
	}
	s := &accountStore{dir: dir, sessions: make(map[[sha256.Size]byte]authSession)}
	data, err := readRegularFile(filepath.Join(dir, accountFile), maxAccountFile, true)
	if err == nil {
		s.accounts, err = decodeCredentials(data)
		if err != nil {
			return nil, err
		}
		if err := checkAccountDirWritable(dir); err != nil {
			return nil, err
		}
		return s, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	username = normalizeUsername(username)
	if username == "" || passwordFile == "" {
		return nil, errAccountConfig
	}
	data, err = readRegularFile(passwordFile, maxPassword+2, false)
	if err != nil {
		return nil, err
	}
	// Strip a single trailing LF/CRLF from a line-oriented secret file; preserve all other spaces.
	password := strings.TrimSuffix(string(data), "\n")
	if len(password) != len(data) {
		password = strings.TrimSuffix(password, "\r")
	}
	if !validPassword(password) || strings.ContainsAny(password, "\r\n\x00") {
		return nil, errAccountConfig
	}
	c, err := newCredential(account{Username: username, Admin: true, CanUpload: true}, password)
	if err != nil {
		return nil, err
	}
	s.accounts = map[string]credential{username: c}
	if _, err = s.persist(s.accounts, true); err != nil {
		return nil, err
	}
	return s, nil
}

// The boolean reports whether the new state is already visible even if directory sync fails.
func (s *accountStore) persist(accounts map[string]credential, bootstrap bool) (bool, error) {
	records := make([]credential, 0, len(accounts))
	for _, c := range accounts {
		records = append(records, c)
	}
	data, err := json.Marshal(accountFileData{accountFormat, records})
	if err != nil {
		return false, err
	}
	return writeAccountFile(s.dir, filepath.Join(s.dir, accountFile), data, bootstrap)
}

// Exercise the same atomic replacement and sync as account edits without
// rewriting a valid account file or relying on mode bits for mount permissions.
func checkAccountDirWritable(dir string) error {
	probe, err := os.CreateTemp(dir, ".accounts-check-*")
	if err != nil {
		return err
	}
	if err = probe.Close(); err == nil {
		_, err = writeAccountFile(dir, probe.Name(), []byte("{}"), false)
	}
	removeErr := os.Remove(probe.Name())
	return errors.Join(err, removeErr)
}

func writeAccountFile(dir, destination string, data []byte, bootstrap bool) (bool, error) {
	temp, err := os.CreateTemp(dir, ".accounts-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(temp.Name())
	if _, err = temp.Write(data); err == nil {
		err = temp.Sync()
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return false, err
	}
	if bootstrap {
		// Do not overwrite a store another process may have initialized.
		err = os.Link(temp.Name(), destination)
	} else {
		err = os.Rename(temp.Name(), destination)
	}
	if err != nil {
		return false, err
	}
	parent, err := os.Open(dir)
	if err != nil {
		return true, err
	}
	defer parent.Close()
	return true, parent.Sync()
}
