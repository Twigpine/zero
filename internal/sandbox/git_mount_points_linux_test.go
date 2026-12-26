//go:build linux

package sandbox

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func gitMountPointProfile(root string) PermissionProfile {
	return PermissionProfile{FileSystem: FileSystemPolicy{
		Kind:       FileSystemRestricted,
		WriteRoots: []WritableRoot{{Root: root, ReadOnlySubpaths: gitMetadataWriteCarveouts(root)}},
	}}
}

// makeTree creates paths under root. One that ends in a slash is a directory.
func makeTree(t *testing.T, root string, paths ...string) {
	t.Helper()
	for _, path := range paths {
		full := filepath.Join(root, path)
		if strings.HasSuffix(path, "/") {
			if err := os.MkdirAll(full, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func treeOf(t *testing.T, root string) []string {
	t.Helper()
	paths := []string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == root {
			return err
		}
		name, _ := filepath.Rel(root, path)
		if entry.IsDir() {
			name += "/"
		}
		paths = append(paths, name)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func TestGitMountPointsAreRemoved(t *testing.T) {
	mounts := []string{".git/hooks/", ".git/config/"}
	for name, test := range map[string]struct {
		before, during, after []string
	}{
		"no repository":        {nil, mounts, []string{}},
		"left by an older run": {mounts, nil, []string{}},
		"empty .git":           {[]string{".git/"}, mounts, []string{".git/"}},
		"repository":           {[]string{".git/config", ".git/HEAD", ".git/hooks/x"}, nil, []string{".git/", ".git/HEAD", ".git/config", ".git/hooks/", ".git/hooks/x"}},
		"without hooks":        {[]string{".git/config", ".git/HEAD"}, []string{".git/hooks/"}, []string{".git/", ".git/HEAD", ".git/config"}},
		"own empty hooks":      {[]string{".git/config", ".git/hooks/"}, nil, []string{".git/", ".git/config", ".git/hooks/"}},
		"written meanwhile":    {nil, append([]string{".git/HEAD"}, mounts...), []string{".git/", ".git/HEAD"}},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			makeTree(t, root, test.before...)
			held, err := holdGitMountPoints(gitMountPointProfile(root), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			makeTree(t, root, test.during...)
			releaseGitMountPoints(held)
			if got := treeOf(t, root); !slices.Equal(got, test.after) {
				t.Errorf("left %q, want %q", got, test.after)
			}
		})
	}
}

func TestGitMountPointsStayForAnotherSandbox(t *testing.T) {
	root := t.TempDir()
	hold := func() []gitMountPoint {
		held, err := holdGitMountPoints(gitMountPointProfile(root), time.Second)
		if err != nil || len(held) != 1 {
			t.Fatalf("held = %v, error = %v", held, err)
		}
		return held
	}
	first := hold()
	makeTree(t, root, ".git/hooks/", ".git/config/")
	second := hold()
	releaseGitMountPoints(first)
	if got := treeOf(t, root); len(got) != 3 {
		t.Fatalf("left %q while another sandbox runs, want all", got)
	}
	releaseGitMountPoints(second)
	if got := treeOf(t, root); len(got) != 0 {
		t.Fatalf("left %q, want nothing", got)
	}
}

// A linked .git is the .git of another folder, where a sandbox can run as well.
func TestGitMountPointsBehindALink(t *testing.T) {
	dir := t.TempDir()
	makeTree(t, dir, "real/.git/config", "linked/")
	if err := os.Symlink(filepath.Join(dir, "real", ".git"), filepath.Join(dir, "linked", ".git")); err != nil {
		t.Fatal(err)
	}
	hold := func(name string) []gitMountPoint {
		held, err := holdGitMountPoints(gitMountPointProfile(filepath.Join(dir, name)), time.Second)
		if err != nil || len(held) != 1 {
			t.Fatalf("held = %v, error = %v", held, err)
		}
		return held
	}
	hooks := filepath.Join(dir, "real", ".git", "hooks")
	real := hold("real")
	makeTree(t, dir, "real/.git/hooks/")
	linked := hold("linked")
	releaseGitMountPoints(real)
	if missing(hooks) {
		t.Fatal("hooks was removed while the other sandbox runs")
	}
	releaseGitMountPoints(linked)

	// A command could have made the link, so nothing is removed through it.
	other := filepath.Join(dir, "other")
	makeTree(t, dir, "other/config/", "planted/")
	if err := os.Symlink(other, filepath.Join(dir, "planted", ".git")); err != nil {
		t.Fatal(err)
	}
	releaseGitMountPoints(hold("planted"))
	if got := treeOf(t, other); !slices.Equal(got, []string{"config/"}) {
		t.Errorf("left %q behind the link, want config", got)
	}
}

func TestGitMountPointsNeedAReadableFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can open every folder")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0o333); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(root, 0o755)
	if held, err := holdGitMountPoints(gitMountPointProfile(root), time.Second); err == nil {
		t.Fatalf("held = %v, want an error", held)
	}
}

// Without the lock, another sandbox could take the write protection away.
func TestGitMountPointsNeedTheLock(t *testing.T) {
	root := t.TempDir()
	dir, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if held, err := holdGitMountPoints(gitMountPointProfile(root), 30*time.Millisecond); err == nil || !strings.Contains(err.Error(), root) {
		t.Fatalf("held = %v, error = %v, want an error that names the folder", held, err)
	}
}
