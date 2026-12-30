package sessions

import (
	"path/filepath"
	"testing"
)

// The recorded Cwd of an imported session is only for display.
func TestLatestResumableUsesTheFolderOfAnImportedSession(t *testing.T) {
	store := NewStore(StoreOptions{RootDir: t.TempDir()})
	folder := t.TempDir()
	if _, err := store.Create(CreateInput{SessionID: "imported", Cwd: filepath.Join("shown", "folder"), WorkspaceKey: folder}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendEvent("imported", AppendEventInput{Type: EventMessage, Payload: map[string]any{"role": "user", "content": "hello"}}); err != nil {
		t.Fatal(err)
	}
	if latest, err := store.LatestResumable(folder); err != nil || latest == nil || latest.SessionID != "imported" {
		t.Fatalf("LatestResumable = %v, %v", latest, err)
	}
	if latest, err := store.LatestResumable(t.TempDir()); err != nil || latest != nil {
		t.Fatalf("LatestResumable of another folder = %v, %v", latest, err)
	}
}

func TestIsNetworkPath(t *testing.T) {
	for path, want := range map[string]bool{
		`\\server\share`: true, "//server/share": true, `\/server\share`: true,
		`C:\work`: false, `\work`: false, "/work": false, "": false,
	} {
		if got := isNetworkPath(path, "windows"); got != want {
			t.Errorf("isNetworkPath(%q) = %v, want %v", path, got, want)
		}
	}
	if isNetworkPath("//server/share", "linux") {
		t.Error("only Windows has network paths")
	}
}
