package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Outside the root, the function has to name a path exactly as EvalSymlinks does.
// Policy entries are resolved with that, and a path with another name would not match
// the entry that denies it.
func TestNormalizePrefixForRootAgreesWithEvalSymlinks(t *testing.T) {
	base := t.TempDir()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(base, "Some Folder", "Inner.Folder")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(folder, "File.txt")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	paths := []string{base, folder, file}
	if link := filepath.Join(base, "link"); os.Symlink(filepath.Dir(folder), link) == nil {
		paths = append(paths, link, filepath.Join(link, "Inner.Folder"), filepath.Join(link, "Inner.Folder", "File.txt"))
	}
	if runtime.GOOS == "windows" {
		for _, path := range paths {
			paths = append(paths, strings.ToLower(path), strings.ToUpper(path))
		}
	}
	for _, path := range paths {
		want, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := NormalizePrefixForRoot(path, root); got != want {
			t.Errorf("NormalizePrefixForRoot(%q) = %q, want %q", path, got, want)
		}
		// What does not exist keeps its name.
		if got := NormalizePrefixForRoot(filepath.Join(path, "New", "File"), root); got != filepath.Join(want, "New", "File") {
			t.Errorf("below %q: got %q", path, got)
		}
	}
}

// madeSymlink reports whether link could be made. Windows refuses that to an ordinary
// user. A test that goes on without the link then shows a skipped part. The checks of a
// pull request run with the right to make links, so there it is a failure.
func madeSymlink(t *testing.T, target, link string) bool {
	t.Helper()
	err := os.Symlink(target, link)
	if err != nil && os.Getenv("CI") != "" {
		t.Fatalf("the checks have to cover symlinks: %v", err)
	}
	if err != nil {
		t.Run("symlinks", func(t *testing.T) { t.Skipf("not checked: %v", err) })
	}
	return err == nil
}

// A junction outside of the root is followed, as a symlink is. EvalSymlinks stops at a
// junction that a symlink leads to. What is below that one stays as it was written, so
// that nothing looks as if it were somewhere else.
func TestNormalizePrefixForRootFollowsAJunction(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only Windows has junctions")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(base, "Target")
	if err := os.MkdirAll(filepath.Join(target, "Inner", "Deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	junction := filepath.Join(base, "Junction")
	mklink := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", "Junction", "Target")
	mklink.Dir = base
	if output, err := mklink.CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v: %s", err, output)
	}
	want := filepath.Join(target, "Inner", "Deep")
	paths := []string{filepath.Join(base, "JUNCTION", "INNER", "deep")}
	// A symlink can lead to a junction, or to something below one.
	link, below := filepath.Join(base, "Link"), filepath.Join(base, "Below")
	links := madeSymlink(t, junction, link) && madeSymlink(t, filepath.Join(junction, "Inner"), below)
	if links {
		paths = append(paths, filepath.Join(link, "INNER", "deep"), filepath.Join(below, "deep"))
	}
	for _, path := range paths {
		if got := NormalizePrefixForRoot(path, t.TempDir()); got != want {
			t.Errorf("%q: got %q, want %q", path, got, want)
		}
	}
	// The name of a root can have a junction in it.
	root := filepath.Join(junction, "Inner")
	paths = []string{filepath.Join(root, "Deep")}
	if links {
		paths = append(paths, filepath.Join(link, "Inner", "Deep"))
	}
	for _, path := range paths {
		if got, want := NormalizePrefixForRoot(path, root), filepath.Join(root, "Deep"); got != want {
			t.Errorf("%q in %q: got %q, want %q", path, root, got, want)
		}
	}
}

func BenchmarkNormalizePrefixForRoot(b *testing.B) {
	path := filepath.Join(b.TempDir(), "one", "two", "three")
	if err := os.MkdirAll(path, 0o755); err != nil {
		b.Fatal(err)
	}
	root := b.TempDir()
	for b.Loop() {
		NormalizePrefixForRoot(path, root)
	}
}
