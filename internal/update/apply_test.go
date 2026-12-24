package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/release"
)

func TestApplyReturnsNoopWhenUpToDate(t *testing.T) {
	result, err := Apply(context.Background(), Options{
		CurrentVersion: "0.2.0",
		GOOS:           "linux",
		GOARCH:         "amd64",
		Fetch: func(_ context.Context, endpoint string) (Release, error) {
			return releaseForTarget(t, "v0.2.0", "linux", "amd64"), nil
		},
	})
	if err != nil {
		t.Fatalf("Apply returned error: %v", err)
	}
	if result.Applied {
		t.Fatalf("expected Applied=false when already up to date, got %#v", result)
	}
}

func TestApplyStandaloneUpdateReplacesBinary(t *testing.T) {
	binaryName := "zero"
	// macOS ships no optional helper binaries (matching scripts/postinstall.mjs),
	// so there's nothing to refresh there; only linux/windows have one to check.
	optionalName := ""
	switch runtime.GOOS {
	case "windows":
		binaryName = "zero.exe"
		optionalName = "zero-windows-command-runner.exe"
	case "linux":
		optionalName = "zero-seccomp"
	}

	installDir := t.TempDir()
	executablePath := filepath.Join(installDir, binaryName)
	if err := os.WriteFile(executablePath, []byte("old-binary"), 0o755); err != nil {
		t.Fatalf("WriteFile executable: %v", err)
	}
	// Only pre-existing optional helpers should be refreshed; an absent one
	// (e.g. the platform's other optional helper) must not be introduced.
	var existingHelperPath string
	if optionalName != "" {
		existingHelperPath = filepath.Join(installDir, optionalName)
		if err := os.WriteFile(existingHelperPath, []byte("old-helper"), 0o755); err != nil {
			t.Fatalf("WriteFile helper: %v", err)
		}
	}

	wantBinary := versionFixture(t, "0.2.0")
	asset := candidateRelease(t, binaryName, wantBinary).ReleaseAsset
	original := currentExecutable
	currentExecutable = func() (string, error) { return executablePath, nil }
	t.Cleanup(func() { currentExecutable = original })
	t.Setenv(EnvUpdateReleaseURL, "")
	install, err := Apply(context.Background(), Options{
		CurrentVersion: "0.1.0", GOOS: "linux", GOARCH: "amd64",
		Fetch: func(context.Context, string) (Release, error) {
			return Release{TagName: "v0.2.0", Assets: []Asset{
				{Name: asset.ArchiveName, BrowserDownloadURL: asset.ArchiveURL},
				{Name: asset.ChecksumName, BrowserDownloadURL: asset.ChecksumURL},
				{Name: asset.ChecksumName + ".sig", BrowserDownloadURL: asset.SignatureURL},
			}}, nil
		},
	})
	if err != nil || !install.Applied || len(install.Warnings) != 0 {
		t.Fatalf("Apply = %+v, %v", install, err)
	}

	data, err := os.ReadFile(executablePath)
	if err != nil {
		t.Fatalf("ReadFile executable: %v", err)
	}
	if string(data) != wantBinary {
		t.Fatal("executable does not match the candidate")
	}

	if optionalName != "" {
		helperData, err := os.ReadFile(existingHelperPath)
		if err != nil {
			t.Fatalf("ReadFile helper: %v", err)
		}
		wantHelper := "new-helper"
		if runtime.GOOS == "windows" {
			wantHelper = "new-helper-exe"
		}
		if string(helperData) != wantHelper {
			t.Fatalf("helper content = %q, want %q", helperData, wantHelper)
		}
	}

	if runtime.GOOS != "windows" {
		if install.RollbackPath == "" || !strings.Contains(FormatApply(install), install.RollbackPath) {
			t.Fatal("missing rollback path")
		}
		if old, err := os.ReadFile(install.RollbackPath); err != nil || string(old) != "old-binary" {
			t.Fatalf("rollback copy does not contain the original: %v", err)
		}
	} else if install.RollbackPath != "" {
		t.Fatal("Windows recovery copies are temporary")
	}
	entries, err := os.ReadDir(installDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		// Windows tracks temporary recovery copies of both the binary and helpers.
		windowsRecovery := runtime.GOOS == "windows" && strings.HasSuffix(name, ".old") &&
			(strings.HasPrefix(name, binaryName+".zero-update-") ||
				optionalName != "" && strings.HasPrefix(name, optionalName+".zero-update-"))
		if name == binaryName || name == optionalName || windowsRecovery || name == filepath.Base(install.RollbackPath) {
			continue
		}
		t.Fatalf("unexpected extra file left in install dir: %s", name)
	}
}

