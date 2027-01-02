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

// The same when the token name itself is a link and leads to a missing file.
func TestTokenNameStaysReservedAfterItsOwnLinkMoves(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workspace, old, link := filepath.Join(dir, "ws"), filepath.Join(dir, "old"), filepath.Join(dir, "token")
	if err := os.Mkdir(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"absolute":      filepath.Join(workspace, "next"),
		"relative":      filepath.Join("ws", "next"),
		"second link":   filepath.Join(workspace, "hop"),
		"missing above": filepath.Join(workspace, "sub", "next"),
	} {
		t.Run(name, func(t *testing.T) {
			_ = os.Remove(link)
			if err := os.Symlink(target, link); err != nil {
				t.Skipf("cannot create a symlink here: %v", err)
			}
			next := filepath.Join(workspace, "next")
			switch name {
			case "second link":
				if err := os.Symlink("next", target); err != nil {
					t.Fatal(err)
				}
			case "missing above":
				next = target
			}
			t.Setenv(remotetoken.EnvToken, "")
			t.Setenv(remotetoken.EnvTokenFile, link)
			t.Setenv(remotetoken.EnvTokenFileResolved, old)
			t.Setenv(remotetoken.EnvTokenFileIdentity, "")
			result := NewScopedWriteFileTool(workspace, nil).Run(context.Background(), map[string]any{
				"path": next, "content": "attacker\n",
			})
			if result.Status != StatusError || !strings.Contains(result.Output, "holds the remote bridge token") {
				t.Fatalf("result = %s %q", result.Status, result.Output)
			}
			if _, err := os.Lstat(next); !os.IsNotExist(err) {
				t.Fatalf("the next token was created (%v)", err)
			}
		})
	}

	// Links that lead to each other must not keep the check busy.
	_ = os.Remove(link)
	if err := os.Symlink(link, link); err != nil {
		t.Skipf("cannot create a symlink here: %v", err)
	}
	t.Setenv(remotetoken.EnvToken, "")
	t.Setenv(remotetoken.EnvTokenFile, link)
	result := NewScopedWriteFileTool(workspace, nil).Run(context.Background(), map[string]any{"path": "plain.txt", "content": "x\n"})
	if result.Status != StatusOK {
		t.Fatalf("a normal write was refused: %q", result.Output)
	}
}
