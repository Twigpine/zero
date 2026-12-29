package tools

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// The model gets a byte that is not UTF-8 as U+FFFD, so that is what these
// tests send back.
func TestFilesThatAreNotUTF8KeepTheirCharacters(t *testing.T) {
	t.Setenv("ZERO_FORMAT_ON_WRITE", "")
	const (
		latin1 = "title=R\xe9sum\xe9\r\nversion=1\r\n"
		utf8   = "title=R\uFFFDsum\u00e9\r\nversion=1\r\n"
		note   = "not valid UTF-8"
	)
	overwrite := func(content string) map[string]any {
		return map[string]any{"content": content, "overwrite": true}
	}
	replace := func(old, new string) map[string]any {
		return map[string]any{"old_string": old, "new_string": new}
	}
	for _, tt := range []struct {
		name     string
		tool     func(string, PathScope) Tool
		file     string
		args     map[string]any
		status   Status
		wantFile string
		wantNote bool
	}{
		{"read", NewScopedReadFileTool, latin1, map[string]any{}, StatusOK, latin1, true},
		{"read a later line", NewScopedReadFileTool, latin1, map[string]any{"offset": 2}, StatusOK, latin1, true},
		{"read UTF-8", NewScopedReadFileTool, utf8, map[string]any{}, StatusOK, utf8, false},

		{"overwrite", NewScopedWriteFileTool, latin1, overwrite("title=R\uFFFDsum\uFFFD\nversion=2\n"), StatusError, latin1, true},
		{"overwrite with the real characters", NewScopedWriteFileTool, latin1, overwrite("title=R\u00e9sum\u00e9\nversion=2\n"), StatusOK, "title=R\u00e9sum\u00e9\r\nversion=2\r\n", false},
		{"overwrite UTF-8", NewScopedWriteFileTool, utf8, overwrite("title=R\uFFFDsum\u00e9\nversion=2\n"), StatusOK, "title=R\uFFFDsum\u00e9\r\nversion=2\r\n", false},

		{"edit the character", NewScopedEditFileTool, latin1, replace("title=R\uFFFDsum\uFFFD", "title=CV"), StatusError, latin1, true},
		{"edit next to the character", NewScopedEditFileTool, latin1, replace("title=", "name="), StatusOK, "name=R\xe9sum\xe9\r\nversion=1\r\n", false},
		{"edit missing text", NewScopedEditFileTool, latin1, replace("version=3", "version=4"), StatusError, latin1, false},
		{"edit missing text in UTF-8", NewScopedEditFileTool, utf8, replace("title=\uFFFD", "title="), StatusError, utf8, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "lang.ini")
			writeTestFile(t, path, tt.file)
			tt.args["path"] = "lang.ini"

			result := tt.tool(root, nil).Run(context.Background(), tt.args)
			if result.Status != tt.status {
				t.Errorf("status = %s, want %s: %q", result.Status, tt.status, result.Output)
			}
			if got := strings.Contains(result.Output, note); got != tt.wantNote {
				t.Errorf("says %q = %v, want %v: %q", note, got, tt.wantNote, result.Output)
			}
			if got := mustReadTestFile(t, path); got != tt.wantFile {
				t.Errorf("file = %q, want %q", got, tt.wantFile)
			}
		})
	}
}
