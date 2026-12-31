package hooks

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Twigpine/zero/internal/fsutil"
)

func TestLoadConfigWithByteOrderMark(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hooks.json")
	content := fsutil.ByteOrderMark + `{"enabled":true,"hooks":[{"id":"check","event":"beforeTool","command":"git"}]}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig(LoadOptions{UserConfigPath: path, ProjectConfigPath: path + ".none", Cwd: t.TempDir()})
	if err != nil || len(loaded.Diagnostics) != 0 || len(loaded.Config.Hooks) != 1 {
		t.Fatalf("LoadConfig = %+v, %v", loaded, err)
	}
}
