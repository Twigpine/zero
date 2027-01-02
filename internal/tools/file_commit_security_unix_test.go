//go:build linux || darwin

package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// overwriteWithEachTool runs prepare on a fresh file, replaces its content
// through one of the file tools, and hands the result to check.
func overwriteWithEachTool(t *testing.T, prepare, check func(t *testing.T, path string)) {
	t.Helper()
	for _, testCase := range []struct {
		name string
		run  func(dir string) Result
	}{
		{"write_file", func(dir string) Result {
			return NewScopedWriteFileTool(dir, nil).Run(context.Background(), map[string]any{
				"path": "a.txt", "content": "new\n", "overwrite": true,
			})
		}},
		{"edit_file", func(dir string) Result {
			return NewScopedEditFileTool(dir, nil).Run(context.Background(), map[string]any{
				"path": "a.txt", "old_string": "old", "new_string": "new",
			})
		}},
		{"apply_patch", func(dir string) Result {
			return NewScopedApplyPatchTool(dir, nil).Run(context.Background(), map[string]any{
				"patch": "*** Begin Patch\n*** Update File: a.txt\n@@\n-old\n+new\n*** End Patch\n",
			})
		}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "a.txt")
			if err := os.WriteFile(path, []byte("old\n"), 0o640); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0o640); err != nil { // whatever the umask is
				t.Fatal(err)
			}
			prepare(t, path)
			if result := testCase.run(dir); result.Status != StatusOK {
				t.Fatalf("overwrite failed: %s", result.Output)
			}
			if content, err := os.ReadFile(path); err != nil || string(content) != "new\n" {
				t.Fatalf("content = %q, %v", content, err)
			}
			check(t, path)
		})
	}
}

func setExtendedAttribute(t *testing.T, path, name string, value []byte) {
	t.Helper()
	err := unix.Setxattr(path, name, value, 0)
	if errors.Is(err, unix.ENOTSUP) {
		t.Skipf("no %s on this filesystem", name)
	}
	if err != nil {
		t.Fatalf("setting %s: %v", name, err)
	}
}

func extendedAttributeOf(t *testing.T, path, name string) (string, bool) {
	t.Helper()
	buffer := make([]byte, 4096)
	size, err := unix.Getxattr(path, name, buffer)
	if errors.Is(err, errNoExtendedAttribute) {
		return "", false
	}
	if err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
	return string(buffer[:size]), true
}

func groupOf(t *testing.T, path string) int {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return int(info.Sys().(*syscall.Stat_t).Gid)
}

func TestOverwriteKeepsExtendedAttributes(t *testing.T) {
	overwriteWithEachTool(t, func(t *testing.T, path string) {
		setExtendedAttribute(t, path, "user.zero.note", []byte("kept\x00as is"))
		setExtendedAttribute(t, path, "user.zero.empty", nil)
	}, func(t *testing.T, path string) {
		if value, ok := extendedAttributeOf(t, path, "user.zero.note"); !ok || value != "kept\x00as is" {
			t.Errorf("user.zero.note = %q, present %t", value, ok)
		}
		if value, ok := extendedAttributeOf(t, path, "user.zero.empty"); !ok || value != "" {
			t.Errorf("user.zero.empty = %q, present %t", value, ok)
		}
	})
}

func TestOverwriteKeepsTheGroup(t *testing.T) {
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	var want int
	overwriteWithEachTool(t, func(t *testing.T, path string) {
		current := groupOf(t, path)
		index := slices.IndexFunc(groups, func(gid int) bool {
			// A volume mounted without ownership accepts the change and drops it.
			return gid != current && os.Chown(path, -1, gid) == nil && groupOf(t, path) == gid
		})
		if index < 0 {
			t.Skip("no second group that a file here can be given")
		}
		want = groups[index]
	}, func(t *testing.T, path string) {
		if got := groupOf(t, path); got != want {
			t.Errorf("group = %d, want %d", got, want)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
			t.Errorf("mode = %v, %v, want 0640", info.Mode(), err)
		}
	})
}

