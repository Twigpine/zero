//go:build windows

package sandbox

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// A refusal must hold for a file that Zero itself cannot open at the moment.
func TestDenyBelowAJunctionCoversALockedFile(t *testing.T) {
	base := tempDirOutsideDefaultTemp(t)
	data, link := filepath.Join(base, "data"), filepath.Join(base, "blocked")
	if err := os.Mkdir(data, 0o755); err != nil {
		t.Fatal(err)
	}
	linkFolder(t, data, link)
	file := filepath.Join(data, "secret.txt")
	name, err := windows.UTF16PtrFromString(file)
	if err != nil {
		t.Fatal(err)
	}
	locked, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.CREATE_NEW, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(locked)
	if _, err := os.ReadFile(file); err == nil {
		t.Fatal("the file is not locked, so this test shows nothing")
	}
	entry := filepath.Join(link, "secret.txt")
	if !readDenied(Policy{DenyRead: []string{entry}}, base, file) {
		t.Errorf("DenyRead %s does not cover %s while another program has it open", entry, file)
	}
}
