package update

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestApplyNpmPinsCheckedVersion(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "zero")
	if err := os.WriteFile(binary, []byte("installed"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".zero-binary-version"), []byte("0.1.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	original := currentExecutable
	currentExecutable = func() (string, error) { return binary, nil }
	t.Cleanup(func() { currentExecutable = original })

	// Never invoke the user's npm or contact a registry.
	npm := filepath.Join(dir, "npm")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$NPM_TEST_LOG\"\nexit \"$NPM_TEST_EXIT\"\n"
	if runtime.GOOS == "windows" {
		npm += ".cmd"
		t.Setenv("PATHEXT", ".CMD")
		script = "@echo off\r\n>>\"%NPM_TEST_LOG%\" echo %*\r\nexit /b %NPM_TEST_EXIT%\r\n"
	}
	if err := os.WriteFile(npm, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "calls")
	t.Setenv("PATH", dir)
	t.Setenv("NPM_TEST_LOG", log)
	t.Setenv(EnvUpdateReleaseURL, "")
	opts := Options{
		CurrentVersion: "0.1.0", GOOS: "linux", GOARCH: "amd64",
		Repository: "example/mirror",
		Fetch: func(context.Context, string) (Release, error) {
			return releaseForTarget(t, "v0.2.3", "linux", "amd64"), nil
		},
	}
	const want = "install -g @twigpine/zero@0.2.3"
	for _, exit := range []string{"0", "1", "missing"} {
		t.Run(exit, func(t *testing.T) {
			if exit == "missing" {
				t.Setenv("PATH", t.TempDir())
			}
			t.Setenv("NPM_TEST_EXIT", exit)
			result, err := Apply(context.Background(), opts)
			if exit == "0" {
				if err != nil || !result.Applied || result.LatestVersion != "0.2.3" || !strings.Contains(result.Message, "0.2.3") {
					t.Fatalf("Apply = %+v, %v", result, err)
				}
			} else if err == nil || result.Applied || !strings.Contains(err.Error(), "npm "+want) {
				t.Fatalf("expected a failure naming the pinned command, got %+v, %v", result, err)
			}
			if exit != "missing" {
				got, err := os.ReadFile(log)
				if err != nil || strings.TrimSpace(string(got)) != want {
					t.Fatalf("npm args = %q, %v, want %q once", got, err, want)
				}
				if err := os.Remove(log); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