// A file whose group the writer does not belong to can still be edited, but its
// group bits must not pass to the group that the new file ends up with.
func TestLostGroupDoesNotWidenAccess(t *testing.T) {
	staged, err := os.Create(filepath.Join(t.TempDir(), "staged"))
	if err != nil {
		t.Fatal(err)
	}
	defer staged.Close()
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	if os.Getuid() == 0 || slices.Contains(groups, 0) || groupOf(t, staged.Name()) == 0 {
		t.Skip("this user may give files to group 0")
	}
	security := &fileSecurity{uid: os.Getuid(), gid: 0}
	if err := applyFileSecurity(staged, security); err != nil {
		t.Fatalf("a group that cannot be carried refused the write: %v", err)
	}
	for mode, want := range map[os.FileMode]os.FileMode{
		0o660: 0o600, 0o640: 0o600, 0o664: 0o644, 0o644: 0o644, 0o775: 0o755, 0o666: 0o666, 0o604: 0o604,
	} {
		if got := carriedPermissions(mode, security); got != want {
			t.Errorf("mode %04o published as %04o, want %04o", mode, got, want)
		}
	}
}

func TestCarriedGroupKeepsTheMode(t *testing.T) {
	for _, security := range []*fileSecurity{nil, {}} {
		if got := carriedPermissions(0o660, security); got != 0o660 {
			t.Errorf("mode = %04o, want 0660", got)
		}
	}
}

// A file that a patch moves is the same file to its owner, so it keeps them too.
func TestPatchMoveKeepsTheGroupAndExtendedAttributes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("old\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	setExtendedAttribute(t, path, "user.zero.note", []byte("kept"))
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	current := groupOf(t, path)
	for _, gid := range groups {
		if gid != current && os.Chown(path, -1, gid) == nil {
			break
		}
	}
	want := groupOf(t, path)

	result := NewScopedApplyPatchTool(dir, nil).Run(context.Background(), map[string]any{
		"patch": "*** Begin Patch\n*** Update File: a.txt\n*** Move to: sub/b.txt\n@@\n-old\n+new\n*** End Patch\n",
	})
	if result.Status != StatusOK {
		t.Fatalf("move failed: %s", result.Output)
	}
	moved := filepath.Join(dir, "sub", "b.txt")
	if value, ok := extendedAttributeOf(t, moved, "user.zero.note"); !ok || value != "kept" {
		t.Errorf("user.zero.note = %q, present %t", value, ok)
	}
	if got := groupOf(t, moved); got != want {
		t.Errorf("group = %d, want %d", got, want)
	}
	if info, err := os.Stat(moved); err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, %v, want 0640", info.Mode(), err)
	}
}

// Publishing a moved file sets its mode a second time. That must not give the
// group bits back when the group was lost.
func TestPatchMoveKeepsTheNarrowedModeOfALostGroup(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "a.txt"), 0o664); err != nil {
		t.Fatal(err)
	}
	installFileWriteSecurity(t, nil, func(_ *os.File, security *fileSecurity) error {
		security.groupLost = true
		return nil
	})
	result := NewScopedApplyPatchTool(dir, nil).Run(context.Background(), map[string]any{
		"patch": "*** Begin Patch\n*** Update File: a.txt\n*** Move to: b.txt\n@@\n-old\n+new\n*** End Patch\n",
	})
	if result.Status != StatusOK {
		t.Fatalf("move failed: %s", result.Output)
	}
	if info, err := os.Stat(filepath.Join(dir, "b.txt")); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("mode = %v, %v, want 0644", info.Mode(), err)
	}
}

// Without hard links and a rename that never replaces, the moved file is written
// a second time, and that copy
// needs the metadata of the staged one.
func TestPatchMoveWithoutHardLinksKeepsExtendedAttributes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	setExtendedAttribute(t, path, "user.zero.note", []byte("kept"))
	prior := structuredPatchPublishNoReplace
	structuredPatchPublishNoReplace = func(root *os.Root, source, target string, mode os.FileMode, security *fileSecurity, attributes *uint32) (bool, error) {
		return publishStructuredPatchNoReplaceWith(root, source, target, mode, security, attributes,
			func(string, string) error { return errors.New("hard links unsupported") })
	}
	priorRename := fileWriteNoReplaceRename
	fileWriteNoReplaceRename = func(*os.Root, string, string) error { return errors.ErrUnsupported }
	t.Cleanup(func() { structuredPatchPublishNoReplace, fileWriteNoReplaceRename = prior, priorRename })

	const move = "*** Begin Patch\n*** Update File: a.txt\n*** Move to: b.txt\n@@\n-old\n+new\n*** End Patch\n"
	result := NewScopedApplyPatchTool(dir, nil).Run(context.Background(), map[string]any{"patch": move})
	if result.Status != StatusOK {
		t.Fatalf("move failed: %s", result.Output)
	}
	if value, ok := extendedAttributeOf(t, filepath.Join(dir, "b.txt"), "user.zero.note"); !ok || value != "kept" {
		t.Errorf("user.zero.note = %q, present %t", value, ok)
	}
}

