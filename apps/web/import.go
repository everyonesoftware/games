package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	maxUploadFiles     = 32
	maxUploadFileBytes = 1 << 30
	maxUploadBytes     = 2 << 30
	maxImportManifest  = 64 << 10
	maxStoredManifest  = 128 << 10
	uploadTimeout      = 20 * time.Minute
)

var errUploadLimit = errors.New("upload limit exceeded")

type importStore struct {
	dir, token string
	write      sync.Mutex
	syncRoot   func(*os.Root) error
}

type proposedGame struct {
	Title    string   `json:"title"`
	Platform string   `json:"platform"`
	Files    []string `json:"files"`
}

type storedGame struct {
	game
	Files []string `json:"files"`
}

type importReceipt struct {
	Added   []game `json:"added"`
	Skipped int    `json:"skipped"`
}

func (s *importStore) enabled() bool {
	return s.dir != "" && len(s.token) >= 24 && len(s.token) <= 256 && strings.IndexFunc(s.token, func(c rune) bool {
		return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_')
	}) < 0
}

func (s *importStore) capabilities(w http.ResponseWriter, _ *http.Request) {
	sendJSON(w, http.StatusOK, struct {
		Enabled      bool  `json:"enabled"`
		MaxFiles     int   `json:"maxFiles"`
		MaxFileBytes int64 `json:"maxFileBytes"`
		MaxBytes     int64 `json:"maxBytes"`
	}{s.enabled(), maxUploadFiles, maxUploadFileBytes, maxUploadBytes})
}

func validImportTitle(title string) bool {
	return utf8.ValidString(title) && title != "" && strings.TrimSpace(title) == title &&
		len(utf16.Encode([]rune(title))) <= 240 && strings.IndexFunc(title, unicode.IsControl) < 0
}

func validImportPlatform(platform string) bool {
	return platform == "snes" || platform == "psx" || platform == "gba"
}

