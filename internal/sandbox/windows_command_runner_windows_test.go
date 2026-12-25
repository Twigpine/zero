//go:build windows

package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// A command that finds another one doing the setup waits for it, and then uses
// what it did instead of doing it all over again.
func TestEnsureWindowsUnelevatedSetupWaitsForTheRunningOne(t *testing.T) {
	config := testWindowsUnelevatedCommandConfig(t)
	protected := filepath.Join(config.WorkspaceRoots[0], ".git")
	if err := os.Mkdir(protected, 0o700); err != nil {
		t.Fatal(err)
	}
	applied, plan, err := buildWindowsUnelevatedAppliedPlan(config)
	if err != nil {
		t.Fatalf("buildWindowsUnelevatedAppliedPlan: %v", err)
	}
	// The running setup only does the grants, which have to be there for the marker
	// to count. The missing deny on .git shows whether the setup was done again.
	grants := WindowsACLPlan{}
	for _, entry := range plan.Entries {
		if entry.Action == WindowsACLAllowWrite {
			grants.Entries = append(grants.Entries, entry)
		}
	}
	running, err := lockWindowsUnelevatedSetup(config.SandboxHome)
	if err != nil {
		t.Fatalf("lockWindowsUnelevatedSetup: %v", err)
	}
	released := false
	defer func() {
		if !released {
			running.release()
		}
	}()

	finished := make(chan error, 1)
	go func() { finished <- ensureWindowsUnelevatedSetup(config) }()
	select {
	case err := <-finished:
		t.Fatalf("the setup did not wait for the one that was running: err=%v", err)
	case <-time.After(300 * time.Millisecond):
	}

	if _, err := applyWindowsACLPlan(grants); err != nil {
		t.Fatalf("applyWindowsACLPlan: %v", err)
	}
	before := testWindowsDescriptor(t, protected).String()
	if err := recordWindowsUnelevatedAppliedPlan(config.SandboxHome, applied); err != nil {
		t.Fatalf("recordWindowsUnelevatedAppliedPlan: %v", err)
	}
	running.release()
	released = true
	if err := <-finished; err != nil {
		t.Fatalf("ensureWindowsUnelevatedSetup: %v", err)
	}
	if after := testWindowsDescriptor(t, protected).String(); after != before {
		t.Fatal("the setup was done again although the marker already had it")
	}
}

// Every plan has to stay in the marker, or its workspace pays for the setup again.
func TestEnsureWindowsUnelevatedSetupKeepsEveryPlanRecordedAtOnce(t *testing.T) {
	const workspaces = 8
	home := filepath.Join(t.TempDir(), ".zero-sandbox")
	configs := make([]WindowsSandboxCommandConfig, workspaces)
	plans := make([]WindowsUnelevatedAppliedPlan, workspaces)
	for i := range configs {
		configs[i] = testWindowsUnelevatedCommandConfig(t)
		configs[i].SandboxHome = home
		// The first look at a workspace gives it an identity and saves that.
		applied, _, err := buildWindowsUnelevatedAppliedPlan(configs[i])
		if err != nil {
			t.Fatalf("buildWindowsUnelevatedAppliedPlan: %v", err)
		}
		plans[i] = applied
	}

	var group sync.WaitGroup
	errs := make([]error, workspaces)
	for i := range configs {
		group.Go(func() { errs[i] = ensureWindowsUnelevatedSetup(configs[i]) })
	}
	group.Wait()

	marker, err := loadWindowsUnelevatedSetupMarker(home)
	if err != nil {
		t.Fatalf("loadWindowsUnelevatedSetupMarker: %v", err)
	}
	for i := range configs {
		if errs[i] != nil {
			t.Fatalf("setup %d: %v", i, errs[i])
		}
		if !marker.contains(plans[i]) {
			t.Fatalf("the marker lost workspace %d: it has %d of %d plans", i, len(marker.AppliedPlans), workspaces)
		}
	}
}

