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
	want := map[string]string{filepath.Join(base, "JUNCTION"): filepath.Join(target, "Inner", "Deep")}
	if link := filepath.Join(base, "Link"); os.Symlink(junction, link) == nil {
		want[link] = filepath.Join(junction, "INNER", "deep")
	}
	for folder, want := range want {
		if got := NormalizePrefixForRoot(filepath.Join(folder, "INNER", "deep"), t.TempDir()); got != want {
			t.Errorf("in %q: got %q, want %q", folder, got, want)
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
