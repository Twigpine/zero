package sessions

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func mustDelete(t *testing.T, store *Store, id string, dryRun bool) DeleteReport {
	t.Helper()
	report, err := store.Delete(id, dryRun)
	if err != nil {
		t.Fatalf("Delete(%q): %v", id, err)
	}
	return report
}

// Prune would not touch a session this new. Delete was asked for it by name.
func TestDeleteRemovesTheNamedSessionHoweverRecent(t *testing.T) {
	root := t.TempDir()
	createFinishedSession(t, root, "recent", pruneNow, "")
	createFinishedSession(t, root, "other", pruneNow, "")
	store := pruneStore(root)

	preview := mustDelete(t, store, "recent", true)
	if !preview.Deleted || !preview.DryRun || preview.Bytes == 0 || preview.Title != "title recent" {
		t.Fatalf("dry run = %+v", preview)
	}
	if !sessionDirExists(t, root, "recent") {
		t.Fatal("a dry run removed the session")
	}

	if report := mustDelete(t, store, " recent ", false); !report.Deleted || report.Refused != "" || report.Bytes == 0 {
		t.Fatalf("report = %+v", report)
	}
	if sessionDirExists(t, root, "recent") || !sessionDirExists(t, root, "other") {
		t.Fatalf("left in the store: %v, want only other", sessionDirNames(t, root))
	}
}

func TestDeleteLeavesAnOpenSession(t *testing.T) {
	root := t.TempDir()
	createFinishedSession(t, root, "open", pruneNow, "")
	other := pruneStore(root)
	other.Hold("open")
	for _, dryRun := range []bool{true, false} {
		if report := mustDelete(t, pruneStore(root), "open", dryRun); report.Deleted || report.Refused != DeleteRefusedOpen {
			t.Fatalf("dry run %v: %+v, want it refused as open", dryRun, report)
		}
	}
	other.Release("open")
	if report := mustDelete(t, pruneStore(root), "open", false); !report.Deleted {
		t.Fatalf("after it was closed: %+v", report)
	}
}

func TestDeleteLeavesASessionThatOthersWereCreatedFrom(t *testing.T) {
	root := t.TempDir()
	createFinishedSession(t, root, "parent", pruneNow, "")
	createFinishedSession(t, root, "fork", pruneNow, "parent")
	for _, dryRun := range []bool{true, false} {
		if report := mustDelete(t, pruneStore(root), "parent", dryRun); report.Deleted || report.Refused != DeleteRefusedChildren || strings.Join(report.Children, " ") != "fork" {
			t.Fatalf("dry run %v: %+v, want it refused for its fork", dryRun, report)
		}
	}
	if _, err := pruneStore(root).Lineage("fork"); err != nil {
		t.Fatalf("lineage of the fork: %v", err)
	}
	for _, id := range []string{"fork", "parent"} {
		if report := mustDelete(t, pruneStore(root), id, false); !report.Deleted {
			t.Fatalf("%s: %+v", id, report)
		}
	}
}

