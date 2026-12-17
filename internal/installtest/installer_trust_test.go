package installtest

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestInstallerGuidesPinScripts(t *testing.T) {
	for _, file := range []string{"README.md", "README_ZH.md", "docs/INSTALL.md"} {
		text := readRepoText(t, file)
		if strings.Contains(text, "raw.githubusercontent.com/Twigpine/zero/main/scripts/install.") || strings.Contains(text, "install.sh | bash") || strings.Contains(text, "install.ps1 | iex") {
			t.Errorf("%s runs a mutable or unchecked installer", file)
		}
	}
	guide := readRepoText(t, "docs/INSTALL.md")
	containsAll(t, guide, []string{"v0.14.0", "c6e150aa98821bdd271e3a842dc41f0b52cfda9919d083137e81d44d2b11a2c4", "8313b06c84c78daff0a5f45823162fc36ca480574d78937d72657ff6e3bb4a2d"})
}

func TestWgetInstallerRejectsDowngrade(t *testing.T) {
	fixture := newUnixInstallFixture(t)
	writeFile(t, filepath.Join(fixture.mockBin, "curl"), []byte("#!/bin/sh\nexit 1\n"), 0o700)
	writeFile(t, filepath.Join(fixture.mockBin, "wget"), []byte(`#!/bin/sh
case "$*" in
  *--version*) exit 0 ;;
  *http://*) echo "unexpected request" >&2; exit 1 ;;
  *--max-redirect=0*) echo "  Location: http://example.test/file" >&2; exit 8 ;;
  *) exit 1 ;;
esac
`), 0o700)
	_, stderr, err := runUnixInstaller(t, fixture)
	if err == nil || !strings.Contains(stderr, "refusing non-HTTPS redirect") {
		t.Fatalf("expected blocked redirect, got %v: %s", err, stderr)
	}
}

func TestInstallerRejectsInsecureOverridesBeforeDownload(t *testing.T) {
	for _, key := range []string{"ZERO_GITHUB_API", "ZERO_GITHUB_BASE_URL"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv("ZERO_GITHUB_API", "https://127.0.0.1:1")
			t.Setenv("ZERO_GITHUB_BASE_URL", "https://127.0.0.1:1")
			t.Setenv(key, "http://127.0.0.1:1")
			root := t.TempDir()
			t.Setenv("ZERO_INSTALL_DIR", filepath.Join(root, "bin"))
			t.Setenv("ZERO_VERSION", "v0.1.0")
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			var cmd *exec.Cmd
			if runtime.GOOS == "windows" {
				cmd = exec.CommandContext(ctx, requireCommand(t, "powershell.exe"), "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", `function Invoke-WebRequest { throw 'unexpected request' }; function Invoke-RestMethod { throw 'unexpected request' }; & ./scripts/install.ps1`)
			} else {
				for _, tool := range []string{"curl", "wget"} {
					writeFile(t, filepath.Join(root, tool), []byte("#!/bin/sh\necho 'unexpected request' >&2\nexit 1\n"), 0o700)
				}
				t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
				cmd = exec.CommandContext(ctx, requireCommand(t, "bash"), "scripts/install.sh")
			}
			cmd.Dir = repoRoot(t)
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "HTTPS") || strings.Contains(string(out), "unexpected request") {
				t.Fatalf("expected HTTPS validation before download, got %v: %s", err, out)
			}
		})
	}
}
