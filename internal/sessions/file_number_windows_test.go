//go:build windows

package sessions

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// The same file is trusted on an NTFS drive of this computer, and is not when it
// is opened through the network, where the drive calls itself NTFS as well.
func TestOnlyNTFSOnThisComputerKeepsFileNumbersApart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	drive := filepath.VolumeName(path)
	if len(drive) != 2 {
		t.Skipf("the temporary folder %s is not on a drive", path)
	}
	if got, want := keepsFileNumbersApart(path), fileSystem(t, drive+`\`) == "NTFS"; got != want {
		t.Errorf("%s: %v, want %v", path, got, want)
	}

	share := `\\localhost\` + drive[:1] + `$` + path[len(drive):]
	if _, err := os.Stat(share); err != nil {
		t.Skipf("the drive cannot be opened through the network: %v", err)
	}
	if keepsFileNumbersApart(share) {
		t.Errorf("%s was taken for a file on this computer", share)
	}
}

func fileSystem(t *testing.T, root string) string {
	t.Helper()
	name, err := windows.UTF16PtrFromString(root)
	if err != nil {
		t.Fatal(err)
	}
	if windows.GetDriveType(name) != windows.DRIVE_FIXED {
		t.Skipf("%s is not a fixed drive", root)
	}
	var system [windows.MAX_PATH + 1]uint16
	if err := windows.GetVolumeInformation(name, nil, 0, nil, nil, nil, &system[0], uint32(len(system))); err != nil {
		t.Fatal(err)
	}
	return windows.UTF16ToString(system[:])
}