// An id becomes a folder name, so a wrong one must not reach the file system.
func TestDeleteRefusesAWrongID(t *testing.T) {
	outside := t.TempDir()
	root := filepath.Join(outside, "sessions")
	createFinishedSession(t, root, "kept", pruneNow, "")
	if err := os.WriteFile(filepath.Join(outside, "metadata.json"), []byte(`{"sessionId":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", " ", ".", "..", "../sessions", "kept/..", outside} {
		if report, err := pruneStore(root).Delete(id, false); err == nil || report.Deleted {
			t.Errorf("Delete(%q) = %+v, %v, want an error", id, report, err)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "metadata.json")); err != nil || !sessionDirExists(t, root, "kept") {
		t.Fatalf("something was removed: %v", err)
	}

	// A folder without a session in it stays as it is.
	if err := os.Mkdir(filepath.Join(root, "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"missing", "empty"} {
		if report := mustDelete(t, pruneStore(root), id, false); report.Deleted || report.Refused != DeleteRefusedNotFound {
			t.Errorf("Delete(%q) = %+v, want not found", id, report)
		}
	}
	if left, err := os.ReadDir(filepath.Join(root, "empty")); err != nil || len(left) != 0 {
		t.Errorf("the empty folder holds %v, %v", left, err)
	}
}

// While Delete holds the session nobody can start to use it, and what happened
// just before Delete got hold of it still counts.
func TestDeleteChecksAgainUnderTheLocks(t *testing.T) {
	t.Cleanup(func() { pruneRemoveSeam = nil })
	root := t.TempDir()
	createFinishedSession(t, root, "one", pruneNow, "")
	pruneRemoveSeam = func(id string) {
		if err := pruneStore(root).HoldToContinue(id); !errors.Is(err, ErrPruning) || !strings.Contains(err.Error(), "delete") {
			t.Errorf("continuing the session during the delete: %v", err)
		}
	}
	if report := mustDelete(t, pruneStore(root), "one", false); !report.Deleted {
		t.Fatalf("report = %+v", report)
	}

	createFinishedSession(t, root, "two", pruneNow, "")
	pruneRemoveSeam = func(id string) {
		if err := os.Remove(pruneStore(root).metadataPath(id)); err != nil {
			t.Error(err)
		}
	}
	if report := mustDelete(t, pruneStore(root), "two", false); report.Deleted || report.Refused != DeleteRefusedNotFound {
		t.Fatalf("a session that another process removed first: %+v", report)
	}
}

// A session whose metadata cannot be read may be a fork of the one to delete.
func TestDeleteStopsWhenItCannotReadWhatMayBeAChild(t *testing.T) {
	root := t.TempDir()
	createFinishedSession(t, root, "parent", pruneNow, "")
	createFinishedSession(t, root, "fork", pruneNow, "parent")
	path := pruneStore(root).metadataPath("fork")
	whole, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, whole[:len(whole)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dryRun := range []bool{true, false} {
		report, err := pruneStore(root).Delete("parent", dryRun)
		if err == nil || !strings.Contains(err.Error(), "fork") || report.Deleted {
			t.Fatalf("dry run %v: %+v, %v, want an error that names fork", dryRun, report, err)
		}
	}
	if err := os.WriteFile(path, whole, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := pruneStore(root).Lineage("fork"); err != nil {
		t.Fatalf("lineage once the fork is readable again: %v", err)
	}
	// A folder with no metadata at all is not a session, and is in nobody's way.
	if err := os.Mkdir(filepath.Join(root, "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"fork", "parent"} {
		if report := mustDelete(t, pruneStore(root), id, false); !report.Deleted {
			t.Fatalf("%s: %+v", id, report)
		}
	}
}

// List does not show a link in the session folder, so Delete does not follow one.
func TestDeleteDoesNotFollowALinkedFolder(t *testing.T) {
	root, elsewhere := t.TempDir(), t.TempDir()
	createFinishedSession(t, elsewhere, "real", pruneNow, "")
	if err := os.Symlink(filepath.Join(elsewhere, "real"), filepath.Join(root, "alias")); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}
	before, err := os.ReadDir(filepath.Join(elsewhere, "real"))
	if err != nil {
		t.Fatal(err)
	}
	if report := mustDelete(t, pruneStore(root), "alias", false); report.Deleted || report.Refused != DeleteRefusedNotFound {
		t.Errorf("report = %+v, want not found", report)
	}
	after, err := os.ReadDir(filepath.Join(elsewhere, "real"))
	if err != nil || len(after) != len(before) {
		t.Errorf("the linked folder had %v and now has %v, %v", before, after, err)
	}
}

// On macOS and Windows "PARENT" opens the folder "parent", but its fork names
// "parent", so a search for children of "PARENT" would find none.
func TestDeleteTakesTheIDAsItIsStored(t *testing.T) {
	root := t.TempDir()
	createFinishedSession(t, root, "parent", pruneNow, "")
	createFinishedSession(t, root, "fork", pruneNow, "parent")
	if report := mustDelete(t, pruneStore(root), "PARENT", false); report.Deleted || report.Refused != DeleteRefusedNotFound {
		t.Errorf("report = %+v, want not found", report)
	}
	if !sessionDirExists(t, root, "parent") {
		t.Error("the parent of a fork was removed")
	}
}

func TestDeleteWithoutASessionFolder(t *testing.T) {
	root := filepath.Join(t.TempDir(), "none")
	if report := mustDelete(t, pruneStore(root), "one", false); report.Deleted || report.Refused != DeleteRefusedNotFound {
		t.Errorf("report = %+v, want not found", report)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the folder was made: %v", err)
	}
}

// The session's folder is swapped for a link once it is locked, or once it was
// decided to remove it. Another session and a folder outside the store are both
// what such a link may lead to.
func TestDeleteDoesNotFollowALinkThatAppearsMeanwhile(t *testing.T) {
	for _, target := range []string{"inside", "outside"} {
		for _, when := range []string{"locked", "decided"} {
			t.Run(target+" "+when, func(t *testing.T) {
				root, elsewhere := t.TempDir(), t.TempDir()
				createFinishedSession(t, root, "named", pruneNow, "")
				victimRoot := root
				if target == "outside" {
					victimRoot = elsewhere
				}
				createFinishedSession(t, victimRoot, "victim", pruneNow, "")
				victim := filepath.Join(victimRoot, "victim")
				before := fileNames(t, victim)
				moved := filepath.Join(elsewhere, "moved")
				swap := func() {
					if err := os.Rename(filepath.Join(root, "named"), moved); err != nil {
						t.Skipf("cannot move a session folder that is in use: %v", err)
					}
					if err := os.Symlink(victim, filepath.Join(root, "named")); err != nil {
						t.Skipf("cannot make a link: %v", err)
					}
				}
				store := pruneStore(root)
				var removed bool
				if when == "locked" {
					pruneRemoveSeam = func(string) { swap() }
					t.Cleanup(func() { pruneRemoveSeam = nil })
					removed, _, _ = store.removeSession("named", nil, false, nil)
				} else {
					planned := map[string]Metadata{"victim": {}}
					removed, _, _ = store.removeSession("named", planned, false, func(Metadata) string {
						swap()
						return ""
					})
				}
				if after := fileNames(t, victim); !slices.Equal(before, after) {
					t.Fatalf("the folder behind the link had %v and has %v", before, after)
				}
				// Once decided, what goes is the session that was looked at.
				if want := when == "decided"; removed != want {
					t.Errorf("removed = %v, want %v", removed, want)
				}
			})
		}
	}
}

func fileNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}
