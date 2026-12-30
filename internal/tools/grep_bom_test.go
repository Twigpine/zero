package tools

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestGrepLeavesOutTheByteOrderMark(t *testing.T) {
	root := t.TempDir()
	mark := string(utf8BOM)
	for name, content := range map[string]string{
		"marked.cs":   mark + "using System;\r\nclass A {}\r\n",
		"plain.cs":    "using System;\nclass B {}\n",
		"one-line.cs": mark + "using System;",
		// Only the start of the file has a mark. Elsewhere it is a character.
		"inside.cs": "class C {}\n" + mark + "using System;\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	for _, tt := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"content", map[string]any{"pattern": "^using"},
			"marked.cs:1: using System;\none-line.cs:1: using System;\nplain.cs:1: using System;"},
		{"files_with_matches", map[string]any{"pattern": "^using", "output_mode": "files_with_matches"},
			"marked.cs\none-line.cs\nplain.cs"},
		{"count", map[string]any{"pattern": "^using", "output_mode": "count"},
			"3 matches found"},
		{"one file", map[string]any{"pattern": "^using System;$", "path": "marked.cs"},
			"marked.cs:1: using System;"},
		{"first line without the text", map[string]any{"pattern": "^[^uc]"},
			"inside.cs:2: " + mark + "using System;"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result := NewGrepTool(root).Run(context.Background(), tt.args)
			if result.Status != StatusOK || result.Output != tt.want {
				t.Fatalf("status = %s\ngot  %q\nwant %q", result.Status, result.Output, tt.want)
			}
		})
	}
}
