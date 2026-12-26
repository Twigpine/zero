package usercommands

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Twigpine/zero/internal/fsutil"
)

func TestLoadCommandWithByteOrderMark(t *testing.T) {
	dir := t.TempDir()
	content := fsutil.ByteOrderMark + "---\ndescription: Checks the notes\nmodel: m\n---\nCheck $1"
	if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	commands := Load(Paths{UserDir: dir})
	if len(commands) != 1 {
		t.Fatalf("commands = %+v", commands)
	}
	if got := commands[0]; got.Description != "Checks the notes" || got.Model != "m" || got.Template != "Check $1" {
		t.Errorf("command = %+v", got)
	}
}
