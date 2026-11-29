package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"sort"
)

func (s *accountStore) adminRoutes(mux *http.ServeMux) {
	requireAdmin := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !r.Context().Value(currentSessionKey{}).(sessionView).Admin {
				apiFailure(w, 403, "admin_required")
				return
			}
			next(w, r)
		}
	}
	mux.HandleFunc("GET /api/v1/accounts", requireAdmin(s.listAccounts))
	mux.HandleFunc("POST /api/v1/accounts", requireAdmin(s.createAccount))
	mux.HandleFunc("PATCH /api/v1/accounts/{username}", requireAdmin(s.patchAccount))
}

func (s *accountStore) listAccounts(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	accounts := make([]account, 0, len(s.accounts))
	for _, c := range s.accounts {
		accounts = append(accounts, c.account)
	}
	s.mu.Unlock()
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].Username < accounts[j].Username })
	sendJSON(w, 200, struct {
		Accounts []account `json:"accounts"`
	}{accounts})
}

func (s *accountStore) createAccount(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Username  string `json:"username"`
		Password  string `json:"password"`
		CanUpload *bool  `json:"canUpload"`
	}
	if !readAuthJSON(w, r, &input) {
		apiFailure(w, 400, "invalid_request")
		return
	}
	username := normalizeUsername(input.Username)
	if username == "" || !validPassword(input.Password) || input.CanUpload == nil {
		apiFailure(w, 400, "invalid_account")
		return
	}
	s.changeAccount(w, r, username, input.Password, input.CanUpload, true)
}

func (s *accountStore) patchAccount(w http.ResponseWriter, r *http.Request) {
	username := normalizeUsername(r.PathValue("username"))
	var input struct {
		Password  json.RawMessage `json:"password"`
		CanUpload json.RawMessage `json:"canUpload"`
	}
	if username == "" || !readAuthJSON(w, r, &input) || (input.CanUpload == nil && input.Password == nil) {
		apiFailure(w, 400, "invalid_account")
		return
	}
	var password string
	var canUpload *bool
	if input.Password != nil && (json.Unmarshal(input.Password, &password) != nil || !validPassword(password)) ||
		input.CanUpload != nil && (json.Unmarshal(input.CanUpload, &canUpload) != nil || canUpload == nil) {
		apiFailure(w, 400, "invalid_account")
		return
	}
	s.changeAccount(w, r, username, password, canUpload, false)
}

func (s *accountStore) changeAccount(w http.ResponseWriter, r *http.Request, username, password string, canUpload *bool, create bool) {
	if !s.mutation.TryLock() {
		apiFailure(w, 409, "account_update_busy")
		return
	}
	defer s.mutation.Unlock()
	digest, _ := sessionDigest(r)
	s.mu.Lock()
	current, exists := s.accounts[username]
	size := len(s.accounts)
	s.mu.Unlock()
	switch {
	case create && exists:
		apiFailure(w, 409, "account_exists")
		return
	case create && size >= maxAccounts:
		apiFailure(w, 409, "account_limit")
		return
	case !create && !exists:
		apiFailure(w, 404, "account_not_found")
		return
	case current.Admin && password != "":
		apiFailure(w, 403, "admin_password_change_forbidden")
		return
	}
	current.Username = username
	if canUpload != nil {
		current.CanUpload = *canUpload
	}
	var err error
	if password != "" {
		current, err = newCredential(current.account, password)
	}
	if err != nil {
		apiFailure(w, 503, "account_store_unavailable")
		return
	}
	s.mu.Lock()
	// The administrator might have logged out while the password was being hashed.
	actor, ok := s.resolveLocked(digest)
	if !ok || !actor.Admin {
		s.mu.Unlock()
		apiFailure(w, 401, "authentication_required")
		return
	}
	next := maps.Clone(s.accounts)
	next[username] = current
	root, err := s.openDirectory()
	if err != nil {
		s.mu.Unlock()
		apiFailure(w, 503, "account_store_unavailable")
		return
	}
	defer root.Close()
	published, err := s.persist(root, next, false)
	if published {
		s.accounts = next
		if !create && password != "" {
			for key, session := range s.sessions {
				if session.username == username {
					delete(s.sessions, key)
				}
			}
		}
	}
	s.mu.Unlock()
	if err != nil {
		apiFailure(w, 503, "account_store_unavailable")
		return
	}
	status := http.StatusOK
	if create {
		status = http.StatusCreated
	}
	sendJSON(w, status, current.account)
}
