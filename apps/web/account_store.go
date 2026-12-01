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
	sessionLifetime       = 7 * 24 * time.Hour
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
	dirInfo       os.FileInfo
	syncDir       func(*os.Root) error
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

func readAccountFile(root *os.Root) ([]byte, error) {
	return readPrivateAccountFile(root, accountFile, maxAccountFile)
}

func readPrivateAccountFile(root *os.Root, name string, limit int64) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit || info.Mode().Perm() != 0600 {
		return nil, errAccountConfig
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, errAccountConfig
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errAccountConfig
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit || !utf8.Valid(data) {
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

func openAccountStore(dir, libraryDir, importDir string) (*accountStore, error) {
	if dir == "" {
		return nil, errors.New("GAMES_AUTH_DIR is not configured")
	}
	dir, err := directoryPath(dir)
	if err != nil {
		return nil, errors.New("could not resolve the configured account directory")
	}
	for _, other := range []string{libraryDir, importDir} {
		if other == "" {
			continue
		}
		path, err := directoryPath(other)
		if err != nil {
			return nil, errors.New("could not resolve the library or import directory")
		}
		if containsDirectory(dir, path) || containsDirectory(path, dir) {
			return nil, errors.New("account directory must be separate from library and import storage")
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errors.New("account directory could not be opened; check the persistent account volume")
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return nil, errors.New("account directory is inaccessible or has unsafe permissions")
	}
	s := &accountStore{dir: dir, dirInfo: info, syncDir: syncAccountDirectory, sessions: make(map[[sha256.Size]byte]authSession)}
	data, err := readAccountFile(root)
	if err == nil {
		s.accounts, err = decodeCredentials(data)
		if err != nil {
			return nil, errors.New("existing account file is invalid; restore a valid account store")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("existing account file cannot be read safely; check ownership and mode 0600")
	}
	if err := checkAccountDirWritable(root); err != nil {
		return nil, errors.New("account directory is not writable")
	}
	if err := s.validateDirectoryPath(); err != nil {
		return nil, errors.New("account directory changed while opening the store")
	}
	return s, nil
}

func (s *accountStore) openDirectory() (*os.Root, error) {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, err
	}
	info, err := root.Stat(".")
	if err != nil || !os.SameFile(s.dirInfo, info) || info.Mode().Perm()&0022 != 0 {
		root.Close()
		return nil, errAccountConfig
	}
	return root, nil
}

func (s *accountStore) validateDirectoryPath() error {
	info, err := os.Lstat(s.dir)
	if err != nil || !os.SameFile(s.dirInfo, info) || info.Mode().Perm()&0022 != 0 {
		return errAccountConfig
	}
	return nil
}

// The boolean reports whether the new state is already visible even if directory sync fails.
func (s *accountStore) persist(root *os.Root, accounts map[string]credential, first bool) (bool, error) {
	records := make([]credential, 0, len(accounts))
	for _, c := range accounts {
		records = append(records, c)
	}
	data, err := json.Marshal(accountFileData{accountFormat, records})
	if err != nil {
		return false, err
	}
	return writeAccountFile(root, accountFile, data, first, s.syncDir)
}

// Exercise the same atomic replacement and sync as account edits without
// rewriting a valid account file or relying on mode bits for mount permissions.
func checkAccountDirWritable(root *os.Root) error {
	probe := ".accounts-check-" + rand.Text()
	published, err := writeAccountFile(root, probe, []byte("{}"), true, syncAccountDirectory)
	if published {
		err = errors.Join(err, root.Remove(probe))
	}
	return err
}

func writeAccountFile(root *os.Root, destination string, data []byte, first bool, syncDir func(*os.Root) error) (bool, error) {
	name := ".accounts-" + rand.Text()
	if err := stagePrivateAccountFile(root, name, data); err != nil {
		return false, err
	}
	defer root.Remove(name)
	var err error
	if first {
		// Do not overwrite a store another process may have initialized.
		err = root.Link(name, destination)
	} else {
		err = root.Rename(name, destination)
	}
	if err != nil {
		return false, err
	}
	return true, syncDir(root)
}

// The caller owns the staged name after a successful return.
func stagePrivateAccountFile(root *os.Root, name string, data []byte) (err error) {
	temp, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			root.Remove(name)
		}
	}()
	// A restrictive process umask may remove owner bits. Set the exact mode
	// on the open file before publishing it, as restart requires mode 0600.
	if err = temp.Chmod(0600); err == nil {
		var info os.FileInfo
		info, err = temp.Stat()
		if err == nil && info.Mode().Perm() != 0600 {
			err = errAccountConfig
		}
	}
	if err == nil {
		_, err = temp.Write(data)
	}
	if err == nil {
		err = temp.Sync()
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	return err
}

func syncAccountDirectory(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