func TestApplyStandaloneUpdateWarnsWhenHelperRefreshFails(t *testing.T) {
	binaryName := "zero"
	optionalName := "zero-seccomp"
	switch runtime.GOOS {
	case "windows":
		binaryName = "zero.exe"
		optionalName = "zero-windows-command-runner.exe"
	case "darwin":
		t.Skip("macOS ships no optional helper binaries to refresh")
	}

	installDir := t.TempDir()
	executablePath := filepath.Join(installDir, binaryName)
	if err := os.WriteFile(executablePath, []byte("old-binary"), 0o755); err != nil {
		t.Fatalf("WriteFile executable: %v", err)
	}
	// The helper must already exist for a refresh to be attempted at all.
	existingHelperPath := filepath.Join(installDir, optionalName)
	if err := os.WriteFile(existingHelperPath, []byte("old-helper"), 0o755); err != nil {
		t.Fatalf("WriteFile helper: %v", err)
	}
	// Force the helper's staging to fail. It cannot be provoked from outside any
	// more: the staging location is created exclusively under a name (POSIX: a
	// private directory) that nothing else can predict or occupy, which is the
	// point of the fix. So fail it through the seam instead.
	stubStageBinaryFailure(t, existingHelperPath, errors.New("staging is unavailable in this test"))

	wantBinary := versionFixture(t, "0.2.0")
	result := candidateRelease(t, binaryName, wantBinary)

	install, err := applyStandaloneUpdate(context.Background(), result, executablePath)
	if err != nil {
		t.Fatalf("applyStandaloneUpdate returned error: %v", err)
	}
	if len(install.warnings) != 1 || !strings.Contains(install.warnings[0], optionalName) {
		t.Fatalf("expected one warning mentioning %s, got %v", optionalName, install.warnings)
	}

	data, err := os.ReadFile(executablePath)
	if err != nil {
		t.Fatalf("ReadFile executable: %v", err)
	}
	if string(data) != wantBinary {
		t.Fatal("main binary should still be updated despite helper failure")
	}
}

// TestApplyStandaloneUpdateFailsWhenHelperRefreshReportsTampering covers
// jatmn's #751 P2. An optional helper that merely fails to refresh stays a
// warning — the sandbox degrades fine on a stale helper. Possible tampering is
// different in kind: the helper's path may now hold content the updater could
// not verify, and helpers are resolved from the install directory and executed
// by the sandbox runner, so reporting Applied: true and exiting 0 would hand
// the operator a success while a sibling executable is suspect.
func TestApplyStandaloneUpdateFailsWhenHelperRefreshReportsTampering(t *testing.T) {
	binaryName := "zero"
	optionalName := "zero-seccomp"
	switch runtime.GOOS {
	case "windows":
		binaryName = "zero.exe"
		optionalName = "zero-windows-command-runner.exe"
	case "darwin":
		t.Skip("macOS ships no optional helper binaries to refresh")
	}

	installDir := t.TempDir()
	executablePath := filepath.Join(installDir, binaryName)
	if err := os.WriteFile(executablePath, []byte("old-binary"), 0o755); err != nil {
		t.Fatalf("WriteFile executable: %v", err)
	}
	existingHelperPath := filepath.Join(installDir, optionalName)
	if err := os.WriteFile(existingHelperPath, []byte("old-helper"), 0o755); err != nil {
		t.Fatalf("WriteFile helper: %v", err)
	}
	stubStageBinaryFailure(t, existingHelperPath, fmt.Errorf("promote: %w", ErrTargetPossiblyTampered))

	result := candidateRelease(t, binaryName, versionFixture(t, "0.2.0"))

	install, err := applyStandaloneUpdate(context.Background(), result, executablePath)
	if !errors.Is(err, ErrTargetPossiblyTampered) {
		t.Fatalf("applyStandaloneUpdate error = %v, want it to wrap ErrTargetPossiblyTampered", err)
	}
	if !strings.Contains(err.Error(), optionalName) {
		t.Fatalf("error = %v, want it to name the helper %q", err, optionalName)
	}
	if len(install.warnings) != 0 {
		t.Fatalf("tampering must not be reported as a warning: %v", install.warnings)
	}
	mainData, readErr := os.ReadFile(executablePath)
	if readErr != nil {
		t.Fatalf("ReadFile main binary: %v", readErr)
	}
	if string(mainData) != "old-binary" {
		t.Fatalf("main binary = %q, want old-binary so a retry still sees the update", mainData)
	}
}

