//go:build windows

package sandbox

import (
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// holdFile opens path so that nobody else can, and lets go a moment later. A
// file looks the same to a command while another one is replacing it.
func holdFile(t *testing.T, path string) {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatalf("hold %s: %v", path, err)
	}
	time.AfterFunc(30*time.Millisecond, func() { _ = windows.CloseHandle(handle) })
}

// A command that gave up on a file that another command was using did not run.
func TestWindowsStateFilesInUseAreWaitedFor(t *testing.T) {
	home := t.TempDir()
	if _, err := WindowsWorkspaceCapabilitySID(home, `C:\workspace`); err != nil {
		t.Fatal(err)
	}
	setup := WindowsSandboxSetupConfig{
		SandboxHome:    home,
		CommandCWD:     `C:\workspace`,
		WorkspaceRoots: []string{`C:\workspace`},
		PermissionProfile: PermissionProfile{
			FileSystem: FileSystemPolicy{Kind: FileSystemRestricted, WriteRoots: []WritableRoot{{Root: `C:\workspace`}}},
			Network:    NetworkPolicy{Mode: NetworkAllow},
		},
	}
	if _, err := WriteWindowsSandboxSetupMarker(setup); err != nil {
		t.Fatal(err)
	}
	if err := recordWindowsUnelevatedAppliedPlan(home, WindowsUnelevatedAppliedPlan{ACLPlanHash: "first", ACLPlanEntries: 1}); err != nil {
		t.Fatal(err)
	}

	for _, step := range []struct {
		name string
		path string
		run  func() error
	}{
		{"read the capability SIDs", WindowsCapabilitySIDPath(home), func() error {
			_, err := LoadOrCreateWindowsCapabilitySIDs(home)
			return err
		}},
		{"read the setup marker", WindowsSandboxSetupMarkerPath(home), func() error {
			return ValidateWindowsSandboxSetupMarker(setup)
		}},
		{"replace the setup marker", WindowsSandboxSetupMarkerPath(home), func() error {
			_, err := WriteWindowsSandboxSetupMarker(setup)
			return err
		}},
		{"read the unelevated setup marker", WindowsUnelevatedSetupMarkerPath(home), func() error {
			_, err := loadWindowsUnelevatedSetupMarker(home)
			return err
		}},
	} {
		t.Run(step.name, func(t *testing.T) {
			holdFile(t, step.path)
			if err := step.run(); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("replace the capability SIDs", func(t *testing.T) {
		path := WindowsCapabilitySIDPath(home)
		caps, err := LoadOrCreateWindowsCapabilitySIDs(home)
		if err != nil {
			t.Fatal(err)
		}
		holdFile(t, path)
		if err := saveWindowsCapabilitySIDs(path, caps); err != nil {
			t.Fatal(err)
		}
	})
}
