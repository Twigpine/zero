package execution

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestChangeObserverReportsCreateModifyAndDelete(t *testing.T) {
	root := t.TempDir()
	modified := filepath.Join(root, "modified.txt")
	deleted := filepath.Join(root, "deleted.txt")
	if err := os.WriteFile(modified, []byte("before"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(deleted, []byte("delete"), 0o644); err != nil {
		t.Fatal(err)
	}
	observer := NewChangeObserver(root)
	if err := os.WriteFile(modified, []byte("after!"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(deleted); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "created.ts"), []byte("export {}"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := []Change{
		{Path: "deleted.txt", Kind: ChangeDeleted},
		{Path: "modified.txt", Kind: ChangeModified},
		{Path: "src/created.ts", Kind: ChangeCreated},
	}
	if got := observer.Changes(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Changes() = %#v, want %#v", got, want)
	}
}

// Only the first 32 MiB of a workspace are hashed. A command that adds or
// removes a small file moves that limit, and the files next to it must not show
// up as modified.
func TestChangeObserverIgnoresFilesAtTheHashLimit(t *testing.T) {
	const files = maxTotalHashedBytes/maxHashedFileBytes + 4
	root := t.TempDir()
	path := func(index int) string { return filepath.Join(root, fmt.Sprintf("big-%02d.bin", index)) }
	for index := range files {
		if err := os.WriteFile(path(index), bytes.Repeat([]byte{byte(index)}, maxHashedFileBytes), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	small := filepath.Join(root, "a-small.txt")

	observer := NewChangeObserver(root)
	if err := os.WriteFile(small, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := observer.Changes(), []Change{{Path: "a-small.txt", Kind: ChangeCreated}}; !reflect.DeepEqual(got, want) {
		t.Errorf("after adding a file: Changes() = %+v, want %+v", got, want)
	}

	observer = NewChangeObserver(root)
	if err := os.Remove(small); err != nil {
		t.Fatal(err)
	}
	if got, want := observer.Changes(), []Change{{Path: "a-small.txt", Kind: ChangeDeleted}}; !reflect.DeepEqual(got, want) {
		t.Errorf("after removing it: Changes() = %+v, want %+v", got, want)
	}

	// The last file is over the limit both times, so its size and time decide.
	observer = NewChangeObserver(root)
	if err := os.WriteFile(path(files-1), []byte("shorter"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := observer.Changes(), []Change{{Path: filepath.Base(path(files - 1)), Kind: ChangeModified}}; !reflect.DeepEqual(got, want) {
		t.Errorf("after rewriting a file over the limit: Changes() = %+v, want %+v", got, want)
	}
}

func TestSameFingerprint(t *testing.T) {
	hashed := fileFingerprint{Mode: 0o644, Size: 3, ModTime: 7, Digest: sha256.Sum256([]byte("one")), Hashed: true}
	rewritten := hashed
	rewritten.Digest = sha256.Sum256([]byte("two"))
	unread := fileFingerprint{Mode: 0o644, Size: 3, ModTime: 7}
	grown, touched, executable := unread, unread, unread
	grown.Size, touched.ModTime, executable.Mode = 4, 8, 0o755

	for name, test := range map[string]struct {
		other fileFingerprint
		want  bool
	}{
		"same":                              {hashed, true},
		"other content, same size and time": {rewritten, false},
		"read only once":                    {unread, true},
		"read only once, other size":        {grown, false},
		"read only once, other time":        {touched, false},
		"read only once, other mode":        {executable, false},
	} {
		if before, after := sameFingerprint(hashed, test.other), sameFingerprint(test.other, hashed); before != test.want || after != test.want {
			t.Errorf("%s: got %v and, the other way round, %v, want %v", name, before, after, test.want)
		}
	}
}

func TestChangeObserverSkipsControlMetadataAndSummarizesGeneratedTrees(t *testing.T) {
	root := t.TempDir()
	observer := NewChangeObserver(root)
	for _, path := range []string{
		filepath.Join(root, ".zero", "config.json"),
		filepath.Join(root, ".agents", "skills", "x"),
		filepath.Join(root, ".git", "config"),
		filepath.Join(root, "node_modules", "pkg", "index.js"),
		filepath.Join(root, "dist", "bundle.js"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("generated"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want := []Change{
		{Path: "dist/", Kind: ChangeCreated, Aggregated: true, Count: 1},
		{Path: "node_modules/", Kind: ChangeCreated, Aggregated: true, Count: 1},
	}
	if got := observer.Changes(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Changes() = %#v, want generated summaries without control metadata %#v", got, want)
	}
}

func writeNumberedFiles(t *testing.T, root string, count int) []string {
	t.Helper()
	paths := make([]string, count)
	for index := range paths {
		paths[index] = filepath.Join(root, fmt.Sprintf("file-%03d.txt", index))
		if err := os.WriteFile(paths[index], []byte(fmt.Sprintf("content %03d", index)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return paths
}

// A command can put a file's old time back (cp -p, touch -r, tar -x), and a
// coarse filesystem clock can give two writes the same time. Size and time then
// say nothing happened; only the content shows it.
func TestChangeObserverReportsRewriteWithSameSizeAndTime(t *testing.T) {
	root := t.TempDir()
	paths := writeNumberedFiles(t, root, 200)
	observer := NewChangeObserver(root)

	want := []Change{}
	for _, index := range []int{3, 77, 199} {
		before, err := os.Stat(paths[index])
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(paths[index], []byte(fmt.Sprintf("rewrite %03d", index)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(paths[index], before.ModTime(), before.ModTime()); err != nil {
			t.Fatal(err)
		}
		after, err := os.Stat(paths[index])
		if err != nil {
			t.Fatal(err)
		}
		if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
			t.Fatalf("setup: size and time must match, got %v and %v", before, after)
		}
		want = append(want, Change{Path: filepath.Base(paths[index]), Kind: ChangeModified})
	}
	if got := observer.Changes(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Changes() = %#v, want %#v", got, want)
	}
}

func TestSnapshotReadsSeveralFilesAtOnce(t *testing.T) {
	root := t.TempDir()
	writeNumberedFiles(t, root, 20)

	const together = 4
	var arrived atomic.Int32
	var once sync.Once
	enough := make(chan struct{})
	files, ok := snapshotWorkspaceWith(root, maxObservedFiles, func(path string, buffer []byte) ([sha256.Size]byte, error) {
		if arrived.Add(1) >= together {
			once.Do(func() { close(enough) })
		}
		select {
		case <-enough:
		case <-time.After(10 * time.Second):
			t.Errorf("only %d files were being read at once, want %d", arrived.Load(), together)
			once.Do(func() { close(enough) })
		}
		return hashObservedFile(path, buffer)
	})
	if !ok || len(files) != 20 {
		t.Fatalf("snapshot has %d files, ok=%v, want all 20", len(files), ok)
	}
	for path, fingerprint := range files {
		content := "content " + path[len("file-"):len("file-000")]
		if !fingerprint.Hashed || fingerprint.Digest != sha256.Sum256([]byte(content)) {
			t.Fatalf("%s has the wrong digest", path)
		}
	}
}

func TestSnapshotKeepsFilesItCannotRead(t *testing.T) {
	root := t.TempDir()
	writeNumberedFiles(t, root, 10)
	files, ok := snapshotWorkspaceWith(root, maxObservedFiles, func(path string, buffer []byte) ([sha256.Size]byte, error) {
		if filepath.Base(path) == "file-004.txt" {
			return [sha256.Size]byte{1}, errors.New("in use by another process")
		}
		return hashObservedFile(path, buffer)
	})
	if !ok || len(files) != 10 {
		t.Fatalf("snapshot has %d files, ok=%v, want all 10", len(files), ok)
	}
	for path, fingerprint := range files {
		if readable := path != "file-004.txt"; fingerprint.Hashed != readable || (!readable && fingerprint.Digest != [sha256.Size]byte{}) {
			t.Fatalf("%s: hashed=%v digest=%x", path, fingerprint.Hashed, fingerprint.Digest)
		}
	}
}

// Only the first 32 MiB that can be read are hashed. Files that cannot be read
// must not use that up, or a rewrite of a later file with the same size and time
// goes unnoticed.
func TestSnapshotUnreadableFilesLeaveTheHashLimitAlone(t *testing.T) {
	const fits = maxTotalHashedBytes / maxHashedFileBytes
	root := t.TempDir()
	create := func(name string, size int64) {
		t.Helper()
		file, err := os.Create(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(file.Truncate(size), file.Close()); err != nil {
			t.Fatal(err)
		}
	}
	// Two full rounds of files that cannot be read, then one byte more than fits.
	for index := range 2 * fits {
		create(fmt.Sprintf("a-locked-%02d.bin", index), maxHashedFileBytes)
	}
	for index := range fits {
		create(fmt.Sprintf("b-open-%02d.bin", index), maxHashedFileBytes)
	}
	create("c-last.txt", 1)

	var mu sync.Mutex
	reads := make(map[string]int)
	files, ok := snapshotWorkspaceWith(root, maxObservedFiles, func(path string, _ []byte) ([sha256.Size]byte, error) {
		name := filepath.Base(path)
		mu.Lock()
		defer mu.Unlock()
		reads[name]++
		if strings.HasPrefix(name, "a-locked") {
			return [sha256.Size]byte{}, errors.New("in use by another process")
		}
		return sha256.Sum256([]byte(name)), nil
	})
	if !ok || len(files) != 3*fits+1 {
		t.Fatalf("snapshot has %d files, ok=%v, want %d", len(files), ok, 3*fits+1)
	}
	for name, fingerprint := range files {
		if want := strings.HasPrefix(name, "b-open"); fingerprint.Hashed != want {
			t.Errorf("%s: hashed=%v, want %v", name, fingerprint.Hashed, want)
		}
		if reads[name] > 1 {
			t.Errorf("%s was read %d times", name, reads[name])
		}
	}
}

// The snapshot of a workspace with too many files is thrown away, so reading
// their contents first would only delay the command.
func TestSnapshotOverTheFileLimitReadsNothing(t *testing.T) {
	root := t.TempDir()
	writeNumberedFiles(t, root, 6)
	var reads atomic.Int32
	count := func(path string, buffer []byte) ([sha256.Size]byte, error) {
		reads.Add(1)
		return hashObservedFile(path, buffer)
	}
	if _, ok := snapshotWorkspaceWith(root, 5, count); ok || reads.Load() != 0 {
		t.Fatalf("over the limit: ok=%v after %d reads, want no snapshot and no reads", ok, reads.Load())
	}
	if files, ok := snapshotWorkspaceWith(root, 6, count); !ok || len(files) != 6 || reads.Load() != 6 {
		t.Fatalf("at the limit: ok=%v with %d files and %d reads, want 6 of each", ok, len(files), reads.Load())
	}
}
