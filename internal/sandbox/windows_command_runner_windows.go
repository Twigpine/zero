//go:build windows

package sandbox

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/sys/windows"
)

func runWindowsSandboxCommand(config WindowsSandboxCommandConfig, stderr io.Writer) int {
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
	makeMissingGitPaths(config.PermissionProfile.FileSystem, windowsMaxLinkedTrees)
	gitEntries, absent, err := windowsGitEntries(config)
	if err != nil {
		fmt.Fprintln(stderr, WindowsSandboxCommandRunnerName+": "+err.Error())
		return 1
	}
	plan.Entries = append(plan.Entries, gitEntries...)
	job, err := newWindowsCommandJob(plan, absent, func() error { return ensureWindowsSetup(config) })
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
	appeared := job.watch()
	exitCode, err := runWindowsCommandAsUser(token, config, job)
	if message := appeared(); message != "" {
		fmt.Fprintln(stderr, message)
		return 1
	}
	if err != nil {
		fmt.Fprintln(stderr, WindowsSandboxCommandRunnerName+": "+err.Error())
		return 1
	}
	return exitCode
}

// ensureWindowsSetup makes sure that the permissions for the command are there.
func ensureWindowsSetup(config WindowsSandboxCommandConfig) error {
	switch config.SandboxLevel {
	case WindowsSandboxLevelRestrictedToken:
		setupConfig := WindowsSandboxSetupConfigFromCommand(config)
		if err := ValidateWindowsSandboxSetupMarker(setupConfig); err != nil {
			return err
		}
		// The marker and the stamp are about intent and about the pathname. Whether
		// the objects still carry the grant is a third question, and it is the one
		// that decides whether this child can write its temp and cache directories.
		// The unelevated tier below answers it by reading the descriptors and
		// re-applying; this tier cannot repeat an elevated provisioning, so it
		// refuses and names the action.
		if err := ValidateWindowsSandboxLaunchGrants(setupConfig); err != nil {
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
	if err := protectWindowsPaths(plan); err != nil {
		return fmt.Errorf("apply unelevated workspace ACLs: %w", explainWindowsACLError(err, " — the workspace may be on a filesystem the current user does not own; "+
			"run `zero sandbox setup` from an elevated (Administrator) terminal, or re-run with `--sandbox forbid` to skip OS sandboxing"))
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
	if plan, err = addWindowsGitEntries(config, plan); err != nil {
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
	if err != nil {
		return WindowsUnelevatedAppliedPlan{}, WindowsACLPlan{}, false, err
	}
	// The marker says this plan was applied; the runtime root has to agree. See
	// windowsACLPlanStillApplied: it can be removed and recreated between commands
	// under the same pathname, which leaves the plan hash identical and the
	// capability grant gone.
	//
	// Only the runtime root is repaired. A command can put a link in place of a
	// folder it may write to, or of one above it, and then this grant is missing
	// as well: applying the plan again would open the folder behind the link. The
	// runtime root is opened without following links.
	runtimePlan := WindowsACLPlan{}
	for _, entry := range plan.Entries {
		if _, _, owned := windowsSandboxRuntimeOwnedTail(entry.Path); owned {
			runtimePlan.Entries = append(runtimePlan.Entries, entry)
		}
	}
	missing := WindowsACLPlan{Entries: slices.Concat(protected.Entries, runtimePlan.Entries)}
	return applied, missing, done && windowsACLPlanStillApplied(runtimePlan), nil
}

// ensureWindowsProtectedPaths does for a setup made as administrator what
// ensureWindowsUnelevatedSetup does with every command: it protects what was not there
// at setup.
func ensureWindowsProtectedPaths(config WindowsSandboxCommandConfig) error {
	plan, err := BuildWindowsACLPlan(config)
	if err != nil {
		return err
	}
	if plan, err = addWindowsGitEntries(config, plan); err != nil {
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
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return runtimeLeaseHandle{}, fmt.Errorf("lock windows unelevated setup: %w", err)
	}
	lock := runtimeLeaseHandle{file: file}
	if err := windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, &lock.overlapped); err != nil {
		_ = file.Close()
		return runtimeLeaseHandle{}, fmt.Errorf("lock windows unelevated setup: %w", err)
	}
	return lock, nil
}
