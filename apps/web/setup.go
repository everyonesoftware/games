package main

import (
	"errors"
	"log"
	"net/http"
	"os"
)

// A missing file on a configured store allows setup; an unreadable or invalid
// file does not. A file created by another process closes setup as well.
func (s *accountStore) setupRequired() (bool, error) {
	if s == nil {
		return false, errAccountConfig
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.accounts) != 0 {
		return false, nil
	}
	root, err := s.openDirectory()
	if err != nil {
		return false, err
	}
	defer root.Close()
	data, err := readAccountFile(root)
	if errors.Is(err, os.ErrNotExist) {
		err := s.validateDirectoryPath()
		return err == nil, err
	}
	if err != nil {
		return false, err
	}
	accounts, err := decodeCredentials(data)
	if err != nil {
		return false, err
	}
	// A directory sync may have failed after the file was linked. Do not
	// adopt it or report completed setup until the link is durable.
	if err := s.syncDir(root); err != nil {
		return false, err
	}
	if err := s.validateDirectoryPath(); err != nil {
		return false, err
	}
	s.accounts = accounts
	return false, nil
}

func (s *accountStore) checkSetupAvailability(w http.ResponseWriter, allowed bool) (required, ok bool) {
	required, err := s.setupRequired()
	if err != nil {
		apiFailure(w, http.StatusServiceUnavailable, "auth_unavailable")
		return false, false
	}
	if required && !allowed {
		apiFailure(w, http.StatusForbidden, "setup_requires_operator")
		return false, false
	}
	return required, true
}

func (s *accountStore) setupStatus(w http.ResponseWriter, allowed bool) {
	required, ok := s.checkSetupAvailability(w, allowed)
	if !ok {
		return
	}
	sendJSON(w, http.StatusOK, struct {
		Required bool `json:"required"`
	}{required})
}

func (s *accountStore) setupAdmin(w http.ResponseWriter, r *http.Request, allowed bool) {
	required, ok := s.checkSetupAvailability(w, allowed)
	if !ok {
		return
	}
	if !required {
		apiFailure(w, http.StatusConflict, "setup_complete")
		return
	}
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !readAuthJSON(w, r, &input) {
		apiFailure(w, http.StatusBadRequest, "invalid_request")
		return
	}
	username := normalizeUsername(input.Username)
	if username == "" || !validPassword(input.Password) {
		apiFailure(w, http.StatusBadRequest, "invalid_account")
		return
	}
	if !s.mutation.TryLock() {
		apiFailure(w, http.StatusConflict, "account_update_busy")
		return
	}
	defer s.mutation.Unlock()
	required, ok = s.checkSetupAvailability(w, allowed)
	if !ok {
		return
	}
	if !required {
		apiFailure(w, http.StatusConflict, "setup_complete")
		return
	}
	c, err := newCredential(account{Username: username, Admin: true, CanUpload: true}, input.Password)
	if err != nil {
		apiFailure(w, http.StatusServiceUnavailable, "account_store_unavailable")
		return
	}
	next := map[string]credential{username: c}
	s.mu.Lock()
	root, err := s.openDirectory()
	if err == nil {
		defer root.Close()
		_, err = s.persist(root, next, true)
	}
	if err == nil {
		err = s.validateDirectoryPath()
	}
	if err == nil {
		s.accounts = next
	}
	s.mu.Unlock()
	if errors.Is(err, os.ErrExist) {
		required, ok := s.checkSetupAvailability(w, allowed)
		if ok && !required {
			apiFailure(w, http.StatusConflict, "setup_complete")
		} else if ok {
			apiFailure(w, http.StatusConflict, "account_update_busy")
		}
		return
	}
	if err != nil {
		log.Print("Games first-run setup could not confirm account persistence; check the account volume permissions and storage")
		apiFailure(w, http.StatusServiceUnavailable, "account_store_unavailable")
		return
	}
	log.Print("Games first-run administrator created; first-run setup is closed")
	sendJSON(w, http.StatusCreated, c.account)
}
