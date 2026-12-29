package update

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/release"
)

// Exercise the real --version subprocess without downloading a Zero binary.
// Windows needs an executable image. POSIX can run the fixture as a script.
func versionFixture(t *testing.T, version string) string {
	t.Helper()
	if runtime.GOOS != "windows" {
		return "#!/bin/sh\n[ \"$#\" = 1 ] && [ \"$1\" = --version ] || exit 2\necho 'zero " + version + "'\n"
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "zero.exe")
	cmd := exec.Command("go", "build", "-ldflags", "-s -w -X main.version="+version, "-o", exe, "./testdata/version.go")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build version fixture: %v, %s", err, output)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func candidateRelease(t *testing.T, binaryName, candidate string) Result {
	t.Helper()
	const name = "zero-v0.2.0-linux-x64.tar.gz"
	path := filepath.Join(t.TempDir(), name)
	writeTestTarGz(t, path, map[string]string{
		binaryName:                        candidate,
		"zero-seccomp":                    "new-helper",
		"zero-windows-command-runner.exe": "new-helper-exe",
	})
	sum, err := release.SHA256File(path)
	if err != nil {
		t.Fatal(err)
	}
	checksum, err := release.FormatSHA256Checksum(sum, name)
	if err != nil {
		t.Fatal(err)
	}
	return signedTestRelease(t, path, checksum)
}

func TestApplyRejectsBadCandidateBeforeUpdatingHelpers(t *testing.T) {
	binary, helper := "zero", "zero-seccomp"
	if runtime.GOOS == "windows" {
		binary, helper = "zero.exe", "zero-windows-command-runner.exe"
	}
	for _, tc := range []struct {
		name, candidate string
	}{
		{"wrong version", versionFixture(t, "0.1.0")},
		{"broken executable", "invalid executable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			installed := map[string]string{binary: "old-binary", helper: "old-helper"}
			for name, data := range installed {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			result := candidateRelease(t, binary, tc.candidate)
			_, err := applyStandaloneUpdate(context.Background(), result, filepath.Join(dir, binary))
			if err == nil || !strings.Contains(err.Error(), "--version") {
				t.Errorf("expected candidate --version rejection, got %v", err)
			}
			for name, want := range installed {
				if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
					t.Errorf("%s changed before candidate validation: %v", name, err)
				}
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != len(installed) {
				t.Fatalf("unexpected staging or backup files: %v, %v", entries, err)
			}
		})
	}
}

func TestStageCandidateRejectsChangedBytes(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(t.TempDir(), "zero.exe")
	if err := os.WriteFile(source, []byte(versionFixture(t, "0.2.0")), 0o755); err != nil {
		t.Fatal(err)
	}
	original := stageBinary
	stageBinary = func(source, target string) (*stagedBinary, error) {
		if err := os.WriteFile(source, []byte("changed"), 0o755); err != nil {
			t.Fatal(err)
		}
		return original(source, target)
	}
	t.Cleanup(func() { stageBinary = original })
	staged, err := stageCandidate(context.Background(), source, filepath.Join(dir, "zero.exe"), "0.2.0")
	if staged != nil || err == nil || !strings.Contains(err.Error(), "changed after --version") {
		t.Fatalf("stageCandidate accepted changed bytes or failed for another reason: %v", err)
	}
	assertNoStagingLeftovers(t, dir)
}

func TestCandidateVersionFailureModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh to simulate abnormal child processes")
	}
	t.Setenv("ZERO_PROBE_TEST", "private")
	for _, tc := range []struct {
		name, body string
	}{
		{"nonzero", "echo 'zero 0.2.0'; echo private >&2; exit 1"},
		{"extra output", "echo 'zero 0.2.0'; echo private"},
		{"oversized", "echo " + strings.Repeat("private", 64)},
		{"timeout", "exec /bin/sleep 10"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "zero")
			script := "#!/bin/sh\nif [ -n \"$ZERO_PROBE_TEST\" ]; then echo 'zero 0.2.0'; exit 0; fi\n" + tc.body + "\n"
			if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			err := checkCandidateVersion(ctx, path, "0.2.0")
			if err == nil || strings.Contains(err.Error(), "private") {
				t.Fatalf("expected redacted version failure, got %v", err)
			}
			if errors.Is(err, context.DeadlineExceeded) != (tc.name == "timeout") {
				t.Fatalf("unexpected deadline result: %v", err)
			}
		})
	}
}
