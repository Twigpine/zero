package remote

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Twigpine/zero/internal/remotetoken"
)

// "link/../token" names the file next to the link's target, not next to the link.
func TestTokenFileFollowsLinkBeforeParentFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows resolves .. as text")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"base", filepath.Join("other", "sub")} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	want := filepath.Join(root, "other", "token")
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
			if !selected || source.Configured != want || source.Resolved != want {
				t.Fatalf("protected source = %#v, want %q", source, want)
			}
			auth, err := NewAuthenticatorFromEnv()
			if err != nil {
				t.Fatal(err)
			}
			if err := auth.Authenticate("intended"); err != nil {
				t.Fatalf("the configured token was refused: %v", err)
			}
			if err := auth.Authenticate("neighbour"); err == nil {
				t.Fatal("the token of the neighbouring file was accepted")
			}
		})
	}
}
