package workspacetrust

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/config"
)

// setUserConfigRoot redirects config.UserConfigDir() (via os.UserConfigDir) to a
// throwaway temp dir on every platform, so the trust store never touches the real
// user config directory. It mirrors internal/config/paths_test.go: os.UserConfigDir
// reads APPDATA on Windows, HOME on darwin, and XDG_CONFIG_HOME on Linux, so a single
// env var is not portable.
func setUserConfigRoot(t *testing.T) {
	t.Helper()

	root := t.TempDir()
	switch runtime.GOOS {
	case "windows":
		t.Setenv("APPDATA", root)
	case "darwin":
		t.Setenv("HOME", root)
	default:
		t.Setenv("XDG_CONFIG_HOME", root)
	}
}

func TestIsTrustedFreshStore(t *testing.T) {
	setUserConfigRoot(t)
	dir := t.TempDir()

	trusted, err := IsTrusted(dir)
	if err != nil {
		t.Fatalf("IsTrusted() error = %v, want nil", err)
	}
	if trusted {
		t.Fatalf("IsTrusted() = true, want false for a fresh store")
	}

	list, err := List()
	if err != nil {
		t.Fatalf("List() error = %v, want nil", err)
	}
	if len(list) != 0 {
		t.Fatalf("List() = %v, want empty for a fresh store", list)
	}
}

func TestTrustThenIsTrusted(t *testing.T) {
	setUserConfigRoot(t)
	dir := t.TempDir()

	if err := Trust(dir); err != nil {
		t.Fatalf("Trust() error = %v", err)
	}

	trusted, err := IsTrusted(dir)
	if err != nil {
		t.Fatalf("IsTrusted() error = %v", err)
	}
	if !trusted {
		t.Fatalf("IsTrusted() = false, want true after Trust()")
	}
}

func TestIsTrustedExactMatchNoInheritance(t *testing.T) {
	setUserConfigRoot(t)
	repo := t.TempDir()
	if err := Trust(repo); err != nil {
		t.Fatalf("Trust() error = %v", err)
	}

	// Real subdirectories of the trusted repo must NOT be trusted.
	vendorEvil := filepath.Join(repo, "vendor", "evil")
	src := filepath.Join(repo, "src")
	if err := os.MkdirAll(vendorEvil, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", vendorEvil, err)
	}
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", src, err)
	}

	other := t.TempDir()

	for _, path := range []string{vendorEvil, src, other} {
		trusted, err := IsTrusted(path)
		if err != nil {
			t.Fatalf("IsTrusted(%q) error = %v", path, err)
		}
		if trusted {
			t.Fatalf("IsTrusted(%q) = true, want false (exact match only, no inheritance)", path)
		}
	}
}

func TestTrustIdempotent(t *testing.T) {
	setUserConfigRoot(t)
	dir := t.TempDir()

	if err := Trust(dir); err != nil {
		t.Fatalf("first Trust() error = %v", err)
	}
	if err := Trust(dir); err != nil {
		t.Fatalf("second Trust() error = %v", err)
	}

	list, err := List()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("List() = %v, want exactly one entry after two Trust() calls", list)
	}
}

func TestUntrust(t *testing.T) {
	setUserConfigRoot(t)
	dir := t.TempDir()

	if err := Trust(dir); err != nil {
		t.Fatalf("Trust() error = %v", err)
	}
	if removed, err := Untrust(dir); err != nil || !removed {
		t.Fatalf("Untrust() = %v, %v, want true", removed, err)
	}

	trusted, err := IsTrusted(dir)
	if err != nil {
		t.Fatalf("IsTrusted() error = %v", err)
	}
	if trusted {
		t.Fatalf("IsTrusted() = true, want false after Untrust()")
	}
}

func TestUntrustAbsentIsNoOp(t *testing.T) {
	setUserConfigRoot(t)
	dir := t.TempDir()

	// Untrust on an absent path (empty store) must not error.
	if removed, err := Untrust(dir); err != nil || removed {
		t.Fatalf("Untrust() on absent path = %v, %v, want false", removed, err)
	}

	// And also when the store exists but does not contain the path.
	other := t.TempDir()
	if err := Trust(other); err != nil {
		t.Fatalf("Trust() error = %v", err)
	}
	if removed, err := Untrust(dir); err != nil || removed {
		t.Fatalf("Untrust() on absent-but-nonempty store = %v, %v, want false", removed, err)
	}
}

