package remote

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/remotetoken"
)

// "link/../token" is the file next to the link's target, but as text the file next
// to the link. The daemon must not start on either, and both stay protected.
func TestTokenFileBehindLinkAndParentFolderIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows resolves .. as text")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join("base", "sub"), filepath.Join("other", "sub")} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	want := filepath.Join(root, "other", "token")
	neighbour := filepath.Join(root, "base", "token")
	for file, content := range map[string]string{
		want:                                 "intended",
		filepath.Join(root, "base", "token"): "neighbour",
	} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(root, "other", "sub"), filepath.Join(root, "base", "link")); err != nil {
		t.Skipf("cannot create a symlink here: %v", err)
	}
	t.Chdir(filepath.Join(root, "base"))

	for name, configured := range map[string]string{
		"absolute": root + "/base/link/../token",
		"relative": "link/../token",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(EnvToken, "")
			t.Setenv(EnvTokenFile, configured)
			t.Setenv(EnvTokenFileResolved, "")
			t.Setenv(EnvTokenFileIdentity, "")
			source, selected := remotetoken.SourceFromEnv()
			if !selected || source.Configured != neighbour || source.Resolved != want {
				t.Fatalf("protected source = %#v, want %q and %q", source, neighbour, want)
			}
			if _, err := NewAuthenticatorFromEnv(); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("error = %v, want a refusal that names %q", err, want)
			}
			if _, err := TokenFromFreshEnv(); err == nil {
				t.Fatal("a client accepted the name")
			}
			t.Setenv(EnvTokenFile, "./sub/../token")
			auth, err := NewAuthenticatorFromEnv()
			if err != nil {
				t.Fatalf("a plain .. was refused: %v", err)
			}
			if err := auth.Authenticate("neighbour"); err != nil {
				t.Fatal(err)
			}
		})
	}
}
