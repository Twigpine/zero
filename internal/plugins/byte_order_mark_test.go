package plugins

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/fsutil"
)

func TestLoadManifestWithByteOrderMark(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "p"), 0o755); err != nil {
		t.Fatal(err)
	}
	content := fsutil.ByteOrderMark + `{"schemaVersion":1,"id":"p","name":"P","version":"1.0.0", "enabled": true}`
	if err := os.WriteFile(filepath.Join(root, "p", "plugin.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(LoadOptions{Roots: []Root{{Source: SourceUser, Path: root}}})
	if err != nil || len(loaded.Diagnostics) != 0 || len(loaded.Plugins) != 1 {
		t.Fatalf("Load = %+v, %v", loaded, err)
	}

	// Turning the plugin off and on changes nothing else in the file.
	for _, enabled := range []bool{false, true} {
		if _, err := SetEnabledByID(LoadOptions{Roots: []Root{{Source: SourceUser, Path: root}}}, "p", enabled); err != nil {
			t.Fatal(err)
		}
		want := strings.Replace(content, "true", strconv.FormatBool(enabled), 1)
		if got, err := os.ReadFile(filepath.Join(root, "p", "plugin.json")); err != nil || string(got) != want {
			t.Errorf("enabled %v: %q, %v, want %q", enabled, got, err, want)
		}
	}
}
