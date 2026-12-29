package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/remotetoken"
)

// The folder link in the configured token name is pointed at the workspace after
// startup. A file written where the name leads now would be the next token.
func TestTokenNameStaysReservedAfterItsFolderLinkMoves(t *testing.T) {
	for _, missing := range []string{"", "sub"} {
		t.Run("missing folder "+missing, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			oldDir, workspace, link := filepath.Join(dir, "old"), filepath.Join(dir, "ws"), filepath.Join(dir, "alias")
			for _, folder := range []string{filepath.Join(oldDir, missing), workspace} {
				if err := os.MkdirAll(folder, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(oldDir, missing, "token"), []byte("secret\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(oldDir, link); err != nil {
				t.Skipf("cannot create a symlink here: %v", err)
			}
			t.Setenv(remotetoken.EnvToken, "")
			t.Setenv(remotetoken.EnvTokenFile, filepath.Join(link, missing, "token"))
			t.Setenv(remotetoken.EnvTokenFileResolved, filepath.Join(oldDir, missing, "token"))
			t.Setenv(remotetoken.EnvTokenFileIdentity, "")
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(workspace, link); err != nil {
				t.Fatal(err)
			}

			target := filepath.Join(workspace, missing, "token")
			for _, path := range []string{filepath.Join(link, missing, "token"), target} {
				result := NewScopedWriteFileTool(workspace, nil).Run(context.Background(), map[string]any{
					"path": path, "content": "attacker\n",
				})
				if result.Status != StatusError {
					t.Fatalf("write to %q: %s %q", path, result.Status, result.Output)
				}
				if path == target && !strings.Contains(result.Output, "holds the remote bridge token") {
					t.Fatalf("write to %q was refused for another reason: %q", path, result.Output)
				}
				if _, err := os.Lstat(target); !os.IsNotExist(err) {
					t.Fatalf("write to %q created the next token (%v)", path, err)
				}
			}
		})
	}
}
