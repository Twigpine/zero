package agent

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Twigpine/zero/internal/lsp"
)

// The check runs after every edit and the next request waits for it. A language
// server that is not installed must not cost a search of PATH each time, also
// when another manager of the process looked for it.
func TestFileDiagnosticsRemembersAMissingServer(t *testing.T) {
	folder := t.TempDir()
	t.Setenv("PATH", folder)
	file := filepath.Join(t.TempDir(), "main.zig")
	if err := os.WriteFile(file, []byte("const x = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	edited := func() {
		t.Helper()
		manager := lsp.NewManager(filepath.Dir(file))
		defer manager.Shutdown(context.Background())
		if got := NewFileDiagnostics(manager, filepath.Dir(file))(context.Background(), file); got != "" {
			t.Fatalf("diagnostics without a server = %q", got)
		}
	}
	edited()

	// A server that shows up now only starts if PATH is searched again.
	started := filepath.Join(folder, "started")
	name, script := "zls", "#!/bin/sh\n: > \""+started+"\"\n"
	if runtime.GOOS == "windows" {
		t.Setenv("PATHEXT", ".BAT")
		name, script = "zls.bat", "@type nul > \""+started+"\"\r\n"
	}
	if err := os.WriteFile(filepath.Join(folder, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	edited()
	if _, err := os.Stat(started); err == nil {
		t.Fatal("PATH was searched again for a server that was missing a moment ago")
	}
}

// Diagnostics are model-facing: absolute paths would leak the local username
// and directory layout into the prompt and session transcript on every edit.
func TestDiagnosticsDisplayPath(t *testing.T) {
	root := filepath.Join("/Users", "someone", "project")
	cases := []struct {
		root, abs, want string
	}{
		{root, filepath.Join(root, "internal", "a.go"), filepath.Join("internal", "a.go")},
		{root, filepath.Join("/etc", "other.go"), "other.go"}, // outside root -> base name only
		{"", filepath.Join("/home", "user", "x.go"), "x.go"},  // no root -> base name only
	}
	for _, c := range cases {
		if got := diagnosticsDisplayPath(c.root, c.abs); got != c.want {
			t.Errorf("diagnosticsDisplayPath(%q, %q) = %q, want %q", c.root, c.abs, got, c.want)
		}
	}
}
