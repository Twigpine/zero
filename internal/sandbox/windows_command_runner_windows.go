//go:build windows

package sandbox

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func runWindowsSandboxCommand(config WindowsSandboxCommandConfig, stderr io.Writer) int {
	// OWN THE CHILDREN BEFORE ANY CHILD CAN EXIST, so one created later inherits
	// job membership at creation and a forcibly terminated helper cannot leave a
	// suspended one behind. A failure here is not fatal: it costs the
	// kill-on-close guarantee, not the sandbox, and the ordinary unwind paths
	// still run.
	//
	// THE HANDLE IS NEVER CLOSED, and that is the contract rather than a leak.
	// Closing it IS the kill: this process is a member of the job, so releasing
	// the last handle terminates it where it stands. A deferred close therefore
	// killed this helper during its own return, before the exit code below could
	// be handed back, and every sandboxed command reported 0 however it really
	// ended.
	//
	// An ordinary return takes the kill off the job instead. The holder of the
	// protected paths and the programs that a command leaves running are in the
	// job too, and they have to outlive this process.
	childJob, _ := windowsJoinChildKillJob()
	defer releaseWindowsChildKillJob(childJob)
	// Fully restricted DenyRead tokens cannot load ordinary Users-granted
	// system binaries without SID broadening; broadening is permanently off
	// because it admits write grants outside WriteRoots. Reject on both the
	// elevated and unelevated restricted-token tiers before setup or launch
	// until access-time confinement exists (PR #640).
	if err := windowsDenyReadRestrictedTokenUnsupported(config); err != nil {
		fmt.Fprintln(stderr, WindowsSandboxCommandRunnerName+": "+err.Error())
		return 1
	}
	plan, err := BuildWindowsACLPlan(config)
	if err != nil {
		fmt.Fprintln(stderr, WindowsSandboxCommandRunnerName+": "+err.Error())
		return 1
	}
	job, err := newWindowsCommandJob(plan, func() error { return ensureWindowsSetup(config) })
	if err != nil {
		fmt.Fprintln(stderr, WindowsSandboxCommandRunnerName+": "+err.Error())
		return 1
	}
	defer job.close()
	if err := ValidateWindowsNetworkPolicy(config.PermissionProfile.Network); err != nil {
		fmt.Fprintln(stderr, WindowsSandboxCommandRunnerName+": "+err.Error())
		return 1
	}
	capabilitySIDs, err := WindowsCapabilitySIDsForConfig(config)
	if err != nil {
		fmt.Fprintln(stderr, WindowsSandboxCommandRunnerName+": "+err.Error())
		return 1
	}
	offlineSID, err := WindowsOfflineMarkerSID(config.SandboxHome)
	if err != nil {
		fmt.Fprintln(stderr, WindowsSandboxCommandRunnerName+": "+err.Error())
		return 1
	}
	// Compose the restricting-SID set: both modes keep the write-capability SIDs
	// (workspace write-jail); deny additionally carries the offline-marker SID
	// that the persistent WFP block filter matches — so a deny command has no
	// network while an approved allow command reaches it, both write-jailed.
	//
	// KNOWN LIMITATION: an approved online command reaches the network, but HTTPS
	// via Windows Schannel (e.g. a Schannel-backed curl.exe) fails inside this
	// restricted token with SEC_E_NO_CREDENTIALS — Schannel can't acquire its
	// per-user TLS credential under a WRITE_RESTRICTED/LUA token. This is a
	// fundamental restricted-token vs Schannel incompatibility (the standard
	// mitigation is to run TLS in a broker process, not the sandboxed one) and
	// has no clean in-token fix. Workarounds: the degraded path (no restricted
	// token) or the in-process web_fetch tool.
	//
	// KNOWN LIMITATION: MSYS2/Cygwin binaries (Git for Windows bash.exe,
	// sh.exe, and the usr\bin coreutils) cannot initialize under this token at
	// all, whether invoked directly or spawned internally by an otherwise
	// native command (git hooks, git/gh credential helpers). The MSYS runtime
	// secures its signal pipe and shared-memory sections with explicit DACLs
	// granting only the user, Administrators, and SYSTEM (msys2-runtime
	// sigproc.cc sigproc_init -> sec_user_nih -> __sec_user), and a
	// WRITE_RESTRICTED write check must ALSO match one of the token's
	// restricted SIDs (logon SID, Everyone, capability SIDs). None of the
	// granted SIDs can be added to the restricted list without collapsing the
	// write jail (each has write access nearly everywhere), so MSYS startup
	// dies with "couldn't create signal pipe" or "CreateFileMapping <SID>.1",
	// Win32 error 5, and exit status 0xC0000142. The System32 WSL bash
	// launcher fails equivalently (the restricted token cannot connect to the
	// WSL service: Bash/Service/CreateInstance/E_ACCESSDENIED). Like Schannel,
	// this has no in-token fix; preflight blocking and output hints live in
	// internal/tools/shell_runtime.go.
	guardWindowsSharedFolders(config)
	if err := releaseWindowsSharedFolders(config); err != nil {
		fmt.Fprintln(stderr, WindowsSandboxCommandRunnerName+": "+err.Error())
		return 1
	}
	tokenSIDs := windowsRuntimeTokenSIDs(capabilitySIDs, offlineSID, config.PermissionProfile.Network.Mode)
	// WRITE_RESTRICTED keeps reads unrestricted so sandboxed commands can load
	// Users-granted executables. It is only used when DenyRead is empty (#612:
	// WRITE_RESTRICTED skips restricted-SID deny ACEs for reads). Non-empty
	// DenyRead is rejected above for both runner levels rather than launching a
	// fully restricted narrow-SID token that cannot execute normal tools.
	writeRestricted := len(config.PermissionProfile.FileSystem.DenyRead) == 0
	token, err := createWindowsRestrictedTokenForCapabilitySIDs(tokenSIDs, writeRestricted)
	if err != nil {
		fmt.Fprintln(stderr, WindowsSandboxCommandRunnerName+": "+err.Error())
		return 1
	}
	defer token.Close()
	exitCode, err := runWindowsCommandAsUser(token, config, job)
	if err != nil {
		fmt.Fprintln(stderr, WindowsSandboxCommandRunnerName+": "+err.Error())
		return 1
	}
	return exitCode
}