func uploadExtension(name, platform string) (string, bool) {
	if len(name) > 255 || !utf8.ValidString(name) || strings.HasPrefix(name, ".") ||
		strings.ContainsAny(name, `/\`) || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", false
	}
	ext := strings.ToLower(filepath.Ext(name))
	if ext == ".cue" {
		return "", false
	} // External data tracks are not imported by this flow.
	return ext, ext == ".bin" || ext == ".rom" || platforms[ext] == platform
}

func decodeManifest(part *multipart.Part) ([]proposedGame, error) {
	if part.FormName() != "manifest" || part.FileName() != "" {
		return nil, errors.New("expected manifest")
	}
	data, err := io.ReadAll(io.LimitReader(part, maxImportManifest+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxImportManifest {
		return nil, errUploadLimit
	}
	var input struct {
		Games []proposedGame `json:"games"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if !utf8.Valid(data) || decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || len(input.Games) == 0 {
		return nil, errors.New("invalid manifest")
	}
	count := 0
	for _, g := range input.Games {
		count += len(g.Files)
		if count > maxUploadFiles {
			return nil, errUploadLimit
		}
		if !validImportTitle(g.Title) || !validImportPlatform(g.Platform) || len(g.Files) == 0 {
			return nil, errors.New("invalid game")
		}
		for _, name := range g.Files {
			ext, ok := uploadExtension(name, g.Platform)
			if !ok || (len(g.Files) > 1 && (g.Platform != "psx" || ext != ".chd")) {
				return nil, errors.New("unsupported game file")
			}
		}
	}
	return input.Games, nil
}

func syncImportDir(root *os.Root, name string) error {
	dir, err := root.Open(name)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func copyUpload(root *os.Root, dst string, src io.Reader, available int64) ([sha256.Size]byte, int64, error) {
	var sum [sha256.Size]byte
	out, err := root.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return sum, 0, err
	}
	hash := sha256.New()
	limit := min(int64(maxUploadFileBytes), available)
	n, readErr := io.Copy(io.MultiWriter(out, hash), io.LimitReader(src, limit+1))
	if readErr == nil && n > limit {
		readErr = errUploadLimit
	}
	if readErr == nil && n == 0 {
		readErr = io.ErrUnexpectedEOF
	}
	if readErr == nil {
		readErr = out.Sync()
	}
	if err := out.Close(); readErr == nil {
		readErr = err
	}
	copy(sum[:], hash.Sum(nil))
	return sum, n, readErr
}

func (s *importStore) catalog(root *os.Root) ([]game, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	batches, err := dir.ReadDir(maxLibraryEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(batches) > maxLibraryEntries {
		return nil, errors.New("import directory limit exceeded")
	}
	games := make([]game, 0)
	seen := make(map[string]bool)
	for _, batch := range batches {
		if !strings.HasPrefix(batch.Name(), "batch-") {
			continue
		}
		if !batch.IsDir() {
			return nil, errors.New("invalid import batch")
		}
		path := filepath.Join(batch.Name(), "games.json")
		info, err := root.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Size() > maxStoredManifest {
			return nil, errors.New("invalid import receipt file")
		}
		file, err := root.Open(path)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(file, maxStoredManifest+1))
		file.Close()
		var records []storedGame
		if err != nil || len(data) > maxStoredManifest || json.Unmarshal(data, &records) != nil || len(records) == 0 || len(records) > maxUploadFiles {
			return nil, errors.New("invalid import receipt")
		}
		batchFiles := make(map[string]bool)
		for _, record := range records {
			hash, err := hex.DecodeString(strings.TrimPrefix(record.ID, "upload-"))
			if err != nil || len(hash) != sha256.Size || !strings.HasPrefix(record.ID, "upload-") ||
				!validImportTitle(record.Title) || !validImportPlatform(record.Platform) || seen[record.ID] || len(games) == maxGames {
				return nil, errors.New("invalid imported game")
			}
			if len(record.Files) == 0 || len(batchFiles)+len(record.Files) > maxUploadFiles {
				return nil, errors.New("invalid imported file count")
			}
			for _, name := range record.Files {
				ext, ok := uploadExtension(name, record.Platform)
				if !ok || !strings.HasPrefix(name, "game-") || batchFiles[name] || (len(record.Files) > 1 && ext != ".chd") {
					return nil, errors.New("invalid imported file")
				}
				file, err := root.Lstat(filepath.Join(batch.Name(), name))
				if err != nil || !file.Mode().IsRegular() || file.Size() <= 0 || file.Size() > maxUploadFileBytes {
					return nil, errors.New("imported file unavailable")
				}
				batchFiles[name] = true
			}
			seen[record.ID] = true
			games = append(games, record.game)
		}
	}
	sort.Slice(games, func(i, j int) bool {
		if games[i].Title != games[j].Title {
			return games[i].Title < games[j].Title
		}
		return games[i].ID < games[j].ID
	})
	return games, nil
}

func (s *importStore) readCatalog(looseDir string) ([]game, error) {
	games, err := catalog(looseDir)
	if err != nil || s.dir == "" {
		return games, err
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	imported, err := s.catalog(root)
	return append(games, imported...), err
}

func catalogBody(games []game) ([]byte, error) {
	if len(games) > maxGames {
		return nil, errors.New("library game limit exceeded")
	}
	body, err := json.Marshal(struct {
		Games []game `json:"games"`
	}{games})
	if len(body) > maxCatalogBytes {
		return nil, errors.New("library byte limit exceeded")
	}
	return body, err
}

func uploadFailure(w http.ResponseWriter, status int, code string) {
	sendJSON(w, status, map[string]string{"error": code})
}

func readUploadFailure(w http.ResponseWriter, err error) {
	var sizeError *http.MaxBytesError
	var diskError *os.PathError
	switch {
	case errors.Is(err, errUploadLimit), errors.As(err, &sizeError):
		uploadFailure(w, http.StatusRequestEntityTooLarge, "upload_limit")
	case errors.As(err, &diskError):
		uploadFailure(w, http.StatusServiceUnavailable, "storage_unavailable")
	default:
		uploadFailure(w, http.StatusBadRequest, "invalid_batch")
	}
}

func (s *importStore) upload(w http.ResponseWriter, r *http.Request, looseDir, configuredHost string) {
	if !s.enabled() {
		uploadFailure(w, http.StatusForbidden, "uploads_disabled")
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") ||
			u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			uploadFailure(w, http.StatusForbidden, "origin_not_allowed")
			return
		}
		// A private HTTPS proxy may replace the public Host with its loopback upstream.
		// Only the configured default-port origin can use this exception, not forwarded headers.
		proxied := configuredHost != "" && allowedHost(r.Host, "") && u.Host == u.Hostname() &&
			strings.EqualFold(origin, "https://"+configuredHost)
		if !strings.EqualFold(u.Host, r.Host) && !proxied {
			uploadFailure(w, http.StatusForbidden, "origin_not_allowed")
			return
		}
	}
	provided, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	wantedHash, providedHash := sha256.Sum256([]byte(s.token)), sha256.Sum256([]byte(provided))
	if !ok || subtle.ConstantTimeCompare(wantedHash[:], providedHash[:]) != 1 {
		uploadFailure(w, http.StatusUnauthorized, "wrong_upload_key")
		return
	}
	if !s.write.TryLock() {
		uploadFailure(w, http.StatusConflict, "upload_busy")
		return
	}
	defer s.write.Unlock()
	limit := int64(maxUploadBytes) + (1 << 20) // Bounded multipart overhead in addition to payloads.
	if r.ContentLength > limit {
		uploadFailure(w, http.StatusRequestEntityTooLarge, "upload_limit")
		return
	}
	deadline := time.Now().Add(uploadTimeout)
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(deadline)
	_ = controller.SetWriteDeadline(deadline)

	// Inspect raw parts so MIME transfer encoding never changes game bytes.
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	reader, err := r.MultipartReader()
	if err != nil {
		readUploadFailure(w, err)
		return
	}
	first, err := reader.NextRawPart()
	if err != nil {
		readUploadFailure(w, err)
		return
	}
	proposed, err := decodeManifest(first)
	if err != nil {
		readUploadFailure(w, err)
		return
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		readUploadFailure(w, err)
		return
	}
	defer root.Close()
	imported, err := s.catalog(root)
	if err != nil {
		uploadFailure(w, http.StatusServiceUnavailable, "storage_unavailable")
		return
	}
	known := make(map[string]bool, len(imported))
	for _, g := range imported {
		known[g.ID] = true
	}
	id := rand.Text()
	stage := ".stage-" + id
	if err := root.Mkdir(stage, 0700); err != nil {
		readUploadFailure(w, err)
		return
	}
	defer root.RemoveAll(stage)
	records := make([]storedGame, 0, len(proposed))
	receipt := importReceipt{Added: make([]game, 0, len(proposed))}
	var bytesReceived int64
	for index, g := range proposed {
		group := sha256.New()
		group.Write([]byte(g.Platform + "\x00"))
		files := make([]string, 0, len(g.Files))
		for order, original := range g.Files {
			part, err := reader.NextRawPart()
			if err != nil {
				readUploadFailure(w, err)
				return
			}
			if part.FormName() != "file" || part.FileName() == "" || part.Header.Get("Content-Transfer-Encoding") != "" {
				uploadFailure(w, http.StatusBadRequest, "invalid_batch")
				return
			}
			name := fmt.Sprintf("game-%02d-file-%02d%s", index+1, order+1, strings.ToLower(filepath.Ext(original)))
			sum, size, err := copyUpload(root, filepath.Join(stage, name), part, maxUploadBytes-bytesReceived)
			if err != nil {
				readUploadFailure(w, err)
				return
			}
			bytesReceived += size
			group.Write(sum[:])
			files = append(files, name)
		}
		gID := "upload-" + hex.EncodeToString(group.Sum(nil))
		if known[gID] {
			receipt.Skipped++
			for _, name := range files {
				if err := root.Remove(filepath.Join(stage, name)); err != nil {
					readUploadFailure(w, err)
					return
				}
			}
			continue
		}
		known[gID] = true
		item := game{gID, g.Title, g.Platform}
		records = append(records, storedGame{item, files})
		receipt.Added = append(receipt.Added, item)
	}
	if _, err := reader.NextRawPart(); err != io.EOF {
		readUploadFailure(w, err)
		return
	}
	// Consume the bounded HTTP body, including any multipart epilogue, before committing.
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		readUploadFailure(w, err)
		return
	}
	if len(records) == 0 {
		// A previous rename may be visible even though syncing its directory failed.
		if err := s.syncRoot(root); err != nil {
			uploadFailure(w, http.StatusServiceUnavailable, "upload_not_confirmed")
			return
		}
		sendJSON(w, http.StatusOK, receipt)
		return
	}
	loose, err := catalog(looseDir)
	if err != nil {
		uploadFailure(w, http.StatusServiceUnavailable, "library_unavailable")
		return
	}
	if _, err = catalogBody(append(append(loose, imported...), receipt.Added...)); err != nil {
		uploadFailure(w, http.StatusConflict, "library_full")
		return
	}
	data, err := json.Marshal(records)
	if err != nil || len(data) > maxStoredManifest {
		uploadFailure(w, http.StatusRequestEntityTooLarge, "upload_limit")
		return
	}
	metadata, err := root.OpenFile(filepath.Join(stage, "games.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		readUploadFailure(w, err)
		return
	}
	if _, err = metadata.Write(data); err == nil {
		err = metadata.Sync()
	}
	if closeErr := metadata.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = syncImportDir(root, stage)
	}
	if err != nil {
		uploadFailure(w, http.StatusServiceUnavailable, "storage_unavailable")
		return
	}
	if r.Context().Err() != nil {
		return
	}
	if err = root.Rename(stage, "batch-"+id); err != nil {
		uploadFailure(w, http.StatusServiceUnavailable, "storage_unavailable")
		return
	}
	if err = s.syncRoot(root); err != nil {
		uploadFailure(w, http.StatusServiceUnavailable, "upload_not_confirmed")
		return
	}
	sendJSON(w, http.StatusCreated, receipt)
}
