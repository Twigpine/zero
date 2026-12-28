package sandbox

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Commands that start together all look up their roots in one file. When two of
// them add a root at once, both have to stay: a command's permissions name the
// identity it was given, and the next command reads it from the file.
func TestWindowsCapabilitySIDsKeepEveryRootAddedAtOnce(t *testing.T) {
	const commands = 16
	// All of them write several times, much more than real commands do.
	limit := windowsCapabilitySIDLockTimeout
	windowsCapabilitySIDLockTimeout = 2 * time.Minute
	t.Cleanup(func() { windowsCapabilitySIDLockTimeout = limit })
	home := filepath.Join(t.TempDir(), "home")
	given := make([]map[string]string, commands)
	errs := make([]error, commands)
	var group sync.WaitGroup
	for i := range commands {
		group.Go(func() {
			given[i] = map[string]string{}
			for _, lookup := range []struct {
				root string
				sid  func(string, string) (string, error)
			}{
				{fmt.Sprintf(`C:\workspace-%d`, i), WindowsWorkspaceCapabilitySID},
				{`C:\shared`, WindowsWritableRootCapabilitySID},
				{fmt.Sprintf(`C:\extra-%d`, i), WindowsWritableRootCapabilitySID},
			} {
				sid, err := lookup.sid(home, lookup.root)
				if err != nil {
					errs[i] = err
					return
				}
				given[i][lookup.root] = sid
			}
			_, errs[i] = WindowsOfflineMarkerSID(home)
		})
	}
	group.Wait()

	stored, err := LoadOrCreateWindowsCapabilitySIDs(home)
	if err != nil {
		t.Fatal(err)
	}
	for i := range commands {
		if errs[i] != nil {
			t.Errorf("command %d: %v", i, errs[i])
			continue
		}
		for root, sid := range given[i] {
			key := windowsCapabilityPathKey(root)
			if now := stored.WorkspaceByRoot[key] + stored.WritableRootByPath[key]; now != sid {
				t.Errorf("command %d was given %s for %s, but the file has %q", i, sid, root, now)
			}
		}
	}
}