// applyWindowsUnelevatedACLPlanFn is a seam. The failure branch below builds
// the guidance an operator acts on, and that text is only correct by
// inspection until something drives the branch and reads it back.
var applyWindowsUnelevatedACLPlanFn = protectWindowsPaths

// ensureWindowsSetup makes sure that the permissions for the command are there.
func ensureWindowsSetup(config WindowsSandboxCommandConfig) error {
	switch config.SandboxLevel {
	case WindowsSandboxLevelRestrictedToken:
		if err := ValidateWindowsSandboxSetupMarker(WindowsSandboxSetupConfigFromCommand(config)); err != nil {
			return err
		}
		return ensureWindowsProtectedPaths(config)
	case WindowsSandboxLevelUnelevated:
		return ensureWindowsUnelevatedSetup(config)
	default:
		return fmt.Errorf("unsupported Windows sandbox level %q", config.SandboxLevel)
	}
}

// ensureWindowsUnelevatedSetup applies the workspace ACL plan from the current
// (non-elevated) process so the write-restricted token has somewhere its
// capability SIDs are granted. DACL edits on user-owned workspace and temp
// roots need no Administrator rights; the WFP network filters DO, so this tier
// provisions no network enforcement — the offline-marker SID composed into the
// token stays inert until an elevated `zero sandbox setup` installs the block
// filters. Applied plans are recorded by hash so repeat commands skip the
// re-apply; like the elevated setup, grants are left in place (the rollback is
// deliberately discarded) because they only name synthetic capability SIDs
// that no other token carries.
//
// Commands that start together wait for one of them to do the setup instead of
// each doing all of it, and the marker keeps every plan they record.
func ensureWindowsUnelevatedSetup(config WindowsSandboxCommandConfig) error {
	_, _, done, err := windowsUnelevatedSetupState(config)
	if err != nil || done {
		return err
	}
	lock, err := lockWindowsUnelevatedSetup(config.SandboxHome)
	if err != nil {
		return err
	}
	defer lock.release()
	// Look again: the command that held the lock may have done this setup, or
	// have given a shared root the identity this plan has to name.
	applied, plan, done, err := windowsUnelevatedSetupState(config)
	if err != nil || done {
		return err
	}
	if err := applyWindowsUnelevatedACLPlanFn(plan); err != nil {
		// Both remedies below are real. An earlier version offered `--sandbox
		// forbid`, which is not: SandboxPreferenceForbid is an internal engine
		// state with no flag behind it, so following that advice produced an
		// unknown option and left the reader stuck on a failure they had just been
		// told how to clear. A recovery instruction that does not work is worse
		// than none, because it costs the reader the time to discover that.
		return fmt.Errorf("apply unelevated workspace ACLs: %w", explainWindowsACLError(err, " — the workspace may be on a filesystem the current user does not own; "+
			"run `zero sandbox setup` from an elevated (Administrator) terminal, "+
			`or turn the sandbox off in your user config with "sandbox": {"enabled": false}`))
	}
	return recordWindowsUnelevatedAppliedPlan(config.SandboxHome, applied)
}

