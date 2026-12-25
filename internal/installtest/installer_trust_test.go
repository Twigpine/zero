package installtest

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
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

// useMockWget replaces curl and wget. The mock answers every release download
// with a redirect to location, serves the archive and its checksum at the target
// URLs, and refuses any other request. Each further hop is a URL and the
// location it redirects to.
func useMockWget(t *testing.T, fixture unixInstallFixture, location, target string, hops ...[2]string) {
	t.Helper()
	expand := func(value, name string) string { return shellQuote(strings.ReplaceAll(value, "NAME", name)) }
	var routes strings.Builder
	hops = append(hops, [2]string{releaseURL + "/NAME", location})
	for _, path := range []string{fixture.archivePath, fixture.checksumPath} {
		name := filepath.Base(path)
		fmt.Fprintf(&routes, "  %s) cp %s \"$output\" ;;\n", expand(target, name), shellQuote(path))
		for _, hop := range hops {
			fmt.Fprintf(&routes, "  %s) printf '  Location: %%s\\n' %s >&2; exit 8 ;;\n", expand(hop[0], name), expand(hop[1], name))
		}
	}
	writeFile(t, filepath.Join(fixture.mockBin, "curl"), []byte("#!/bin/sh\nexit 1\n"), 0o700)
	writeFile(t, filepath.Join(fixture.mockBin, "wget"), []byte(`#!/bin/sh
output=
while [ "$#" -gt 1 ]; do
  case "$1" in
    --version) exit 0 ;;
    --output-document) output="$2"; shift ;;
  esac
  shift
done
case "$1" in
  --version) exit 0 ;;
`+routes.String()+`  *) echo "unexpected request: $1" >&2; exit 1 ;;
esac
`), 0o700)
}

const releaseURL = "https://example.test/Twigpine/zero/releases/download/v0.1.0"

func TestWgetInstallerFollowsHTTPSRedirects(t *testing.T) {
	for location, target := range map[string]string{
		"https://cdn.test/NAME": "https://cdn.test/NAME",
		"//cdn.test/NAME":       "https://cdn.test/NAME",
		"/files/NAME":           "https://example.test/files/NAME",
		"files/NAME":            releaseURL + "/files/NAME",
		"../files/NAME?at=1:2":  releaseURL + "/../files/NAME?at=1:2",
		"?token=http://x":       releaseURL + "/NAME?token=http://x",
	} {
		t.Run(location, func(t *testing.T) {
			fixture := newUnixInstallFixture(t)
			useMockWget(t, fixture, location, target)
			if _, stderr, err := runUnixInstaller(t, fixture); err != nil {
				t.Fatalf("redirect was not followed: %v: %s", err, stderr)
			}
			if _, err := os.Stat(filepath.Join(fixture.installDir, "zero")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestWgetInstallerFollowsChainedRedirects gives the second hop a relative
// location, which has to be read against the first hop's target.
func TestWgetInstallerFollowsChainedRedirects(t *testing.T) {
	for location, chain := range map[string]struct{ first, target string }{
		"../files/a?f=NAME": {releaseURL + "/../files/a?f=NAME", releaseURL + "/../files/NAME"},
		"../files/?f=NAME":  {releaseURL + "/../files/?f=NAME", releaseURL + "/../files/NAME"},
		"..?f=NAME":         {releaseURL + "/..?f=NAME", releaseURL + "/../NAME"},
		"files/..?f=NAME":   {releaseURL + "/files/..?f=NAME", releaseURL + "/files/../NAME"},
		"//cdn.test?f=NAME": {"https://cdn.test?f=NAME", "https://cdn.test/NAME"},
	} {
		t.Run(location, func(t *testing.T) {
			fixture := newUnixInstallFixture(t)
			useMockWget(t, fixture, location, chain.target, [2]string{chain.first, "NAME"})
			if _, stderr, err := runUnixInstaller(t, fixture); err != nil {
				t.Fatalf("redirect was not followed: %v: %s", err, stderr)
			}
			if _, err := os.Stat(filepath.Join(fixture.installDir, "zero")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWgetInstallerRejectsDowngrade(t *testing.T) {
	for _, location := range []string{"http://example.test/NAME", "HTTP://example.test/NAME", "ftp://example.test/NAME", "http:NAME"} {
		t.Run(location, func(t *testing.T) {
			fixture := newUnixInstallFixture(t)
			useMockWget(t, fixture, location, location)
			_, stderr, err := runUnixInstaller(t, fixture)
			if err == nil || !strings.Contains(stderr, "refusing non-HTTPS redirect") {
				t.Fatalf("expected blocked redirect, got %v: %s", err, stderr)
			}
		})
	}
}

// TestWindowsGuideRunsUnderDefaultPolicy runs the documented commands under the
// policy Windows clients start with. Only the download and the digest it is
// checked against are replaced.
func TestWindowsGuideRunsUnderDefaultPolicy(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the PowerShell instructions are for Windows")
	}
	guide := strings.ReplaceAll(readRepoText(t, "docs/INSTALL.md"), "\r\n", "\n")
	_, block, found := strings.Cut(guide, "### Windows PowerShell\n\n```powershell\n")
	block, _, closed := strings.Cut(block, "```\n")
	if !found || !closed {
		t.Fatal("docs/INSTALL.md has no Windows PowerShell commands")
	}
	const digest = "8313b06c84c78daff0a5f45823162fc36ca480574d78937d72657ff6e3bb4a2d"
	const installer = "param([string]$Version, [string]$Repository, [string]$GitHubApi, [string]$GitHubBaseUrl)\nif ($env:FAKE_INSTALLER_FAILS) { throw 'fake failure' }\n\"installed $Repository $Version from $GitHubBaseUrl and $GitHubApi\"\n"
	root := t.TempDir()
	path := filepath.Join(root, "fake.ps1")
	writeFile(t, path, []byte(installer), 0o600)
	t.Setenv("FAKE_INSTALLER", path)

	run := func(expected string) (string, error) {
		t.Helper()
		if !strings.Contains(block, digest) {
			t.Fatal("the commands no longer check the pinned digest")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		script := "function Invoke-WebRequest { param([switch]$UseBasicParsing, $MaximumRedirection, $OutFile, $Uri) Copy-Item -LiteralPath $env:FAKE_INSTALLER -Destination $OutFile }\n" + strings.Replace(block, digest, expected, 1)
		cmd := exec.CommandContext(ctx, requireCommand(t, "powershell.exe"), "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Restricted", "-Command", script)
		// CI starts the tests from PowerShell 7, whose module path hides Get-FileHash
		// from Windows PowerShell. Without the variable it uses its own default.
		cmd.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool {
			name, _, _ := strings.Cut(entry, "=")
			return strings.EqualFold(name, "PSModulePath")
		})
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(installer)))
	if out, err := run(sum); err != nil || !strings.Contains(out, "installed Twigpine/zero v0.14.0 from https://github.com and https://api.github.com") {
		t.Errorf("documented install did not run: %v: %s", err, out)
	}
	if out, err := run(digest); err == nil || !strings.Contains(out, "Installer checksum mismatch") || strings.Contains(out, "installed ") {
		t.Errorf("mismatched installer was not refused: %v: %s", err, out)
	}
	t.Setenv("FAKE_INSTALLER_FAILS", "1")
	if out, err := run(sum); err == nil || !strings.Contains(out, "Installer failed with exit code") {
		t.Errorf("installer failure was not reported: %v: %s", err, out)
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