func TestNormalizationTrailingDot(t *testing.T) {
	setUserConfigRoot(t)
	dir := t.TempDir()

	if err := Trust(dir); err != nil {
		t.Fatalf("Trust() error = %v", err)
	}

	// Query with a non-canonical trailing "/." that resolves to the same target.
	query := filepath.Join(dir, ".")
	trusted, err := IsTrusted(query)
	if err != nil {
		t.Fatalf("IsTrusted(%q) error = %v", query, err)
	}
	if !trusted {
		t.Fatalf("IsTrusted(%q) = false, want true (non-canonical form of a trusted path)", query)
	}
}

func TestNormalizationSymlinkAlias(t *testing.T) {
	setUserConfigRoot(t)
	target := t.TempDir()
	if err := Trust(target); err != nil {
		t.Fatalf("Trust() error = %v", err)
	}

	// A symlink that resolves to the trusted target must match.
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("os.Symlink unsupported on this platform: %v", err)
	}

	trusted, err := IsTrusted(link)
	if err != nil {
		t.Fatalf("IsTrusted(%q) error = %v", link, err)
	}
	if !trusted {
		t.Fatalf("IsTrusted(%q) = false, want true (symlink alias of a trusted path)", link)
	}
}

func TestIsTrustedEmptyRoot(t *testing.T) {
	setUserConfigRoot(t)

	trusted, err := IsTrusted("")
	if err != nil {
		t.Fatalf("IsTrusted(\"\") error = %v, want nil", err)
	}
	if trusted {
		t.Fatalf("IsTrusted(\"\") = true, want false")
	}
}

func TestIsTrustedFailClosedOnReadError(t *testing.T) {
	setUserConfigRoot(t)
	dir := t.TempDir()

	// Create trust.json as a DIRECTORY so os.ReadFile fails with a non-ErrNotExist
	// error. This is portable (unlike chmod 0o000, a no-op under root and on Windows).
	if err := os.MkdirAll(filepath.Dir(storePath(t)), 0o700); err != nil {
		t.Fatalf("mkdir store parent: %v", err)
	}
	if err := os.MkdirAll(storePath(t), 0o700); err != nil {
		t.Fatalf("mkdir store path as directory: %v", err)
	}

	trusted, err := IsTrusted(dir)
	if err == nil {
		t.Fatalf("IsTrusted() error = nil, want non-nil for an unreadable store")
	}
	if trusted {
		t.Fatalf("IsTrusted() = true, want false (fail-closed) on a read error")
	}
}

func TestPersistedFileAndDirModes(t *testing.T) {
	setUserConfigRoot(t)
	dir := t.TempDir()

	if err := Trust(dir); err != nil {
		t.Fatalf("Trust() error = %v", err)
	}

	path := storePath(t)
	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat store file: %v", err)
	}
	if runtime.GOOS != "windows" {
		if got := fileInfo.Mode().Perm(); got != 0o600 {
			t.Fatalf("store file mode = %o, want 0600", got)
		}
		dirInfo, err := os.Stat(filepath.Dir(path))
		if err != nil {
			t.Fatalf("stat store dir: %v", err)
		}
		if got := dirInfo.Mode().Perm(); got != 0o700 {
			t.Fatalf("store dir mode = %o, want 0700", got)
		}
	}
}

// storePath returns the on-disk trust store path under the redirected config root.
func storePath(t *testing.T) string {
	t.Helper()
	p, err := storeFilePath()
	if err != nil {
		t.Fatalf("storeFilePath() error = %v", err)
	}
	return p
}

