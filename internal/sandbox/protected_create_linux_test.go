//go:build linux

package sandbox

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProtectedCreateMonitorStopsCommandAndRemovesTarget(t *testing.T) {
	target := filepath.Join(t.TempDir(), ".zero")
	var stderr bytes.Buffer
	started := time.Now()
	code := runLinuxSandboxWithProtectedCreateMonitor("/bin/sh", linuxSandboxBwrapPlan{
		Args:                   []string{"-c", "mkdir " + shellQuote(target) + "; while :; do :; done"},
		ProtectedCreateTargets: []string{target},
	}, "", &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want policy failure 1; stderr=%s", code, stderr.String())
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("protected creation did not stop command promptly; elapsed=%s", elapsed)
	}
	if !strings.Contains(stderr.String(), "blocked creation of protected workspace metadata path") {
		t.Fatalf("missing denial reason: %s", stderr.String())
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("protected target remained after denial: %v", err)
	}
}

// The command runs as the user, so it can refuse the user with chmod.
func TestProtectedCreateMonitorRemovesATargetDespiteItsMode(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may do everything")
	}
	for name, script := range map[string]string{
		"folder read-only":               "echo x > .git/commondir; chmod 500 .git",
		"folder closed":                  "echo x > .git/commondir; chmod 0 .git",
		"folder closed before":           "chmod 300 .git; echo x > .git/commondir; chmod 0 .git",
		"folders above closed":           "echo x > .git/commondir; chmod 0 .git; chmod 0 .",
		"a folder with a closed one":     "mkdir -p .git/new/a/b; chmod 0 .git/new/a; chmod 500 .git/new; mv .git/new .git/commondir",
		"a link to a folder of the user": "chmod 500 kept; ln -s ../kept .git/commondir; chmod 500 .git",
	} {
		// The user may not read the second one, but use what is in it.
		for _, mode := range []os.FileMode{0o755, 0o300} {
			t.Run(fmt.Sprintf("%s, .git %o", name, mode), func(t *testing.T) {
				root := t.TempDir()
				for _, dir := range []string{".git", "kept/inside"} {
					if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Chmod(filepath.Join(root, ".git"), mode); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					for _, dir := range []string{"", ".git", "kept"} {
						_ = os.Chmod(filepath.Join(root, dir), 0o700)
					}
				})
				target := filepath.Join(root, ".git", "commondir")
				code, stderr := runMonitored(root, script, target)
				_ = os.Chmod(root, 0o700)
				if _, err := os.Lstat(target); code != 1 || !os.IsNotExist(err) || strings.Contains(stderr, "could not remove") {
					t.Errorf("exit code %d, target: %v; stderr=%s", code, err, stderr)
				}
				if info, err := os.Stat(filepath.Join(root, ".git")); err != nil || info.Mode().Perm() != mode {
					t.Errorf(".git after the command: %v, %v", info, err)
				}
				if _, err := os.Stat(filepath.Join(root, "kept", "inside")); err != nil {
					t.Error(err)
				}
			})
		}
	}
}

// runMonitored runs a script until the monitor ends it. If the monitor does not, the shell
// ends by itself.
func runMonitored(root, script, target string) (int, string) {
	var stderr bytes.Buffer
	code := runLinuxSandboxWithProtectedCreateMonitor("/bin/sh", linuxSandboxBwrapPlan{
		Args:                   []string{"-c", "ulimit -t 20; cd " + shellQuote(root) + "; " + script + "; while :; do :; done"},
		ProtectedCreateTargets: []string{target},
	}, "", &stderr)
	return code, stderr.String()
}

// To look into a folder that the command closed, the monitor opens it for a moment.
func TestProtectedCreateMonitorLeavesTheModeThatACommandSets(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may do everything")
	}
	for _, before := range []os.FileMode{0o755, 0o300} {
		for _, after := range []os.FileMode{0, 0o200, 0o500} {
			t.Run(fmt.Sprintf("from %o to %o", before, after), func(t *testing.T) {
				root := t.TempDir()
				dir := filepath.Join(root, ".git")
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(dir, before); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
				code, stderr := runMonitored(root, fmt.Sprintf("chmod %o .git; sleep 0.1; exit 7", after), filepath.Join(dir, "commondir"))
				if code != 7 || stderr != "" {
					t.Errorf("exit code %d; stderr=%s", code, stderr)
				}
				if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != after {
					t.Errorf(".git after the command: %v, %v", info, err)
				}
			})
		}
	}
}

// The folder of the target is not there when the command starts, so the monitor cannot
// open it before.
func TestProtectedCreateMonitorStopsForAFolderThatRefusesTheUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may do everything")
	}
	root := t.TempDir()
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "later"), 0o700) })
	target := filepath.Join(root, "later", "commondir")
	code, stderr := runMonitored(root, "mkdir new; echo x > new/commondir; chmod 0 new; mv new later", target)
	if code != 1 || !strings.Contains(stderr, "could not remove "+target) {
		t.Errorf("exit code %d; stderr=%s", code, stderr)
	}
}

func TestProtectedCreateMonitorReportsATargetThatStays(t *testing.T) {
	var stderr bytes.Buffer
	monitor, err := newProtectedCreateMonitor(nil, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	// Nobody can remove this one.
	monitor.targets = []string{"/proc/version"}
	monitor.start(func() {})
	if violated, _ := monitor.stopAndCleanup(); !violated || !strings.Contains(stderr.String(), "could not remove /proc/version") {
		t.Errorf("violated %v; stderr=%s", violated, stderr.String())
	}
}

func TestProtectedCreateMonitorRecordsTransientCreateEvent(t *testing.T) {
	target := filepath.Join(t.TempDir(), ".zero")
	var stderr bytes.Buffer
	monitor, err := newProtectedCreateMonitor([]string{target}, &stderr)
	if err != nil {
		t.Fatalf("newProtectedCreateMonitor: %v", err)
	}
	if monitor.inotifyFD < 0 {
		monitor.close()
		t.Skip("inotify is unavailable")
	}
	if err := os.Mkdir(target, 0o700); err != nil {
		monitor.close()
		t.Fatal(err)
	}
	if err := os.Remove(target); err != nil {
		monitor.close()
		t.Fatal(err)
	}
	triggered := make(chan struct{}, 1)
	monitor.start(func() { triggered <- struct{}{} })
	violated, gotTarget := monitor.stopAndCleanup()
	if !violated || gotTarget != target {
		t.Fatalf("transient creation = violated %t target %q, want true %q; stderr=%s", violated, gotTarget, target, stderr.String())
	}
	select {
	case <-triggered:
	default:
		t.Fatal("transient create event did not invoke violation callback")
	}
}