func TestApplyStandaloneUpdateRejectsChecksumMismatch(t *testing.T) {
	binaryName := "zero"
	if runtime.GOOS == "windows" {
		binaryName = "zero.exe"
	}

	installDir := t.TempDir()
	executablePath := filepath.Join(installDir, binaryName)
	if err := os.WriteFile(executablePath, []byte("old-binary"), 0o755); err != nil {
		t.Fatalf("WriteFile executable: %v", err)
	}

	archiveName := "zero-v0.2.0-linux-x64.tar.gz"
	archiveDir := t.TempDir()
	archivePath := filepath.Join(archiveDir, archiveName)
	writeTestTarGz(t, archivePath, map[string]string{"zero": "new-binary", "zero.exe": "new-binary-exe"})

	badChecksumText, err := release.FormatSHA256Checksum("0000000000000000000000000000000000000000000000000000000000000000"[:64], archiveName)
	if err != nil {
		t.Fatalf("FormatSHA256Checksum: %v", err)
	}

	result := signedTestRelease(t, archivePath, badChecksumText)

	if _, err := applyStandaloneUpdate(context.Background(), result, executablePath); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got %v", err)
	}

	data, err := os.ReadFile(executablePath)
	if err != nil {
		t.Fatalf("ReadFile executable: %v", err)
	}
	if string(data) != "old-binary" {
		t.Fatalf("executable should be untouched after checksum failure, got %q", data)
	}
}

// Even a valid signature for a different target must not authorize this archive.
func TestVerifyArchiveChecksumRejectsFilenameMismatch(t *testing.T) {
	dir := t.TempDir()

	decoyName := "decoy.tar.gz"
	decoyPath := filepath.Join(dir, decoyName)
	if err := os.WriteFile(decoyPath, []byte("decoy contents"), 0o644); err != nil {
		t.Fatalf("WriteFile decoy: %v", err)
	}
	decoyChecksum, err := release.SHA256File(decoyPath)
	if err != nil {
		t.Fatalf("SHA256File: %v", err)
	}
	checksumText, err := release.FormatSHA256Checksum(decoyChecksum, decoyName)
	if err != nil {
		t.Fatalf("FormatSHA256Checksum: %v", err)
	}
	result := signedTestRelease(t, filepath.Join(dir, "zero-v0.2.0-linux-x64.tar.gz"), checksumText)
	err = downloadSignedArchive(context.Background(), result.ReleaseAsset, filepath.Join(dir, "zero-v0.2.0-linux-x64.tar.gz"))
	if err == nil {
		t.Fatal("expected error when checksum file references a different archive")
	}
	if !strings.Contains(err.Error(), decoyName) || !strings.Contains(err.Error(), "zero-v0.2.0-linux-x64.tar.gz") {
		t.Fatalf("expected error to name both the referenced file and the expected one, got %q", err)
	}
}

// An install of the old package name gets no further releases, so npm would
// reinstall the same build and Apply would report an update that did not
// happen. It must refuse with the switch steps in the one safe order, without
// waiting on a release check that cannot change the answer.
func TestApplyRefusesALegacyNpmInstallWithTheSwitchSteps(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "zero")
	original := []byte("legacy binary")
	if err := os.WriteFile(binary, original, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"name":"@gitlawb/zero","version":"0.10.0-linux-x64","os":["linux"],"cpu":["x64"]}`
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	restore := currentExecutable
	currentExecutable = func() (string, error) { return binary, nil }
	t.Cleanup(func() { currentExecutable = restore })

	_, err := Apply(context.Background(), Options{
		CurrentVersion: "0.10.0",
		Fetch: func(context.Context, string) (Release, error) {
			t.Error("Apply ran the release check for a legacy install; the refusal must not depend on the network")
			return Release{}, errors.New("offline")
		},
	})
	if err == nil {
		t.Fatal("Apply did not refuse a legacy npm install")
	}
	message := err.Error()
	uninstall := strings.Index(message, "npm uninstall -g @gitlawb/zero")
	install := strings.Index(message, "npm install -g @twigpine/zero")
	if uninstall < 0 || install < 0 {
		t.Fatalf("refusal does not give both switch commands: %q", message)
	}
	if uninstall > install {
		t.Fatalf("refusal installs before uninstalling, which npm rejects with EEXIST: %q", message)
	}
	after, readErr := os.ReadFile(binary)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(after) != string(original) {
		t.Error("Apply rewrote the binary it refused to update")
	}
}
