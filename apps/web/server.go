package main

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var version = "0.1.0" // Replaced with the commit-count version for Docker builds.
const maxLibraryEntries = 10000
const maxGames = 2000
const maxCatalogBytes = 1 << 20

//go:embed static/*
var assets embed.FS

type game struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Platform    string `json:"platform"`
	importMatch string
}

var platforms = map[string]string{".nes": "nes", ".sfc": "snes", ".smc": "snes", ".cue": "psx", ".chd": "psx", ".pbp": "psx", ".gba": "gba"}

func catalog(dir string, includeNES bool) ([]game, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(maxLibraryEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(entries) > maxLibraryEntries {
		return nil, errors.New("library entry limit exceeded")
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	games := make([]game, 0)
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || strings.HasPrefix(name, ".") || !utf8.ValidString(name) {
			continue
		}
		ext := filepath.Ext(name)
		platform := platforms[strings.ToLower(ext)]
		if platform == "" || (platform == "nes" && !includeNES) {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		title := strings.TrimSpace(strings.Map(func(r rune) rune {
			if r == '_' || unicode.IsControl(r) {
				return ' '
			}
			return r
		}, strings.TrimSuffix(name, ext)))
		title = strings.Join(strings.Fields(title), " ")
		units := 0
		for i, r := range title {
			units++
			if r > 0xffff {
				units++
			}
			if units > 240 {
				title = strings.TrimSpace(title[:i])
				break
			}
		}
		if title == "" {
			continue
		}
		if len(games) == maxGames {
			return nil, errors.New("library game limit exceeded")
		}
		hash := sha256.Sum256([]byte(name))
		games = append(games, game{ID: hex.EncodeToString(hash[:]), Title: title, Platform: platform})
	}
	return games, nil
}

func allowedHost(host, configuredHost string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "[::1]", "::1":
		return true
	}
	return configuredHost != "" && strings.EqualFold(host, configuredHost)
}

func sendJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func apiFailure(w http.ResponseWriter, status int, code string) {
	sendJSON(w, status, map[string]string{"error": code})
}

func application(dir string) http.Handler {
	return applicationWithIGDBTransport(dir, nil)
}

func applicationWithIGDBTransport(dir string, transport http.RoundTripper) http.Handler {
	uploadDir := strings.TrimSpace(os.Getenv("GAMES_UPLOAD_DIR"))
	if uploadDir == "" {
		uploadDir = strings.TrimSpace(os.Getenv("GAMES_IMPORT_DIR"))
	}
	return applicationWithImportStoreAndTransport(dir, &importStore{
		dir:      uploadDir,
		syncRoot: func(root *os.Root) error { return syncImportDir(root, ".") },
	}, transport)
}

func applicationWithImportStore(dir string, imports *importStore) http.Handler {
	return applicationWithImportStoreAndTransport(dir, imports, nil)
}

func applicationWithImportStoreAndTransport(dir string, imports *importStore, transport http.RoundTripper) http.Handler {
	var covers *coverStore
	if os.Getenv("GAMES_DISABLE_COVERS") != "1" {
		covers = newCoverStore()
	}
	return applicationWithStoreTransport(dir, imports, covers, transport)
}

func applicationWithStores(dir string, imports *importStore, covers *coverStore) http.Handler {
	return applicationWithStoreTransport(dir, imports, covers, nil)
}

func applicationWithStoreTransport(dir string, imports *importStore, covers *coverStore, transport http.RoundTripper) http.Handler {
	configuredHost := strings.TrimSpace(os.Getenv("GAMES_ALLOWED_HOST"))
	allowSetup := configuredHost == "" || os.Getenv("GAMES_ALLOW_REMOTE_SETUP") == "1"
	accounts, err := openAccountStore(strings.TrimSpace(os.Getenv("GAMES_AUTH_DIR")), dir, imports.dir)
	if err != nil {
		log.Printf("Games accounts unavailable: %v", err)
	} else if len(accounts.accounts) == 0 {
		if allowSetup {
			log.Print("Games first-run setup is ready; open the private Games web app to create the administrator")
		} else {
			log.Print("Games first-run setup is disabled for proxy deployments; use loopback or enable GAMES_ALLOW_REMOTE_SETUP=1 while only the operator can reach Games")
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/auth/setup", func(w http.ResponseWriter, r *http.Request) {
		accounts.setupStatus(w, allowSetup)
	})
	mux.HandleFunc("POST /api/v1/auth/setup", func(w http.ResponseWriter, r *http.Request) {
		accounts.setupAdmin(w, r, allowSetup)
	})
	mux.HandleFunc("POST /api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		accounts.login(w, r, configuredHost)
	})
	mux.HandleFunc("GET /api/v1/auth/session", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, http.StatusOK, r.Context().Value(currentSessionKey{}).(sessionView))
	})
	mux.HandleFunc("POST /api/v1/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		accounts.logout(w, r, configuredHost)
	})
	accounts.adminRoutes(mux)
	metadata := newGameMetadataStore(strings.TrimSpace(os.Getenv("GAMES_METADATA_FILE")), func() ([]game, error) {
		return imports.readCatalog(dir, true)
	})
	clientID := strings.TrimSpace(os.Getenv("GAMES_IGDB_CLIENT_ID"))
	clientSecret := strings.TrimSpace(os.Getenv("GAMES_IGDB_CLIENT_SECRET"))
	if (clientID == "") != (clientSecret == "") {
		log.Print("Games IGDB disabled: set both GAMES_IGDB_CLIENT_ID and GAMES_IGDB_CLIENT_SECRET")
	}
	metadata.igdb = newIGDBClient(clientID, clientSecret, transport)
	metadata.loadMatches(accounts)
	mux.HandleFunc("GET /api/v1/game-details/{id}", func(w http.ResponseWriter, r *http.Request) {
		metadata.serve(w, r, accounts)
	})
	mux.HandleFunc("PUT /api/v1/game-details/{id}", func(w http.ResponseWriter, r *http.Request) {
		metadata.serve(w, r, accounts)
	})
	mux.HandleFunc("GET /api/v1/game-details/{id}/matches", func(w http.ResponseWriter, r *http.Request) {
		r.SetPathValue("action", "matches")
		metadata.serve(w, r, accounts)
	})
	mux.HandleFunc("GET /api/v1/game-matches", metadata.previewImportMatch)
	mux.HandleFunc("GET /api/v1/imports", func(w http.ResponseWriter, r *http.Request) {
		imports.capabilities(w, metadata.database != nil)
	})
	mux.HandleFunc("POST /api/v1/imports", func(w http.ResponseWriter, r *http.Request) {
		if !r.Context().Value(currentSessionKey{}).(sessionView).CanUpload {
			apiFailure(w, http.StatusForbidden, "upload_forbidden")
			return
		}
		imports.upload(w, r, dir, metadata.validMatch, func(publish func() error) (bool, error) {
			return accounts.publishImport(w, r, publish)
		})
	})
	mux.HandleFunc("GET /api/v1/library", func(w http.ResponseWriter, r *http.Request) {
		// Older clients reject the entire catalog on an unknown platform.
		includeNES := r.URL.Query().Get("include") == "nes"
		var metadataScan uint64
		if includeNES {
			metadataScan = metadata.sequence.Add(1)
		}
		var coverScan uint64
		if covers != nil && includeNES {
			coverScan = covers.beginCatalogScan()
		}
		games, err := imports.readCatalog(dir, includeNES)
		if err != nil {
			sendJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "library_unavailable"})
			return
		}
		body, err := catalogBody(games)
		if err != nil {
			sendJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "library_unavailable"})
			return
		}
		if covers != nil && includeNES {
			covers.publishCatalog(coverScan, games)
			w.Header().Set("X-Games-Covers", "1")
			w.Header().Set("X-Games-Cover-Preferences", "1")
			w.Header().Set("X-Games-Backgrounds", "1")
			w.Header().Set("X-Games-Background-Preferences", "1")
		}
		w.Header().Set("Content-Type", "application/json")
		if includeNES {
			metadata.publishCatalog(metadataScan, games)
		}
		_, _ = w.Write(body)
	})
	if covers != nil {
		preferences := &coverPreferenceStore{accounts: accounts, covers: covers}
		preferences.routes(mux)
		backgroundPreferences := &coverPreferenceStore{accounts: accounts, covers: covers, kind: backgroundArt}
		backgroundPreferences.routes(mux)
		mux.HandleFunc("GET /api/v1/covers/{id}", func(w http.ResponseWriter, r *http.Request) {
			covers.serve(w, r, accounts, boxArt)
		})
		mux.HandleFunc("GET /api/v1/backgrounds/{id}", func(w http.ResponseWriter, r *http.Request) {
			covers.serve(w, r, accounts, backgroundArt)
		})
		mux.HandleFunc("GET /api/v1/covers/{id}/options", func(w http.ResponseWriter, r *http.Request) {
			covers.serveOptions(w, r, accounts)
		})
		mux.HandleFunc("GET /api/v1/backgrounds/{id}/options", func(w http.ResponseWriter, r *http.Request) {
			covers.serveArtworkOptions(w, r, accounts, backgroundArt)
		})
	}
	mux.HandleFunc("GET /api/v1/version", func(w http.ResponseWriter, _ *http.Request) {
		sendJSON(w, http.StatusOK, map[string]string{"version": version})
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		sendJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	for path, asset := range map[string][2]string{
		"/{$}":                {"index.html", "text/html; charset=utf-8"},
		"/app.js":             {"app.js", "text/javascript; charset=utf-8"},
		"/upload.js":          {"upload.js", "text/javascript; charset=utf-8"},
		"/cover-picker.js":    {"cover-picker.js", "text/javascript; charset=utf-8"},
		"/game-detail.js":     {"game-detail.js", "text/javascript; charset=utf-8"},
		"/identify-picker.js": {"identify-picker.js", "text/javascript; charset=utf-8"},
		"/styles.css":         {"styles.css", "text/css; charset=utf-8"},
		"/favicon.svg":        {"favicon.svg", "image/svg+xml"},
	} {
		body, err := assets.ReadFile("static/" + asset[0])
		if err != nil {
			panic(err)
		}
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", asset[1])
			_, _ = w.Write(body)
		})
	}
	protected := accounts.authGate(mux, configuredHost)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob: https:; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		if !allowedHost(r.Host, configuredHost) {
			http.Error(w, "Local Games access only", http.StatusForbidden)
			return
		}
		protected.ServeHTTP(w, r)
	})
}

func main() {
	addr := flag.String("listen", "127.0.0.1:8080", "HTTP listen address")
	dir := flag.String("library", "./library", "read-only library directory")
	health := flag.Bool("healthcheck", false, "check the Docker container's loopback listener")
	flag.Parse()
	if *health {
		// Do not consult proxy environment variables for an in-container probe.
		client := http.Client{Transport: &http.Transport{}, Timeout: 2 * time.Second}
		r, err := client.Get("http://127.0.0.1:8080/healthz")
		if err != nil {
			log.Fatal(err)
		}
		defer r.Body.Close()
		if r.StatusCode != http.StatusOK {
			log.Fatalf("unhealthy: %s", r.Status)
		}
		return
	}
	server := http.Server{Addr: *addr, Handler: application(*dir), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second}
	log.Printf("Games %s listening on %s", version, *addr)
	log.Fatal(server.ListenAndServe())
}