// A new workspace shares the temp folder with the ones before it. Its setup must
// not rewrite the files that are already there.
func TestEnsureWindowsUnelevatedSetupDoesNotRewriteTheSharedTempFolder(t *testing.T) {
	shared := t.TempDir()
	file := filepath.Join(shared, "file.txt")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	before := testWindowsDescriptor(t, file)
	home := filepath.Join(t.TempDir(), ".zero-sandbox")
	next := func() WindowsSandboxCommandConfig {
		config := testWindowsUnelevatedCommandConfig(t)
		config.SandboxHome = home
		fs := &config.PermissionProfile.FileSystem
		fs.WriteRoots = append(fs.WriteRoots, WritableRoot{Root: shared})
		return config
	}

	if err := ensureWindowsUnelevatedSetup(next()); err != nil {
		t.Fatalf("first workspace: %v", err)
	}
	sid, err := WindowsWritableRootCapabilitySID(home, shared)
	if err != nil {
		t.Fatalf("WindowsWritableRootCapabilitySID: %v", err)
	}
	if !testWindowsHasSID(t, file, sid) {
		t.Fatal("the first setup did not reach the file in the shared folder")
	}

	setOnlyThisWindowsDescriptor(t, file, before)
	second := next()
	if err := ensureWindowsUnelevatedSetup(second); err != nil {
		t.Fatalf("second workspace: %v", err)
	}
	if testWindowsHasSID(t, file, sid) {
		t.Fatal("the second workspace rewrote a file in the shared folder")
	}
	workspaceSID, err := WindowsWorkspaceCapabilitySID(home, second.WorkspaceRoots[0])
	if err != nil {
		t.Fatalf("WindowsWorkspaceCapabilitySID: %v", err)
	}
	if !testWindowsHasSID(t, second.WorkspaceRoots[0], workspaceSID) {
		t.Fatal("the second workspace did not get its own entry")
	}
}

func TestEnsureWindowsUnelevatedSetupReportsAFailedApply(t *testing.T) {
	config := testWindowsUnelevatedCommandConfig(t)
	fs := &config.PermissionProfile.FileSystem
	fs.WriteRoots = append(fs.WriteRoots, WritableRoot{Root: filepath.Join(t.TempDir(), "gone")})
	if err := ensureWindowsUnelevatedSetup(config); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("ensureWindowsUnelevatedSetup = %v, want the missing folder reported", err)
	}
	marker, err := loadWindowsUnelevatedSetupMarker(config.SandboxHome)
	if err != nil {
		t.Fatalf("loadWindowsUnelevatedSetupMarker: %v", err)
	}
	if len(marker.AppliedPlans) != 0 {
		t.Fatalf("a failed setup was recorded as done: %+v", marker)
	}
}

// Any number of sessions hold the shared lease at the same time.
func TestSharedRuntimeLeasesDoNotWaitForEachOther(t *testing.T) {
	root := runtimeRootForAcquisition(t)
	first, _, err := acquireRuntimeLeaseForPlatform(root)
	if err != nil {
		t.Fatalf("first lease: %v", err)
	}
	defer first.release()
	second := make(chan error, 1)
	go func() {
		lease, _, err := acquireRuntimeLeaseForPlatform(root)
		lease.release()
		second <- err
	}()
	select {
	case err := <-second:
		if err != nil {
			t.Fatalf("second lease: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the second shared lease waited for the first")
	}
}

// The runtime root can be removed and made again between two commands. That is
// repaired. A command can also replace a folder above one of its write roots by a
// link, and the folder behind it must stay closed when that happens.
func TestEnsureWindowsUnelevatedSetupRepairsOnlyTheRuntimeRoot(t *testing.T) {
	config := testWindowsUnelevatedCommandConfig(t)
	tools, outside := filepath.Join(config.WorkspaceRoots[0], "tools"), t.TempDir()
	runtimeRoot := filepath.Join(t.TempDir(), "zero", "runtime", "v1", "0123456789abcdef")
	for _, folder := range []string{filepath.Join(tools, "data"), filepath.Join(outside, "data"), runtimeRoot} {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	fs := &config.PermissionProfile.FileSystem
	fs.WriteRoots = append(fs.WriteRoots, WritableRoot{Root: filepath.Join(tools, "data")}, WritableRoot{Root: runtimeRoot})
	sidOf := func(root string) string {
		t.Helper()
		sid, err := WindowsWritableRootCapabilitySID(config.SandboxHome, root)
		if err != nil {
			t.Fatal(err)
		}
		return sid
	}
	if err := ensureWindowsUnelevatedSetup(config); err != nil {
		t.Fatal(err)
	}
	if !testWindowsHasSID(t, filepath.Join(tools, "data"), sidOf(filepath.Join(tools, "data"))) || !testWindowsHasSID(t, runtimeRoot, sidOf(runtimeRoot)) {
		t.Fatal("the first setup did not open the write roots")
	}

	if err := os.Rename(tools, tools+" old"); err != nil {
		t.Fatal(err)
	}
	makeLink(t, tools, outside)
	if err := os.Remove(runtimeRoot); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(runtimeRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ensureWindowsUnelevatedSetup(config); err != nil {
		t.Fatal(err)
	}
	if !testWindowsHasSID(t, runtimeRoot, sidOf(runtimeRoot)) {
		t.Error("the new runtime root was not opened")
	}
	if testWindowsHasSID(t, filepath.Join(outside, "data"), sidOf(filepath.Join(tools, "data"))) {
		t.Error("a link in the workspace opened a folder outside of it")
	}
}
