//go:build unix

package sandbox

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/remotetoken"
)

func TestStartupIdentityCheckDoesNotWaitForAFIFO(t *testing.T) {
	token := filepath.Join(t.TempDir(), "bridge-token")
	if err := os.WriteFile(token, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(token)
	if err != nil {
		t.Fatal(err)
	}
	identity, ok := remotetoken.IdentityOf(info)
	if !ok {
		t.Fatal("stable file identity unavailable")
	}
	t.Setenv(daemonRemoteTokenEnv, "")
	t.Setenv(daemonRemoteTokenFileEnv, token)
	t.Setenv(daemonRemoteTokenFileResolvedEnv, token)
	t.Setenv(daemonRemoteTokenFileIdentityEnv, identity)
	if path, changed := protectedCredentialStartupIdentityChanged([]string{token}); changed {
		t.Fatalf("unchanged token %q reported as changed", path)
	}
	if err := os.Remove(token); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(token, 0o600); err != nil {
		t.Skipf("cannot create a FIFO here: %v", err)
	}

	done := make(chan bool, 1)
	go func() {
		_, changed := protectedCredentialStartupIdentityChanged([]string{token})
		done <- changed
	}()
	select {
	case changed := <-done:
		if !changed {
			t.Fatal("a FIFO in place of the token was accepted")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the check waited for a writer on the FIFO")
	}
}

// The check looks at the folders Bubblewrap makes writable. TMPDIR is one of
// them, /var/tmp is not.
func TestLinuxTokenCheckUsesBubblewrapTempRoots(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	token := filepath.Join(temp, "bridge-token")
	if err := os.WriteFile(token, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	profile := PermissionProfile{FileSystem: FileSystemPolicy{Kind: FileSystemRestricted, AllowTemp: true}}
	if _, linkable := protectedCredentialLinkableIntoLinuxShellRoot(profile, []string{token}); !linkable {
		t.Fatal("a token inside the writable TMPDIR was accepted")
	}

	varTmp, err := filepath.EvalSymlinks("/var/tmp")
	if err != nil {
		t.Skipf("no /var/tmp: %v", err)
	}
	dir, err := os.MkdirTemp(varTmp, "zero-token-")
	if err != nil {
		t.Skipf("cannot write to /var/tmp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	for _, root := range defaultTempWriteRoots() {
		if shared, known := pathsShareFilesystem(root, dir); shared || !known {
			t.Skipf("%s and /var/tmp are on one filesystem here", root)
		}
	}
	token = filepath.Join(dir, "bridge-token")
	if err := os.WriteFile(token, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if path, linkable := protectedCredentialLinkableIntoLinuxShellRoot(profile, []string{token}); linkable {
		t.Fatalf("%q was refused because of a folder the shell cannot write to", path)
	}
}