// TestIsTrustedSymlinkRetargetNotTrusted is a regression test for the false
// positive an external adversarial review found: IsTrusted must compare stored
// entries as canonical literals and only normalize the incoming query, so a
// trusted path later replaced by a symlink to attacker content does NOT stay
// trusted. If IsTrusted re-normalizes stored entries, the stored path re-resolves
// through the new symlink and matches (fail-open).
func TestIsTrustedSymlinkRetargetNotTrusted(t *testing.T) {
	setUserConfigRoot(t)
	base := t.TempDir()
	real := filepath.Join(base, "repo")
	attacker := filepath.Join(base, "attacker")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(attacker, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := Trust(real); err != nil {
		t.Fatalf("Trust(real): %v", err)
	}
	if ok, err := IsTrusted(real); err != nil || !ok {
		t.Fatalf("real dir should be trusted before retarget: ok=%v err=%v", ok, err)
	}

	// Replace the trusted real directory with a symlink to attacker content.
	if err := os.Remove(real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(attacker, real); err != nil {
		t.Skipf("symlink unsupported on this platform: %v", err)
	}

	ok, err := IsTrusted(real)
	if err != nil {
		t.Fatalf("IsTrusted after retarget: %v", err)
	}
	if ok {
		t.Fatal("SECURITY: a trusted path replaced by a symlink to other content is still trusted (false positive)")
	}
}

func wantTrust(t *testing.T, workspaceRoot string, want bool) {
	t.Helper()
	if got, err := IsTrusted(workspaceRoot); err != nil || got != want {
		t.Errorf("IsTrusted(%q) = %v, %v, want %v", filepath.Base(workspaceRoot), got, err, want)
	}
}

// end is what happens before a command that can write in the roots.
func end(t *testing.T, roots ...string) {
	t.Helper()
	if err := EndWithoutSettings(roots); err != nil {
		t.Fatal(err)
	}
}

func TestEndWithoutSettings(t *testing.T) {
	setUserConfigRoot(t)
	parent := t.TempDir()
	in := func(names ...string) string { return filepath.Join(append([]string{parent}, names...)...) }
	for _, dir := range []string{in("work", "nested"), in("work", "kept", ".zero"), in("work", "gone"), in("work", "..name"), in("work-2")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Nothing to end. Nothing is written then, and no command waits for the lock.
	end(t, in("work"))
	if _, err := os.Stat(filepath.Dir(storePath(t))); !os.IsNotExist(err) {
		t.Errorf("the folder of the store was made: %v", err)
	}

	trusted := map[string]bool{
		in("work"):           false,
		in("work", "nested"): false,
		in("work", "..name"): false,
		in("work", "gone"):   false, // a command can make it again
		in("work", "kept"):   true,
		in("work-2"):         true,
		parent:               true, // the command cannot write there
	}
	for root := range trusted {
		if err := Trust(root); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(in("work", "gone")); err != nil {
		t.Fatal(err)
	}
	// The sandbox has its own spelling of the path.
	end(t, in("other"), parent+string(filepath.Separator)+"."+string(filepath.Separator)+"work")
	for root, want := range trusted {
		wantTrust(t, root, want)
	}

	// The user looks at the new settings and trusts them.
	if err := errors.Join(os.Mkdir(in("work", ".zero"), 0o755), Trust(in("work"))); err != nil {
		t.Fatal(err)
	}
	end(t, in("work"))
	wantTrust(t, in("work"), true)
}

// The user makes .zero and trusts it while a command waits to change the store.
func TestTrustGivenInTheMeantimeStays(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(root string) error
		fails  bool
	}{
		"trusted again": {change: func(root string) error { return os.Mkdir(filepath.Join(root, ".zero"), 0o755) }},
		// No system takes such a name.
		"cannot tell": {fails: true, change: func(root string) error {
			return saveStore(store{Trusted: []string{root, filepath.Join(root, "a\x00b")}})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			setUserConfigRoot(t)
			root, err := normalize(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := Trust(root); err != nil {
				t.Fatal(err)
			}
			// When it asks for the lock it has seen that there is no .zero.
			t.Cleanup(func() { lockStore = config.LockFile })
			lockStore = func(path string) (func() error, error) {
				if err := tc.change(root); err != nil {
					t.Error(err)
				}
				return config.LockFile(path)
			}
			if err := EndWithoutSettings([]string{root}); (err != nil) != tc.fails {
				t.Errorf("error = %v", err)
			}
			lockStore = config.LockFile
			wantTrust(t, root, true)
		})
	}
}

// The command does not run if Zero cannot tell whether the trust ended.
func TestEndWithoutSettingsReportsErrors(t *testing.T) {
	setUserConfigRoot(t)
	root := t.TempDir()
	stored, err := normalize(root)
	if err != nil {
		t.Fatal(err)
	}
	// No system takes such a name.
	if err := saveStore(store{Trusted: []string{filepath.Join(stored, "a\x00b")}}); err != nil {
		t.Fatal(err)
	}
	if err := EndWithoutSettings([]string{root}); err == nil {
		t.Error("no error for a folder that cannot be looked at")
	}
	if err := errors.Join(os.Remove(storePath(t)), os.Mkdir(storePath(t), 0o700)); err != nil {
		t.Fatal(err)
	}
	if err := EndWithoutSettings([]string{root}); err == nil || !strings.Contains(err.Error(), "end the trust in projects without .zero") {
		t.Errorf("error for a store that cannot be read = %v", err)
	}
}

// A damaged store stops neither commands nor a new trust, and what was in it is not
// trusted again.
func TestDamagedStoreIsSetAside(t *testing.T) {
	for name, content := range map[string]string{"empty": "", "zeros": "\x00\x00\x00", "half": "{\"trusted\": ["} {
		t.Run(name, func(t *testing.T) {
			setUserConfigRoot(t)
			path, err := storeFilePath()
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			for _, change := range []func() error{
				func() error { return EndWithoutSettings([]string{root}) },
				func() error { return Trust(root) },
			} {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				if trusted, err := IsTrusted(root); err == nil || trusted {
					t.Errorf("IsTrusted() = %v, %v, want an error", trusted, err)
				}
				if err := change(); err != nil {
					t.Error(err)
				}
				if got, err := os.ReadFile(path + ".damaged"); err != nil || string(got) != content {
					t.Errorf("the damaged store is now %q, %v", got, err)
				}
				if _, err := loadStore(); err != nil {
					t.Error(err)
				}
			}
			wantTrust(t, root, true)
		})
	}
}

// A folder has one trust, no matter which junction leads to it.
func TestJunctionsHaveTheTrustOfTheirFolder(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("there are only junctions on Windows")
	}
	setUserConfigRoot(t)
	parent := t.TempDir()
	folder, other, link := filepath.Join(parent, "folder"), filepath.Join(parent, "other"), filepath.Join(parent, "link")
	lead := func(to string) {
		t.Helper()
		_ = os.Remove(link)
		if err := os.MkdirAll(to, 0o755); err != nil {
			t.Fatal(err)
		}
		if output, err := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", link, to).CombinedOutput(); err != nil {
			t.Fatalf("mklink: %v\n%s", err, output)
		}
	}
	lead(folder)
	for _, used := range []string{folder, link} {
		if err := Trust(link); err != nil {
			t.Fatal(err)
		}
		wantTrust(t, link, true)
		wantTrust(t, folder, true)
		end(t, used)
		wantTrust(t, link, false)
		wantTrust(t, folder, false)
	}
	// The user can still remove a project whose folder is gone.
	gone := filepath.Join(link, "gone")
	if err := errors.Join(os.Mkdir(gone, 0o755), Trust(gone), os.Remove(gone)); err != nil {
		t.Fatal(err)
	}
	if removed, err := Untrust(gone); err != nil || !removed {
		t.Error("removed a project that is gone: ", removed, err)
	}
	if err := Trust(link); err != nil {
		t.Fatal(err)
	}
	lead(other)
	wantTrust(t, link, false)

	// An entry of an older version does not count, and can be removed.
	if err := saveStore(store{Trusted: []string{link}}); err != nil {
		t.Fatal(err)
	}
	wantTrust(t, link, false)
	if removed, err := Untrust(link); err != nil || !removed {
		t.Fatal(removed, err)
	}
	if list, err := List(); err != nil || len(list) != 0 {
		t.Errorf("List() = %q, %v", list, err)
	}
}

// Each session changes the store by itself, and none may undo what another one did.
func TestTrustEndsInManySessionsAtOnce(t *testing.T) {
	setUserConfigRoot(t)
	// The lock has no queue, so on a busy computer one session can miss it for longer than
	// the limit. This is about what the sessions write, not about how long they wait.
	t.Cleanup(func() { lockStore = config.LockFile })
	lockStore = func(path string) (unlock func() error, err error) {
		for range 12 {
			if unlock, err = config.LockFile(path); !errors.Is(err, config.ErrLockUnavailable) {
				break
			}
		}
		return unlock, err
	}
	roots := make([]string, 8)
	for i := range roots {
		roots[i] = t.TempDir()
		if err := Trust(roots[i]); err != nil {
			t.Fatal(err)
		}
	}
	// Every command in another project reads the store meanwhile. Windows cannot replace a
	// file that is open, so there has to be some time between the commands.
	other, done := t.TempDir(), make(chan struct{})
	var readers sync.WaitGroup
	for range 3 {
		readers.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				if err := EndWithoutSettings([]string{other}); err != nil {
					t.Error("in another project: ", err)
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
	errs := make(chan error, len(roots))
	for _, root := range roots {
		go func() {
			err := EndWithoutSettings([]string{root})
			for range 4 {
				err = errors.Join(err, Trust(root), EndWithoutSettings([]string{root}))
			}
			errs <- err
		}()
	}
	for range roots {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	close(done)
	readers.Wait()
	for _, root := range roots {
		wantTrust(t, root, false)
	}
}