// windowsUnelevatedSetupState returns what still has to be applied for config and
// whether that is nothing. The marker says whether the plan was applied before.
func windowsUnelevatedSetupState(config WindowsSandboxCommandConfig) (WindowsUnelevatedAppliedPlan, WindowsACLPlan, bool, error) {
	applied, plan, err := buildWindowsUnelevatedAppliedPlan(config)
	if err != nil {
		return WindowsUnelevatedAppliedPlan{}, WindowsACLPlan{}, false, err
	}
	marker, err := loadWindowsUnelevatedSetupMarker(config.SandboxHome)
	if err != nil {
		return WindowsUnelevatedAppliedPlan{}, WindowsACLPlan{}, false, err
	}
	if !marker.contains(applied) {
		return applied, plan, false, nil
	}
	protected := windowsProtectedPathEntries(plan)
	done, err := windowsPathsProtected(protected)
	return applied, protected, done, err
}

// ensureWindowsProtectedPaths does for a setup made as administrator what
// ensureWindowsUnelevatedSetup does with every command: it protects what was not there
// at setup.
func ensureWindowsProtectedPaths(config WindowsSandboxCommandConfig) error {
	plan, err := BuildWindowsACLPlan(config)
	if err != nil {
		return err
	}
	protected := windowsProtectedPathEntries(plan)
	if done, err := windowsPathsProtected(protected); err != nil || done {
		return err
	}
	lock, err := lockWindowsUnelevatedSetup(config.SandboxHome)
	if err != nil {
		return err
	}
	defer lock.release()
	if err := protectWindowsPaths(protected); err != nil {
		return fmt.Errorf("protect paths in the workspace: %w", explainWindowsACLError(err, "; run `zero sandbox setup` again from an elevated (Administrator) terminal"))
	}
	return nil
}

// lockWindowsUnelevatedSetup waits until no other process is setting up under
// sandboxHome. Windows drops the lock when its holder exits, so a killed command
// cannot leave it behind.
func lockWindowsUnelevatedSetup(sandboxHome string) (runtimeLeaseHandle, error) {
	path := WindowsUnelevatedSetupMarkerPath(sandboxHome) + ".lock"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return runtimeLeaseHandle{}, fmt.Errorf("create windows unelevated setup lock dir: %w", err)
	}
	lock, err := acquireExclusiveRuntimeLease(path)
	if err != nil {
		return runtimeLeaseHandle{}, fmt.Errorf("lock windows unelevated setup: %w", err)
	}
	return lock, nil
}