// The mode can change after the patch was planned. The newer one counts.
func TestPatchKeepsAModeSetAfterPlanning(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	structuredPatchBeforeCommit = func(structuredPatchChange) {
		if err := os.Chmod(path, 0o600); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { structuredPatchBeforeCommit = nil })
	result := NewScopedApplyPatchTool(dir, nil).Run(context.Background(), map[string]any{
		"patch": "*** Begin Patch\n*** Update File: a.txt\n@@\n-old\n+new\n*** End Patch\n",
	})
	if result.Status != StatusOK {
		t.Fatalf("patch failed: %s", result.Output)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v, want 0600", info.Mode(), err)
	}
}

func TestOverwriteRefusesWhenAnAttributeChangesMeanwhile(t *testing.T) {
	prepare := func(t *testing.T, path string) { setExtendedAttribute(t, path, "user.zero.note", []byte("before")) }
	for name, change := range map[string]func(t *testing.T, path string){
		"changed": func(t *testing.T, path string) { setExtendedAttribute(t, path, "user.zero.note", []byte("after!")) },
		"added":   func(t *testing.T, path string) { setExtendedAttribute(t, path, "user.zero.other", nil) },
		"removed": func(t *testing.T, path string) {
			if err := unix.Removexattr(path, "user.zero.note"); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) { changeWhileStaged(t, prepare, change) })
	}
}

func TestFileSecurityComparesOwnerGroupAndAttributes(t *testing.T) {
	read := func() *fileSecurity {
		return &fileSecurity{uid: 1, gid: 2, attributes: []extendedAttribute{{"b", []byte("2")}, {"a", []byte("1")}}}
	}
	carried := read()
	observed := carried.clone()
	// What applyFileSecurity does to the one it carries.
	slices.Reverse(carried.attributes)
	carried.attributes[0].value, carried.groupLost = []byte("narrowed"), true
	if !observed.equal(read()) {
		t.Errorf("the copy changed along: %+v", observed)
	}
	for name, change := range map[string]func(*fileSecurity){
		"owner":     func(security *fileSecurity) { security.uid = 9 },
		"group":     func(security *fileSecurity) { security.gid = 9 },
		"attribute": func(security *fileSecurity) { security.attributes[1].value = nil },
	} {
		changed := read()
		change(changed)
		if observed.equal(changed) {
			t.Errorf("another %s counts as the same", name)
		}
	}
	reordered := read()
	slices.Reverse(reordered.attributes)
	if !observed.equal(reordered) {
		t.Error("the order of the attributes matters")
	}
}

// Something else can take the name while the new file is staged. Opening a FIFO
// waits for its other end, which would hang the write.
func TestMetadataCheckDoesNotWaitForAFIFO(t *testing.T) {
	for name, flags := range map[string]int{"read": os.O_RDONLY, "write": os.O_WRONLY, "both": os.O_RDWR} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "a.txt")
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			// Renamed and not removed, so that the FIFO cannot get the same inode.
			if err := os.Rename(path, filepath.Join(dir, "old.txt")); err != nil {
				t.Fatal(err)
			}
			if err := unix.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- verifyCarriedMetadata(root, "a.txt", flags, info, nil) }()
			select {
			case err := <-done:
				if !errors.Is(err, errFileChangedDuringWrite) {
					t.Errorf("error = %v, want %v", err, errFileChangedDuringWrite)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("still waiting for the other end of the FIFO")
			}
		})
	}
}
