package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestSetupAccountSurvivesRestrictiveUmask(t *testing.T) {
	dir := emptyAuthFixture(t)
	library := t.TempDir()
	// Set the process umask only after provisioning the fixture directories.
	// This test and the other server tests are not parallel.
	old := syscall.Umask(0277)
	defer syscall.Umask(old)
	h := application(library)
	const credentials = `{"username":"first-admin","password":"` + adminPassword + `"}`
	assertAPI(t, api(h, "POST", "/auth/setup", credentials, nil), 201, "")
	info, err := os.Stat(filepath.Join(dir, accountFile))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0600 {
		t.Fatalf("account file mode = %04o; want 0600", mode)
	}
	h = application(library)
	assertAPI(t, api(h, "GET", "/auth/setup", "", nil), 200, `{"required":false}`)
	loginAccount(t, h, "first-admin", adminPassword)
}
