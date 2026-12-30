package sessions

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// A session that is resumed in another folder has checkpoints of both. Files of
// the second folder must not be restored over files with the same name here.
func TestRewindLeavesFilesAloneThatWereChangedInAnotherFolder(t *testing.T) {
	store, first := newCkStore(t)
	second := t.TempDir()
	mustWriteFile(t, filepath.Join(first, "both.txt"), "first")
	mustWriteFile(t, filepath.Join(first, "mine.txt"), "never touched by the session")
	mustWriteFile(t, filepath.Join(second, "both.txt"), "second")

	capture := func(root string, paths ...string) {
		t.Helper()
		if _, err := store.CaptureToolCheckpoint("s", root, "write_file", paths); err != nil {
			t.Fatal(err)
		}
	}
	// The second folder comes first, so its snapshots are the closest ones to
	// the target. They must not hide the first folder's own snapshot either.
	capture(second, "both.txt", "mine.txt")
	mustWriteFile(t, filepath.Join(second, "both.txt"), "second, edited")
	mustWriteFile(t, filepath.Join(second, "mine.txt"), "made in the second folder")
	capture(second, "both.txt")
	capture(first, "both.txt")
	mustWriteFile(t, filepath.Join(first, "both.txt"), "first, edited")

	report, err := store.ApplyRewind("s", first, 0)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		filepath.Join(first, "both.txt"):  "first",
		filepath.Join(first, "mine.txt"):  "never touched by the session",
		filepath.Join(second, "both.txt"): "second, edited",
		filepath.Join(second, "mine.txt"): "made in the second folder",
	} {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
		} else if string(got) != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	other, err := filepath.EvalSymlinks(second)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(other, "both.txt"), filepath.Join(other, "mine.txt")}; !reflect.DeepEqual(report.Skipped, want) {
		t.Errorf("skipped = %v, want %v", report.Skipped, want)
	}
	if report.FilesRestored != 1 || report.FilesDeleted != 0 {
		t.Errorf("report = %+v, want 1 restored and none deleted", report)
	}
}

func TestRewindKnowsTheSameFolderByAnotherPath(t *testing.T) {
	store, root := newCkStore(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	mustWriteFile(t, filepath.Join(root, "a.txt"), "before")
	if _, err := store.CaptureToolCheckpoint("s", root, "write_file", []string{"a.txt"}); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(root, "a.txt"), "after")
	report, err := store.ApplyRewind("s", link, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(got) != "before" || len(report.Skipped) != 0 {
		t.Fatalf("a.txt = %q, report = %+v", got, report)
	}
}

func TestRewindUsesCheckpointsWithoutARecordedFolder(t *testing.T) {
	store, root := newCkStore(t)
	mustWriteFile(t, filepath.Join(root, "a.txt"), "before")
	path := "a.txt"
	if err := os.Symlink(root, filepath.Join(root, "link")); err == nil {
		path = filepath.Join("link", "a.txt") // links are followed, as before
	}
	payload, ok := store.SnapshotForCheckpoint("s", root, "write_file", []string{path})
	if !ok {
		t.Fatal("no snapshot")
	}
	payload.WorkspaceRoot, payload.WorkspaceBinding, payload.Files[0].Resolved = "", nil, ""
	if _, err := store.AppendEvent("s", AppendEventInput{Type: EventSessionCheckpoint, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(root, "a.txt"), "after")
	if _, err := store.ApplyRewind("s", root, 0); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(got) != "before" {
		t.Fatalf("a.txt = %q, want the older checkpoint restored", got)
	}
}

// Resuming in a folder below (or above) the workspace changes files that the
// workspace has too, so these are restored, under their own path.
func TestRewindRestoresFilesOfAFolderInsideTheWorkspace(t *testing.T) {
	store, root := newCkStore(t)
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(root, "x.txt"), "never touched by the session")
	mustWriteFile(t, filepath.Join(sub, "x.txt"), "at the target")

	for _, step := range []struct{ folder, path, content string }{
		{sub, "x.txt", "after the first edit"},
		{root, filepath.Join("sub", "x.txt"), "after the second edit"},
	} {
		if _, err := store.CaptureToolCheckpoint("s", step.folder, "write_file", []string{step.path}); err != nil {
			t.Fatal(err)
		}
		mustWriteFile(t, filepath.Join(sub, "x.txt"), step.content)
	}

	report, err := store.ApplyRewind("s", root, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(sub, "x.txt")); string(got) != "at the target" {
		t.Errorf("sub/x.txt = %q, want the state at the target", got)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "x.txt")); string(got) != "never touched by the session" {
		t.Errorf("x.txt = %q, want it left alone", got)
	}
	if report.FilesRestored != 1 || len(report.Skipped) != 0 {
		t.Errorf("report = %+v, want 1 restored and none skipped", report)
	}
}

