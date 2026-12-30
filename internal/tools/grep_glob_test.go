package tools

import (
	"context"
	"strings"
	"testing"
)

func TestGrepGlobWithoutSlashMatchesInEveryFolder(t *testing.T) {
	workspace := globSetsWorkspace(t, "main.go", "notes.md", "src/a.go", "src/api/b.go", "src/api/page.ts", "src/api/page.tsx", "app/[id]/page.tsx")
	tool := NewGrepTool(workspace)
	for _, tc := range []struct{ path, glob, want string }{
		{".", "*.go", "main.go src/a.go src/api/b.go"},
		{".", "b.go", "src/api/b.go"},
		{".", "*.{ts,tsx}", "app/[id]/page.tsx src/api/page.ts src/api/page.tsx"},
		{".", "page.ts?", "app/[id]/page.tsx src/api/page.tsx"},
		{".", "[ab].go", "src/a.go src/api/b.go"},
		{".", "*", "app/[id]/page.tsx main.go notes.md src/a.go src/api/b.go src/api/page.ts src/api/page.tsx"},
		{"src", "*.go", "src/a.go src/api/b.go"},
		// "**" does not reach into a folder here: only the file name is compared.
		{".", "src**.go", ""},
		{".", "**.go", "main.go src/a.go src/api/b.go"},
		{"src/api/b.go", "*.go", "src/api/b.go"},
		// With a slash the pattern starts at the searched folder.
		{".", "./*.go", "main.go"},
		{".", "src/*.go", "src/a.go"},
		{"src", "api/*.go", "src/api/b.go"},
		{".", "api/*.go", ""},
		{".", "**/*.go", "main.go src/a.go src/api/b.go"},
	} {
		got := tool.Run(context.Background(), map[string]any{"pattern": "needle", "path": tc.path, "glob": tc.glob, "output_mode": "files_with_matches"})
		want := strings.ReplaceAll(tc.want, " ", "\n")
		if want == "" {
			want = "No matches found."
		}
		if got.Status != StatusOK || got.Output != want {
			t.Errorf("grep %s in %s = %s %q, want %q", tc.glob, tc.path, got.Status, got.Output, want)
		}
	}
}