// A folder that was replaced by a link after the checkpoint leads to files that
// the session never touched.
func TestRewindDoesNotFollowALinkMadeAfterTheCheckpoint(t *testing.T) {
	for name, test := range map[string]struct{ captured, path, rewound string }{
		"folder of the file":        {"", filepath.Join("sub", "x.txt"), ""},
		"recorded folder":           {"sub", "x.txt", ""},
		"recorded folder, in there": {"sub", "x.txt", "sub"},
	} {
		t.Run(name, func(t *testing.T) {
			store, root := newCkStore(t)
			sub, other := filepath.Join(root, "sub"), filepath.Join(root, "other")
			for _, folder := range []string{sub, other} {
				if err := os.Mkdir(folder, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := store.CaptureToolCheckpoint("s", filepath.Join(root, test.captured), "write_file", []string{test.path}); err != nil {
				t.Fatal(err)
			}
			mustWriteFile(t, filepath.Join(sub, "x.txt"), "made by the session")
			mustWriteFile(t, filepath.Join(other, "x.txt"), "never touched by the session")
			if err := os.Rename(sub, filepath.Join(root, "moved")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(other, sub); err != nil {
				t.Skipf("no symlinks here: %v", err)
			}
			report, err := store.ApplyRewind("s", filepath.Join(root, test.rewound), 0)
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := os.ReadFile(filepath.Join(other, "x.txt")); string(got) != "never touched by the session" {
				t.Errorf("other/x.txt = %q, want it left alone", got)
			}
			if len(report.Skipped) != 1 || report.FilesDeleted != 0 {
				t.Errorf("report = %+v, want the file skipped", report)
			}
		})
	}
}

// A link that was there before the checkpoint is no reason to skip. The file that
// was changed through it is restored, also when the link leads elsewhere now.
func TestRewindRestoresAFileThatWasChangedThroughALink(t *testing.T) {
	for _, rewound := range []string{"in", ""} {
		t.Run("rewound in /"+rewound, func(t *testing.T) { testRewindThroughALink(t, rewound) })
	}
}

func testRewindThroughALink(t *testing.T, rewound string) {
	store, workspace := newCkStore(t)
	root := filepath.Join(workspace, "in")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	first, second := filepath.Join(root, "first"), filepath.Join(root, "second")
	for _, folder := range []string{first, second} {
		if err := os.Mkdir(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		mustWriteFile(t, filepath.Join(folder, "x.txt"), "before")
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(first, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if _, err := store.CaptureToolCheckpoint("s", root, "write_file", []string{filepath.Join("link", "x.txt")}); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(first, "x.txt"), "after")
	mustWriteFile(t, filepath.Join(second, "x.txt"), "never touched by the session")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(second, link); err != nil {
		t.Fatal(err)
	}
	report, err := store.ApplyRewind("s", filepath.Join(workspace, rewound), 0)
	if err != nil {
		t.Fatal(err)
	}
	for folder, want := range map[string]string{first: "before", second: "never touched by the session"} {
		if got, _ := os.ReadFile(filepath.Join(folder, "x.txt")); string(got) != want {
			t.Errorf("%s/x.txt = %q, want %q", filepath.Base(folder), got, want)
		}
	}
	if report.FilesRestored != 1 || len(report.Skipped) != 0 {
		t.Errorf("report = %+v, want 1 restored and none skipped", report)
	}
}
