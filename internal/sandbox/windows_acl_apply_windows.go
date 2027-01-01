//go:build windows

package sandbox

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const windowsFileDeleteChild windows.ACCESS_MASK = 0x00000040

const (
	windowsAccessAllowedObjectAceType         = 0x5
	windowsAccessDeniedObjectAceType          = 0x6
	windowsAccessAllowedCallbackAceType       = 0x9
	windowsAccessAllowedCallbackObjectAceType = 0xB
)

type windowsACLPathGroup struct {
	Path string
	// Anchor is the write root Path was derived from, empty when the operator
	// named the path. See verifyWindowsACLHandleUnderAnchor.
	Anchor      string
	Entries     []WindowsACLEntry
	Materialize bool
	// SkipUnchanged leaves a target alone when its DACL already holds every
	// entry. See applyMissingWindowsACLs.
	SkipUnchanged bool
	// Stamp is set for the runtime root of a setup.
	Stamp *windowsACLStampRequest
}

type windowsACLSnapshot struct {
	Path string
	// Anchor is the one of the group, because the path is opened again to take it back.
	Anchor       string
	Descriptor   *windows.SECURITY_DESCRIPTOR
	Materialized bool
	// Identity is the object the forward apply actually modified, captured from
	// the open handle. Compensation reopens BY NAME, and a name is not an
	// object: see rollbackWindowsACLSnapshots.
	Identity windowsObjectIdentity
	// MayBeLink is set for a target that is only kept in place.
	MayBeLink bool
}

// windowsObjectIdentity identifies a filesystem object independently of the
// name it currently answers to.
type windowsObjectIdentity struct {
	volume uint32
	high   uint32
	low    uint32
	valid  bool
}

func windowsIdentityFromHandle(handle windows.Handle) windowsObjectIdentity {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return windowsObjectIdentity{}
	}
	return windowsObjectIdentity{
		volume: info.VolumeSerialNumber,
		high:   info.FileIndexHigh,
		low:    info.FileIndexLow,
		valid:  true,
	}
}

// matches is deliberately false when either side is unknown. A compensation
// that cannot prove it is acting on the object it changed must not act.
func (id windowsObjectIdentity) matches(other windowsObjectIdentity) bool {
	return id.valid && other.valid &&
		id.volume == other.volume && id.high == other.high && id.low == other.low
}

// windowsACLStampRequest asks the apply to write the runtime setup stamp THROUGH
// THE SAME HANDLE it just applied the capability ACE through.
//
// The stamp exists to prove that the directory a command later uses is the
// object setup granted the ACE to. Writing it afterwards by pathname cannot
// prove that, however carefully the second open is done: the ACE goes on
// through a rooted handle, that handle closes, network setup runs, and only then
// does the marker write re-open the name. A local process that can reach the
// user-owned runtime tree can remove the predictable root in that window and
// put an ordinary directory in its place. The re-open correctly rejects a
// junction, but an ordinary replacement is not a reparse point and is not the
// ACL-bearing object either, so it collects a valid-looking stamp. Marker
// validation then passes over a directory with no capability ACE, and the next
// WRITE_RESTRICTED command fails its cache and TMP writes with setup insisting
// it is current.
//
// Closing that means never naming the target again after the ACE lands. The
// hash is known before the apply, so the stamp can simply ride along.
type windowsACLStampRequest struct {
	Root     string
	PlanHash string
	// RootIdentity is the file identity of the runtime directory the SNAPSHOT
	// read, and RootIdentified says whether that capture actually succeeded.
	//
	// TWO OPENS OF ONE NAME ARE NOT ONE OBJECT. The snapshot proved "these prior
	// bytes belong to B" through its own handle and then closed it; the apply
	// resolved the same pathname again and mutated whatever answered, without
	// either of them ever proving B and that object are the same. The root owner
	// can rename the prior root aside, put an ordinary directory at the
	// predictable name for the snapshot, and restore the original before the
	// apply. The setup lease is a sibling and does not bind the root entry.
	//
	// The consequence was not merely a wrong ACL. On a later failure, stamp
	// compensation compared the object it found against the snapshot's identity,
	// refused to restore, and left this run's stamp on a directory whose marker
	// still described the previous successful setup: a failed setup invalidating a
	// good one.
	RootIdentity   string
	RootIdentified bool
}

// windowsACLStampSwapHook fires in the exact window this design closes: after
// the capability ACE is on the object and before the stamp is written. Nil in
// production; a test uses it to replace the runtime root with an ordinary
// directory, which is what a local process would do.
var windowsACLStampSwapHook func(path string)

// windowsACLStampWriteHook replaces the ride-along stamp write. Nil in
// production; a test uses it to reach the post-commit failure path, which no
// ordinary input produces once the bound handle is already open.
var windowsACLStampWriteHook func(path string) error

// verifyStampRootIdentity refuses when the object this apply holds is not the one
// the snapshot read.
//
// windowsACLStampIdentitySwapHook exists so a test can substitute the directory
// in exactly the interval between the two opens, which is otherwise unreachable
// from any ordinary input.
func verifyStampRootIdentity(handle windows.Handle, path string, stamp *windowsACLStampRequest) error {
	if !stamp.RootIdentified {
		return fmt.Errorf("the sandbox runtime root %s could not be identified when its prior state was recorded, so this setup cannot prove it is about to change the same directory", path)
	}
	identity, err := handleRuntimeIdentity(handle)
	if err != nil {
		return fmt.Errorf("identify the sandbox runtime root %s before applying its ACL: %w", path, err)
	}
	if identity != stamp.RootIdentity {
		return fmt.Errorf("the sandbox runtime root %s is no longer the directory this run recorded the prior state of, so applying the ACL and stamp here would attest to an object nobody inspected", path)
	}
	return nil
}

// windowsACLStampIdentitySwapHook fires in the interval between the snapshot's
// close and the apply's open, which is where a substitution can actually land.
// Nil in production.
var windowsACLStampIdentitySwapHook func(path string)

// windowsSameRuntimeRootPath compares two runtime roots the way the filesystem
// does, so the stamp rides along with the right target regardless of spelling.
// Beside its only caller: in the shared file it was dead code on every other
// platform.
func windowsSameRuntimeRootPath(left, right string) bool {
	left = filepath.Clean(strings.TrimSpace(left))
	right = filepath.Clean(strings.TrimSpace(right))
	if left == "" || right == "" {
		return false
	}
	return strings.EqualFold(left, right)
}

// writeRidingStamp writes the stamp through the handle the capability ACE was
// applied on, or through the test hook when one is installed.
func writeRidingStamp(handle windows.Handle, path string, planHash string) error {
	if windowsACLStampWriteHook != nil {
		return windowsACLStampWriteHook(path)
	}
	return writeWindowsRuntimeStampToDirectoryHandle(handle, windowsSandboxRuntimeStampName(planHash), planHash)
}

// restoreWindowsACLThroughHandle puts a captured DACL back on the object the
// handle names, by handle rather than by pathname for the same reason the stamp
// rides along: after the apply, the name is no longer proof of the object.
func restoreWindowsACLThroughHandle(handle windows.Handle, descriptor *windows.SECURITY_DESCRIPTOR) error {
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return fmt.Errorf("read the captured windows DACL: %w", err)
	}
	return windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

func applyWindowsACLPlan(plan WindowsACLPlan) (func() error, error) {
	return applyWindowsACLPlanWithStamp(plan, nil)
}

func applyWindowsACLPlanWithStamp(plan WindowsACLPlan, stamp *windowsACLStampRequest) (func() error, error) {
	groups := groupWindowsACLPlanByPath(plan)
	for i := range groups {
		if stamp != nil && windowsSameRuntimeRootPath(stamp.Root, groups[i].Path) {
			groups[i].Stamp = stamp
		}
	}
	return applyWindowsACLPathGroups(groups)
}

// applyMissingWindowsACLs applies the plan only where a target does not hold
// its entries yet. Setting a DACL on a directory makes Windows rewrite every
// file below it, even when the DACL is the one already there, and the temp
// directory is in every workspace's plan: with 300,000 files under
// it, the first command in each new workspace had not started after 48 seconds,
// for a rewrite that changed nothing.
//
// A target whose own DACL is right needs no write, because Windows updates the
// files below first and the target itself last, and applyWindowsACLPathGroups does
// the same with what Windows leaves out. An apply that was killed part way leaves
// the target without its entry, so the next one starts over.
func applyMissingWindowsACLs(plan WindowsACLPlan) error {
	groups := groupWindowsACLPlanByPath(plan)
	for i := range groups {
		groups[i].SkipUnchanged = true
	}
	_, err := applyWindowsACLPathGroups(groups)
	return err
}

// windowsACLsApplied reports whether applyMissingWindowsACLs has nothing to write.
func windowsACLsApplied(plan WindowsACLPlan) bool {
	for _, group := range groupWindowsACLPlanByPath(plan) {
		if !windowsACLGroupSettled(group) {
			return false
		}
	}
	return true
}

// windowsACLGroupSettled reports whether there is nothing to write for the group. The
// entries that only keep a folder in place may be missing where the user cannot add them:
// an earlier version left them out when the account that did the setup deletes through the
// folder above. While a command runs the holder keeps these folders in place too.
func windowsACLGroupSettled(group windowsACLPathGroup) bool {
	if windowsACLGroupApplied(group) {
		return true
	}
	all := len(group.Entries)
	group.Entries = windowsACLEntriesWithoutDelete(group.Entries)
	if len(group.Entries) == all || len(group.Entries) > 0 && !windowsACLGroupApplied(group) {
		return false
	}
	handle, _, err := openWindowsACLObject(group.Path, windows.READ_CONTROL|windows.WRITE_DAC, len(group.Entries) == 0)
	if err == nil {
		windows.CloseHandle(handle)
	}
	return errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

// windowsACLGroupApplied reports whether the target holds every entry of the group. It
// asks only for the right to read the list: after a setup made as administrator the
// folder can belong to somebody else, and then the user may not change it.
func windowsACLGroupApplied(group windowsACLPathGroup) bool {
	mayBeLink := len(windowsACLEntriesWithoutDelete(group.Entries)) == 0
	handle, isDir, err := openWindowsACLObject(group.Path, windows.READ_CONTROL, mayBeLink)
	if err != nil {
		return errors.Is(err, os.ErrNotExist) && !group.Materialize && !windowsACLGroupRequiresExistingTarget(group)
	}
	defer windows.CloseHandle(handle)
	if err := verifyWindowsACLHandleUnderAnchor(handle, group.Anchor, group.Path); err != nil {
		return mayBeLink && errors.As(err, &windowsACLContainmentError{})
	}
	_, oldDACL, nextDACL, err := nextWindowsDACL(handle, isDir, group)
	return err == nil && sameWindowsDACL(oldDACL, nextDACL)
}

// windowsProtectedPathEntries returns the entries of a plan that refuse something. An
// entry is only applied to a path that is there. A folder like .zero or .git/hooks can
// be made after the setup, and git replaces .git/config with a new file each time it
// changes it, so these are looked at before every command.
func windowsProtectedPathEntries(plan WindowsACLPlan) WindowsACLPlan {
	var out WindowsACLPlan
	for _, entry := range plan.Entries {
		if entry.Action == WindowsACLDenyWrite || entry.Action == WindowsACLDenyDelete {
			out.Entries = append(out.Entries, entry)
		}
	}
	return out
}

// windowsDeleteInsideEntries returns the entries that make those of the protected files
// count where the user has full control. There the user may delete everything in a folder
// through the folder (FILE_DELETE_CHILD), and Windows does not ask the restricting
// identities of the token about that right. Without it Windows asks for the right to
// delete the file itself. The user has that too, or gets it here. A command does not have
// it for a protected file.
//
// They depend on what is there and on who asks, so they are not part of the plan that is
// recorded as done.
func windowsDeleteInsideEntries(plan WindowsACLPlan) ([]WindowsACLEntry, error) {
	type need struct {
		folder string
		// In a git directory only what is directly in it needs this, and it can hold very
		// many files.
		onlyHere bool
		WindowsACLEntry
	}
	var needs []need
	for _, entry := range plan.Entries {
		if entry.Action == WindowsACLDenyWrite {
			needs = append(needs, need{entry.Path, false, entry})
		}
	}
	for _, entry := range plan.Entries {
		if (entry.Action == WindowsACLDenyWrite || entry.Action == WindowsACLDenyDelete) && windowsGitDirAbove(entry.Path) != "" {
			needs = append(needs, need{filepath.Dir(entry.Path), true, entry})
		}
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	var out []WindowsACLEntry
	seen := map[string]bool{}
	for _, entry := range needs {
		key := windowsCapabilityPathKey(entry.folder)
		if seen[key] {
			continue
		}
		seen[key] = true
		dacl, has, err := windowsFolderToDeleteIn(entry.folder)
		if err != nil {
			return nil, err
		}
		if !has {
			continue
		}
		out = append(out, WindowsACLEntry{
			Action: WindowsACLDenyDeleteInside, Path: entry.folder, Capability: user.User.Sid.String(), NoInherit: entry.onlyHere, Anchor: entry.Anchor,
		})
		if !windowsPassesOnDeleteToUser(dacl, user.User.Sid) {
			out = append(out, WindowsACLEntry{Action: WindowsACLAllowDelete, Path: entry.folder, Capability: user.User.Sid.String(), Anchor: entry.Anchor})
		}
		// Set up by a version that relied on the user's right. The project can be in the
		// workspace of other commands as well, and those lose it too.
		for _, writer := range windowsWriters(dacl) {
			if !windowsPassesOnDelete(dacl, writer) && !windowsRefusesWrites(dacl, writer) {
				out = append(out, WindowsACLEntry{Action: WindowsACLAllowWrite, Path: entry.folder, Capability: writer, Anchor: entry.Anchor})
			}
		}
	}
	return out, nil
}

// windowsFolderToDeleteIn returns the list of a folder in which the user may delete
// everything through the folder, and whether path is one.
func windowsFolderToDeleteIn(path string) (*windows.ACL, bool, error) {
	handle, isDir, err := openWindowsACLObject(path, uint32(windows.READ_CONTROL|windowsFileDeleteChild), false)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.As(err, &windowsACLLinkError{}) {
		// There is no such folder, or the user does not have the right in it. A link is
		// refused where its own entry is applied.
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer windows.CloseHandle(handle)
	dacl, err := windowsHandleDACL(handle)
	if err != nil {
		return nil, false, fmt.Errorf("read windows ACL for %s: %w", path, err)
	}
	return dacl, isDir, nil
}

// protectWindowsPaths applies what is missing of plan, and then the entries that make
// those of the protected files count.
func protectWindowsPaths(plan WindowsACLPlan) error {
	if err := applyMissingWindowsACLs(plan); err != nil {
		return err
	}
	inside, err := windowsDeleteInsideEntries(plan)
	if err != nil {
		return err
	}
	return applyMissingWindowsACLs(WindowsACLPlan{Entries: inside})
}

// applyWindowsSetupPlan does the same for a setup, which writes every entry of plan and
// takes all of it back if something fails.
func applyWindowsSetupPlan(plan WindowsACLPlan, stamp *windowsACLStampRequest) (func() error, error) {
	undoPlan, err := applyWindowsACLPlanWithStamp(plan, stamp)
	if err != nil {
		return nil, err
	}
	inside, err := windowsDeleteInsideEntries(plan)
	if err == nil {
		var undoInside func() error
		if undoInside, err = applyWindowsACLPlan(WindowsACLPlan{Entries: inside}); err == nil {
			return func() error { return errors.Join(undoInside(), undoPlan()) }, nil
		}
	}
	if undoErr := undoPlan(); undoErr != nil {
		return nil, fmt.Errorf("%w; rollback failed: %v", err, undoErr)
	}
	return nil, err
}

// windowsPathsProtected reports whether protectWindowsPaths has nothing to do.
func windowsPathsProtected(plan WindowsACLPlan) (bool, error) {
	inside, err := windowsDeleteInsideEntries(plan)
	return err == nil && len(inside) == 0 && windowsACLsApplied(plan), err
}

func windowsHandleDACL(handle windows.Handle) (*windows.ACL, error) {
	descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return nil, err
	}
	dacl, _, err := descriptor.DACL()
	return dacl, err
}

// windowsPassesOnDelete reports whether everything new in a folder with this list may be
// deleted by capability.
func windowsPassesOnDelete(dacl *windows.ACL, capability string) bool {
	return slices.ContainsFunc(windowsACEs(dacl), func(ace *windows.ACCESS_ALLOWED_ACE) bool {
		const everything = windows.CONTAINER_INHERIT_ACE | windows.OBJECT_INHERIT_ACE
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Mask&windows.DELETE == 0 ||
			ace.Header.AceFlags&(everything|windows.NO_PROPAGATE_INHERIT_ACE) != everything {
			return false
		}
		sid, ok := windowsAceSID(ace)
		return ok && sid.String() == capability
	})
}

// windowsPassesOnDeleteToUser reports whether the user may delete what is made in a folder
// with this list by the right to that file or folder itself.
func windowsPassesOnDeleteToUser(dacl *windows.ACL, user *windows.SID) bool {
	const everything = windows.CONTAINER_INHERIT_ACE | windows.OBJECT_INHERIT_ACE
	return windowsAllowsUser(dacl, user, windows.DELETE, func(flags uint8) bool {
		return flags&(everything|windows.NO_PROPAGATE_INHERIT_ACE) == everything
	})
}

// windowsUserMayDelete reports whether the user may delete a file or folder with this list
// by the right to it, and not only through the folder above.
func windowsUserMayDelete(dacl *windows.ACL, user *windows.SID) bool {
	return windowsAllowsUser(dacl, user, windows.DELETE, func(flags uint8) bool { return flags&windows.INHERIT_ONLY_ACE == 0 })
}

// windowsAllowsUser reports whether an entry of dacl allows right to the user, and none
// that Windows reads before refuses it to them.
func windowsAllowsUser(dacl *windows.ACL, user *windows.SID, right windows.ACCESS_MASK, counts func(flags uint8) bool) bool {
	for _, ace := range windowsACEs(dacl) {
		sid, ok := windowsAceSID(ace)
		if !ok || !counts(ace.Header.AceFlags) {
			continue
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			if ace.Mask&right == right && ace.Header.AceFlags&windows.NO_PROPAGATE_INHERIT_ACE == 0 && windowsRefusalCounts(sid) {
				return false
			}
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			// Administrators count only in a setup that was started as administrator. The
			// programs of the user do not have what this group is allowed.
			if ace.Mask&(right|windows.GENERIC_ALL) != 0 && !sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) && windowsUserIsIn(sid) {
				return true
			}
		}
	}
	return dacl == nil
}

// windowsUserIsIn reports whether sid is the user or a group of the user that is active in
// this process. It is replaced in a test.
var windowsUserIsIn = func(sid *windows.SID) bool {
	member, err := windows.Token(0).IsMember(sid)
	return err == nil && member
}

// windowsRefusalCounts reports whether an entry that refuses something to sid also refuses
// it to the user. A program that does not run as administrator has that group only for this.
func windowsRefusalCounts(sid *windows.SID) bool {
	if windowsUserIsIn(sid) {
		return true
	}
	groups, err := windows.GetCurrentProcessToken().GetTokenGroups()
	if err != nil {
		return false
	}
	defer runtime.KeepAlive(groups)
	return slices.ContainsFunc(groups.AllGroups(), func(group windows.SIDAndAttributes) bool {
		return group.Attributes&windows.SE_GROUP_USE_FOR_DENY_ONLY != 0 && group.Sid.Equals(sid)
	})
}

// windowsWriters returns the identities made by Zero that an entry of dacl lets write but
// not delete. Such an identity looks like an account that Windows cannot find now, so only
// the rights that Zero gave until 0.15.1 count.
func windowsWriters(dacl *windows.ACL) []string {
	const rights, inheritance = windows.FILE_GENERIC_READ | windows.FILE_GENERIC_WRITE | windows.FILE_GENERIC_EXECUTE, windows.CONTAINER_INHERIT_ACE | windows.OBJECT_INHERIT_ACE
	var out []string
	for _, ace := range windowsACEs(dacl) {
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Mask != rights || ace.Header.AceFlags&^windows.INHERITED_ACE != inheritance {
			continue
		}
		if sid, ok := windowsAceSID(ace); ok && !slices.Contains(out, sid.String()) &&
			strings.HasPrefix(sid.String(), "S-1-5-21-") && windowsMayBeInCommandToken(sid) {
			out = append(out, sid.String())
		}
	}
	return out
}

// windowsRefusesWrites reports whether an entry of dacl refuses writes to capability. One
// more that allows them could come before it.
func windowsRefusesWrites(dacl *windows.ACL, capability string) bool {
	return slices.ContainsFunc(windowsACEs(dacl), func(ace *windows.ACCESS_ALLOWED_ACE) bool {
		sid, ok := windowsAceSID(ace)
		return ok && ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE && ace.Mask&windows.FILE_WRITE_DATA != 0 && sid.String() == capability
	})
}

func windowsACEs(dacl *windows.ACL) []*windows.ACCESS_ALLOWED_ACE {
	if dacl == nil {
		return nil
	}
	aces := make([]*windows.ACCESS_ALLOWED_ACE, 0, dacl.AceCount)
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(dacl, i, &ace) == nil {
			aces = append(aces, ace)
		}
	}
	return aces
}

// writeWindowsACLGroup is replaced in a test that stops a setup part way.
var writeWindowsACLGroup = applyWindowsACLPathGroup

// applyWindowsACLPathGroups writes what is below a folder before the folder itself, so
// that the entries of a folder say that everything below it is done. Until they are there
// a command can add more, so it looks once more afterwards.
func applyWindowsACLPathGroups(groups []windowsACLPathGroup) (func() error, error) {
	snapshots := make([]windowsACLSnapshot, 0, len(groups))
	write := func(group windowsACLPathGroup) (bool, error) {
		snapshot, applied, err := writeWindowsACLGroup(group)
		if applied {
			snapshots = append(snapshots, snapshot)
		}
		return applied, err
	}
	writeBelow := func(group windowsACLPathGroup, before bool) error {
		below, err := windowsGroupsBelow(group, before)
		for i := 0; i < len(below) && err == nil; i++ {
			_, err = write(below[i])
			onlyForUser := !slices.ContainsFunc(below[i].Entries, func(entry WindowsACLEntry) bool { return entry.Action != WindowsACLAllowDelete })
			if onlyForUser && errors.Is(err, windows.ERROR_ACCESS_DENIED) {
				// The user may not change this file, and no command gets a right to it.
				err = nil
			}
		}
		return err
	}
	for _, group := range groups {
		if group.SkipUnchanged && windowsACLGroupSettled(group) {
			continue
		}
		applied, err := false, writeBelow(group, true)
		if err == nil {
			applied, err = write(group)
		}
		if err == nil && applied {
			err = writeBelow(group, false)
		}
		if err != nil {
			rollbackErr := rollbackWindowsACLSnapshots(snapshots)
			if rollbackErr != nil {
				return nil, fmt.Errorf("%w; rollback failed: %v", err, rollbackErr)
			}
			return nil, err
		}
	}
	return func() error {
		return rollbackWindowsACLSnapshots(snapshots)
	}, nil
}

func groupWindowsACLPlanByPath(plan WindowsACLPlan) []windowsACLPathGroup {
	byPath := map[string]*windowsACLPathGroup{}
	for _, entry := range dedupeWindowsACLEntries(plan.Entries) {
		key := windowsCapabilityPathKey(entry.Path)
		if key == "" {
			continue
		}
		group := byPath[key]
		if group == nil {
			group = &windowsACLPathGroup{Path: strings.TrimSpace(entry.Path)}
			byPath[key] = group
		}
		group.Entries = append(group.Entries, entry)
		group.Materialize = group.Materialize || entry.Materialize
		// One path is derived from at most one root, so the first anchor seen is
		// the anchor. Taking it rather than overwriting keeps a later
		// operator-named duplicate of the same path from clearing it.
		if group.Anchor == "" {
			group.Anchor = entry.Anchor
		}
	}
	out := make([]windowsACLPathGroup, 0, len(byPath))
	for _, group := range byPath {
		out = append(out, *group)
	}
	sort.Slice(out, func(i, j int) bool {
		return windowsCapabilityPathKey(out[i].Path) < windowsCapabilityPathKey(out[j].Path)
	})
	return out
}

// windowsGroupsBelow returns what else has to be written so that the entries of group hold
// for everything in its folder. Files and folders there take them over, but Windows reads
// their own entries first. A command can make a hook with such a list before the hooks are
// protected, and copying permissions leaves entries of the user on every folder.
//
// With before set the group is not written yet. Then what a file or folder takes over from
// the folder above does not count, because the group changes that.
func windowsGroupsBelow(group windowsACLPathGroup, before bool) ([]windowsACLPathGroup, error) {
	passedOn := slices.DeleteFunc(slices.Clone(group.Entries), func(entry WindowsACLEntry) bool {
		return entry.NoInherit || entry.Action != WindowsACLDenyWrite && entry.Action != WindowsACLDenyDeleteInside
	})
	takes := func(entries []WindowsACLEntry) bool {
		return slices.ContainsFunc(entries, func(entry WindowsACLEntry) bool { return entry.Action == WindowsACLDenyDeleteInside })
	}
	takenAbove := takes(group.Entries)
	// In a git directory the user loses the right only in the folder itself.
	onlyHere := takenAbove && !takes(passedOn)
	if len(passedOn) == 0 && !onlyHere {
		return nil, nil
	}
	deletes, err := windowsUserDeletesInside(group.Path)
	if errors.Is(err, os.ErrNotExist) || errors.As(err, &windowsACLLinkError{}) {
		// Nothing is below, or it is refused when the group is written.
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	deletes = deletes && !takenAbove
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	// Otherwise only the list of the folder itself is written.
	passesOn := slices.ContainsFunc(group.Entries, func(entry WindowsACLEntry) bool { return !entry.NoInherit })
	// A command can put a link in place of something below, also where the group itself has
	// no anchor because the user named the folder.
	anchor := cmp.Or(group.Anchor, group.Path)
	var out []windowsACLPathGroup
	// The last folder in which the user loses the right by an entry of its own.
	closed := ""
	look := func(path string) error {
		handle, isDir, err := openWindowsACLObject(path, windows.READ_CONTROL, false)
		if err != nil {
			return err
		}
		descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		_ = windows.CloseHandle(handle)
		if err != nil {
			return fmt.Errorf("read windows ACL for %s: %w", path, err)
		}
		dacl, _, err := descriptor.DACL()
		if err != nil {
			return fmt.Errorf("read windows ACL for %s: %w", path, err)
		}
		control, _, err := descriptor.Control()
		if err != nil {
			return fmt.Errorf("read windows ACL for %s: %w", path, err)
		}
		takesOver := before && passesOn && dacl != nil && control&windows.SE_DACL_PROTECTED == 0
		stays := func(flags uint8) bool { return !takesOver || flags&windows.INHERITED_ACE == 0 }
		counts := func(flags uint8) bool { return flags&windows.INHERIT_ONLY_ACE == 0 && stays(flags) }
		// What is made in a folder later gets its entries in the same order.
		forFolders := func(flags uint8) bool { return isDir && flags&windows.CONTAINER_INHERIT_ACE != 0 && stays(flags) }
		forFiles := func(flags uint8) bool { return isDir && flags&windows.OBJECT_INHERIT_ACE != 0 && stays(flags) }
		mayWrite := func(capability string) bool {
			return windowsCommandMayWrite(dacl, capability, counts) || windowsCommandMayWrite(dacl, capability, forFolders) || windowsCommandMayWrite(dacl, capability, forFiles)
		}
		takenAway := takenAbove || closed != "" && strings.HasPrefix(path, closed+string(filepath.Separator))
		below := windowsACLPathGroup{Path: path, Anchor: anchor}
		for _, entry := range passedOn {
			if entry.Action == WindowsACLDenyWrite && mayWrite(entry.Capability) {
				entry.Path, entry.Anchor = path, anchor
				below.Entries = append(below.Entries, entry)
			}
		}
		lost := takenAway && !takesOver && !windowsUserMayDelete(dacl, user.User.Sid)
		if isDir && !deletes && !onlyHere {
			more, err := windowsUserDeletesInside(path)
			if err != nil {
				return err
			}
			if more && (!takesOver || windowsAllowsUser(dacl, user.User.Sid, windowsFileDeleteChild, counts)) ||
				windowsAllowsUser(dacl, user.User.Sid, windowsFileDeleteChild, forFolders) {
				// The user may not do it in the folder above, so this is by an entry of its own.
				below.Entries = append(below.Entries, WindowsACLEntry{
					Action: WindowsACLDenyDeleteInside, Path: path, Capability: user.User.Sid.String(), Anchor: anchor,
				})
				lost = lost || (!takenAway || !takesOver) && !windowsPassesOnDeleteToUser(dacl, user.User.Sid)
				if !takenAway {
					closed = path
				}
			}
		}
		if lost {
			below.Entries = append(below.Entries, WindowsACLEntry{
				Action: WindowsACLAllowDelete, Path: path, Capability: user.User.Sid.String(), NoInherit: onlyHere, Anchor: anchor,
			})
		}
		if len(below.Entries) > 0 {
			out = append(out, below)
		}
		return nil
	}
	protects := slices.ContainsFunc(passedOn, func(entry WindowsACLEntry) bool { return entry.Action == WindowsACLDenyWrite })
	err = filepath.WalkDir(group.Path, func(path string, found os.DirEntry, err error) error {
		if err == nil && path != group.Path {
			err = look(path)
			if err == nil && onlyHere && found.IsDir() {
				return filepath.SkipDir
			}
		}
		// What a link points to is not protected, and a file can be gone by now.
		if errors.Is(err, os.ErrNotExist) || errors.As(err, &windowsACLLinkError{}) {
			return nil
		}
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			// A command has no right that the user does not have.
			if !protects || !windowsUserMayWrite(path) {
				return nil
			}
			return fmt.Errorf("%w. Zero may not see who else can change this file, and it is in a folder that commands must not change. Take the ownership of it or remove it", err)
		}
		return err
	})
	// If Zero is stopped here, the next command finds what is missing by the folder above.
	slices.Reverse(out)
	return out, err
}

// windowsUserMayWrite reports whether the user has one of the rights that are needed to
// change a file or folder. The one to delete it can still come from the folder above here.
// CreateFile also asks for SYNCHRONIZE, which a file can refuse and a command does not need.
func windowsUserMayWrite(path string) bool {
	name, err := windows.NewNTUnicodeString(`\??\` + path)
	if err != nil {
		return true
	}
	attributes := windows.OBJECT_ATTRIBUTES{ObjectName: name, Attributes: windows.OBJ_CASE_INSENSITIVE}
	attributes.Length = uint32(unsafe.Sizeof(attributes))
	for _, right := range []uint32{windows.FILE_WRITE_DATA, windows.FILE_APPEND_DATA, windows.WRITE_DAC, windows.WRITE_OWNER} {
		var handle windows.Handle
		var status windows.IO_STATUS_BLOCK
		err := windows.NtCreateFile(&handle, right, &attributes, &status, nil, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			windows.FILE_OPEN, windows.FILE_OPEN_REPARSE_POINT|windows.FILE_OPEN_FOR_BACKUP_INTENT, 0, 0)
		switch err {
		case windows.STATUS_ACCESS_DENIED:
			continue
		case windows.STATUS_DELETE_PENDING, windows.STATUS_OBJECT_NAME_NOT_FOUND, windows.STATUS_OBJECT_PATH_NOT_FOUND:
			return false
		case nil:
			_ = windows.CloseHandle(handle)
		}
		return true
	}
	return false
}

// windowsUserDeletesInside reports whether the user may delete everything in a folder.
func windowsUserDeletesInside(folder string) (bool, error) {
	handle, isDir, err := openWindowsACLObject(folder, uint32(windowsFileDeleteChild), false)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return isDir, windows.CloseHandle(handle)
}

// windowsCommandMayWrite reports whether a command with this capability can change a file
// or folder with this list, its permissions included. Unlike windowsDenyWriteCounts it also
// counts an entry from the folder above that refuses it.
func windowsCommandMayWrite(dacl *windows.ACL, capability string, counts func(flags uint8) bool) bool {
	_, everything, err := windowsACLAccess(WindowsACLDenyWrite)
	if err != nil || dacl == nil {
		return true
	}
	for _, ace := range windowsACEs(dacl) {
		if !counts(ace.Header.AceFlags) ||
			ace.Mask&(windows.GENERIC_ALL|windows.GENERIC_WRITE) == 0 && !windowsHasWriteDenyBits(ace.Mask) {
			continue
		}
		sid, ok := windowsAceSID(ace)
		if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			if ok && ace.Mask&everything == everything && ace.Header.AceFlags&windows.NO_PROPAGATE_INHERIT_ACE == 0 && sid.String() == capability {
				return false
			}
		} else if !ok || windowsMayBeInCommandToken(sid) {
			return true
		}
	}
	return false
}

func applyWindowsACLPathGroup(group windowsACLPathGroup) (windowsACLSnapshot, bool, error) {
	path := strings.TrimSpace(group.Path)
	if path == "" || len(group.Entries) == 0 {
		return windowsACLSnapshot{}, false, nil
	}
	// Open ONE no-follow handle to the target and drive every ACL operation
	// (read + write) through it, so the read and the write hit the same kernel
	// object. The previous pathname-based Stat/GetNamedSecurityInfo/
	// SetNamedSecurityInfo each re-resolved the path independently, so during
	// elevated setup a lower-privileged local user could swap the target for a
	// symlink/junction between operations and redirect the ACL change onto a
	// system object it never validated (issue #728, a TOCTOU privilege boundary).
	// THE INTERVAL IS HERE, BEFORE THIS OPEN. The snapshot read its object through
	// its own handle and closed it; a handle already open cannot be renamed out
	// from under itself, so the only place a substitution can land is between that
	// close and this open. The hook exists so a test can put it exactly there.
	if windowsACLStampIdentitySwapHook != nil && group.Stamp != nil {
		windowsACLStampIdentitySwapHook(path)
	}
	materialized := false
	// A link that is only kept in place gets the entry itself. Nothing follows it.
	mayBeLink := len(windowsACLEntriesWithoutDelete(group.Entries)) == 0
	handle, isDir, err := openWindowsACLObject(path, windows.READ_CONTROL|windows.WRITE_DAC, mayBeLink)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return windowsACLSnapshot{}, false, err
		}
		if !group.Materialize {
			if windowsACLGroupRequiresExistingTarget(group) {
				return windowsACLSnapshot{}, false, fmt.Errorf("windows ACL target does not exist: %s", path)
			}
			return windowsACLSnapshot{}, false, nil
		}
		// Before creating anything: os.MkdirAll walks a pathname and follows every
		// reparse point on it, so a junction on the derived tail would have this
		// elevated setup create the directory outside the write root and only the
		// containment check below would notice, after the fact.
		if err := verifyWindowsACLPathUnderAnchor(group.Anchor, path); err != nil {
			return windowsACLSnapshot{}, false, err
		}
		if err := os.MkdirAll(path, 0o700); err != nil {
			return windowsACLSnapshot{}, false, fmt.Errorf("materialize windows ACL target %s: %w", path, err)
		}
		materialized = true
		handle, isDir, err = openWindowsACLTarget(path)
		if err != nil {
			_ = os.RemoveAll(path)
			return windowsACLSnapshot{}, false, fmt.Errorf("open materialized windows ACL target %s: %w", path, err)
		}
	}
	// From here the handle is open; every early return must close it first (and
	// remove a freshly materialized target) so a failure leaks neither.
	fail := func(err error) (windowsACLSnapshot, bool, error) {
		_ = windows.CloseHandle(handle)
		if materialized {
			_ = os.RemoveAll(path)
		}
		return windowsACLSnapshot{}, false, err
	}
	// THE OBJECT HAS TO BE WHERE THE PLAN SAID IT WOULD BE. The open above
	// refuses a reparse point at the final component and resolves every one
	// above it, which is right for a path the operator named and not enough for
	// one this package derived from a write root: a junction on the derived tail
	// redirects the handle out of the sandbox with nothing about the final
	// object looking wrong.
	if err := verifyWindowsACLHandleUnderAnchor(handle, group.Anchor, path); err != nil {
		if elsewhere := (windowsACLContainmentError{}); mayBeLink && errors.As(err, &elsewhere) {
			// There is a link above. It is kept in place itself, and the folder behind it
			// is outside this write root.
			_ = windows.CloseHandle(handle)
			return windowsACLSnapshot{}, false, nil
		}
		return fail(err)
	}
	descriptor, oldDACL, nextDACL, err := nextWindowsDACL(handle, isDir, group)
	if err != nil {
		return fail(err)
	}
	// BEFORE THE FIRST MUTATION, NOT BEFORE THE STAMP. Checking later would leave
	// the ACL already applied to the wrong object, which is the change that
	// matters most.
	//
	// Fails CLOSED. An unestablished identity refuses rather than passing, because
	// "we could not tell" is exactly the case this exists for; treating it as
	// permission would make the guard a no-op precisely when it is needed.
	if group.Stamp != nil {
		if err := verifyStampRootIdentity(handle, path, group.Stamp); err != nil {
			return fail(err)
		}
	}
	information := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION)
	if oldDACL == nil {
		// Without a list nothing came from the folder above. Now its entries would, also
		// for the private files in this folder.
		information |= windows.PROTECTED_DACL_SECURITY_INFORMATION
	}
	// A setup also repairs what is in the folder, a command only adds what is missing.
	onlyHere := group.SkipUnchanged || !slices.ContainsFunc(group.Entries, func(entry WindowsACLEntry) bool { return !entry.NoInherit })
	if onlyHere && windowsPassesOnTheSame(oldDACL, nextDACL) && windowsAllowsAll(oldDACL, group.Entries) {
		err = setWindowsDACLOnlyHere(handle, descriptor, nextDACL)
	} else {
		err = windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, information, nil, nil, nextDACL, nil)
	}
	if err != nil {
		return fail(fmt.Errorf("apply windows ACL for %s: %w", path, err))
	}
	// The apply is committed; the retained descriptor is the rollback baseline.
	// The handle has served its purpose (read+write bound to one object) and is
	// closed now — rollback re-opens no-follow rather than holding a handle for
	// the whole sandbox lifetime, since one caller discards the rollback closure.
	// BEFORE THE HANDLE CLOSES, and only for the target the stamp names. This is
	// the whole point: the ACE and the stamp land on one kernel object with no
	// pathname resolution in between.
	if group.Stamp != nil {
		if windowsACLStampSwapHook != nil {
			windowsACLStampSwapHook(path)
		}
		if err := writeRidingStamp(handle, path, group.Stamp.PlanHash); err != nil {
			// THE ACE AND ITS STAMP ARE ONE TRANSACTION.
			//
			// The write above has already committed, and this function
			// returns no rollback closure on its error paths, so the caller has
			// nothing to compensate with. Without this restore a failed setup
			// reports failure while leaving the capability grant on a pre-existing
			// runtime root: the tree stays writable by the restricted token and
			// nothing on disk records that it should not be.
			if restoreErr := restoreWindowsACLThroughHandle(handle, descriptor); restoreErr != nil {
				return fail(fmt.Errorf("stamp windows ACL target %s: %w (the committed ACL could not be restored either: %v)", path, err, restoreErr))
			}
			return fail(fmt.Errorf("stamp windows ACL target %s: %w", path, err))
		}
	}
	// Captured while the handle is still open, because this is the last moment
	// the object and the name are known to be the same thing.
	identity := windowsIdentityFromHandle(handle)
	_ = windows.CloseHandle(handle)
	return windowsACLSnapshot{Path: path, Anchor: group.Anchor, Descriptor: descriptor, Materialized: materialized, MayBeLink: mayBeLink, Identity: identity}, true, nil
}

// windowsPassesOnTheSame reports whether the files and folders below get the same entries
// from both lists.
func windowsPassesOnTheSame(before, after *windows.ACL) bool {
	if before == nil || after == nil {
		return false
	}
	passedOn := func(dacl *windows.ACL) []*windows.ACCESS_ALLOWED_ACE {
		return slices.DeleteFunc(windowsACEs(dacl), func(ace *windows.ACCESS_ALLOWED_ACE) bool {
			return ace.Header.AceFlags&(windows.CONTAINER_INHERIT_ACE|windows.OBJECT_INHERIT_ACE) == 0
		})
	}
	return slices.EqualFunc(passedOn(before), passedOn(after), sameWindowsACE)
}

// windowsAllowsAll reports whether each write root of the entries is allowed something in
// this list. If not, the list may not be from here: a folder that was moved keeps the
// entries of the folder it was in. Writing it with SetSecurityInfo replaces them. The user
// can have their rights through a group, so an entry for the user says nothing about that.
func windowsAllowsAll(dacl *windows.ACL, entries []WindowsACLEntry) bool {
	allowed := map[string]bool{}
	for _, ace := range windowsACEs(dacl) {
		if sid, ok := windowsAceSID(ace); ok && ace.Header.AceType == windows.ACCESS_ALLOWED_ACE_TYPE {
			allowed[sid.String()] = true
		}
	}
	return !slices.ContainsFunc(entries, func(entry WindowsACLEntry) bool {
		return entry.Action != WindowsACLDenyDeleteInside && entry.Action != WindowsACLAllowDelete && !allowed[entry.Capability]
	})
}

// setWindowsDACLOnlyHere writes the list of one folder. windows.SetSecurityInfo would go
// through everything below it as well, which takes long in a large .git folder.
func setWindowsDACLOnlyHere(handle windows.Handle, before *windows.SECURITY_DESCRIPTOR, dacl *windows.ACL) error {
	descriptor, err := windows.NewSecurityDescriptor()
	if err != nil {
		return err
	}
	if err := descriptor.SetDACL(dacl, true, false); err != nil {
		return err
	}
	control, _, err := before.Control()
	if err != nil {
		return err
	}
	keep := control & (windows.SE_DACL_PROTECTED | windows.SE_DACL_AUTO_INHERITED)
	if keep&windows.SE_DACL_AUTO_INHERITED != 0 {
		// Windows keeps the one only together with the other.
		keep |= windows.SE_DACL_AUTO_INHERIT_REQ
	}
	const all = windows.SE_DACL_PROTECTED | windows.SE_DACL_AUTO_INHERITED | windows.SE_DACL_AUTO_INHERIT_REQ
	if err := descriptor.SetControl(all, keep); err != nil {
		return err
	}
	return windows.SetKernelObjectSecurity(handle, windows.DACL_SECURITY_INFORMATION, descriptor)
}

// nextWindowsDACL returns the list of an open target as it is and with the entries of
// the group.
func nextWindowsDACL(handle windows.Handle, isDir bool, group windowsACLPathGroup) (*windows.SECURITY_DESCRIPTOR, *windows.ACL, *windows.ACL, error) {
	path := group.Path
	descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read windows ACL for %s: %w", path, err)
	}
	oldDACL, _, err := descriptor.DACL()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read windows DACL for %s: %w", path, err)
	}
	// The entries name each identity only by its address. Nothing else would keep it in
	// memory until the list is made.
	var pinner runtime.Pinner
	defer pinner.Unpin()
	knownDACL := oldDACL
	if knownDACL == nil {
		// Without a list everyone may do everything. A new list with only our
		// entries would lock out everybody else.
		if knownDACL, err = windowsMissingDACL(isDir); err != nil {
			return nil, nil, nil, fmt.Errorf("build windows ACL for %s: %w", path, err)
		}
	}
	nextDACL, accessEntries, err := prepareWindowsACLPathGroupEntries(group.Entries, isDir, knownDACL, &pinner)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(accessEntries) > 0 {
		if nextDACL, err = windows.ACLFromEntries(accessEntries, nextDACL); err != nil {
			return nil, nil, nil, fmt.Errorf("build windows ACL for %s: %w", path, err)
		}
	}
	return descriptor, oldDACL, nextDACL, nil
}

// windowsUserDeletesThroughFolder reports whether the list of a folder gives the user
// the right to delete everything in it and in the folders below (FILE_DELETE_CHILD).
// Deleting and renaming works there without our entries for it. They are left out where
// the list would be written only for them: for a temp directory with 300,000 files that
// takes a minute.
func windowsUserDeletesThroughFolder(dacl *windows.ACL) bool {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || dacl == nil {
		return false
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return false
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 || ace.Mask&windowsFileDeleteChild == 0 {
			continue
		}
		if sid, ok := windowsAceSID(ace); !ok || !sid.Equals(user.User.Sid) {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return false
		}
		if ace.Header.AceFlags&(windows.CONTAINER_INHERIT_ACE|windows.NO_PROPAGATE_INHERIT_ACE) == windows.CONTAINER_INHERIT_ACE {
			return true
		}
	}
	return false
}

// windowsHasExplicitGrant reports whether dacl has an entry of its own, not one from the
// folder above, that allows sid something.
func windowsHasExplicitGrant(dacl *windows.ACL, sid *windows.SID) bool {
	if dacl == nil {
		return false
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return false
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags&windows.INHERITED_ACE != 0 {
			continue
		}
		if granted, ok := windowsAceSID(ace); ok && granted.Equals(sid) {
			return true
		}
	}
	return false
}

func windowsACLEntriesWithoutDelete(entries []WindowsACLEntry) []WindowsACLEntry {
	out := make([]WindowsACLEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.Action != WindowsACLDenyDelete {
			out = append(out, entry)
		}
	}
	return out
}

// windowsMissingDACL is the list that says what a missing one means: everyone may do
// everything with the folder or file itself. A missing list says nothing about what
// is in a folder, where files are private to who makes them, SYSTEM and
// administrators, so the list must not open them to everyone.
func windowsMissingDACL(isDir bool) (*windows.ACL, error) {
	inside := uint32(windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT)
	grants := []struct {
		sid         windows.WELL_KNOWN_SID_TYPE
		inheritance uint32
	}{
		{windows.WinWorldSid, windows.NO_INHERITANCE},
		{windows.WinCreatorOwnerSid, inside | windows.INHERIT_ONLY},
		{windows.WinLocalSystemSid, inside | windows.INHERIT_ONLY},
		{windows.WinBuiltinAdministratorsSid, inside | windows.INHERIT_ONLY},
	}
	if !isDir {
		grants = grants[:1]
	}
	var pinner runtime.Pinner
	defer pinner.Unpin()
	entries := make([]windows.EXPLICIT_ACCESS, 0, len(grants))
	for _, grant := range grants {
		sid, err := windows.CreateWellKnownSid(grant.sid)
		if err != nil {
			return nil, err
		}
		pinner.Pin(sid)
		entries = append(entries, windows.EXPLICIT_ACCESS{
			AccessPermissions: windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x1ff, // FILE_ALL_ACCESS
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       grant.inheritance,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
				TrusteeValue: windows.TrusteeValueFromSID(sid),
			},
		})
	}
	return windows.ACLFromEntries(entries, nil)
}

// sameWindowsDACL reports whether both lists hold the same entries in the same
// order. It compares entries, not whole buffers: a list may have spare room
// after its last entry. A nil list grants everyone full access, so it is never
// the same as one that has entries.
func sameWindowsDACL(a, b *windows.ACL) bool {
	if a == nil || b == nil || a.AceCount != b.AceCount {
		return false
	}
	for i := uint32(0); i < uint32(a.AceCount); i++ {
		var aceA, aceB *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(a, i, &aceA) != nil || windows.GetAce(b, i, &aceB) != nil || !sameWindowsACE(aceA, aceB) {
			return false
		}
	}
	return true
}

func sameWindowsACE(a, b *windows.ACCESS_ALLOWED_ACE) bool {
	return bytes.Equal(
		unsafe.Slice((*byte)(unsafe.Pointer(a)), a.Header.AceSize),
		unsafe.Slice((*byte)(unsafe.Pointer(b)), b.Header.AceSize),
	)
}

// openWindowsACLTarget opens path for reading and rewriting its DACL without
// following a final-component reparse point (FILE_FLAG_OPEN_REPARSE_POINT), and
// with FILE_FLAG_BACKUP_SEMANTICS so a directory can be opened. It returns the
// handle and whether the target is a directory. A reparse-point target is
// rejected outright: a sandbox setup target that resolves to a symlink/junction
// during elevated setup is the signature of a path-swap attack, and following it
// is exactly the redirection this guard exists to prevent. A missing target is
// surfaced as os.ErrNotExist so the caller's materialize path still fires.
func openWindowsACLTarget(path string) (windows.Handle, bool, error) {
	return openWindowsACLObject(path, windows.READ_CONTROL|windows.WRITE_DAC, false)
}

// openWindowsACLObject is openWindowsACLTarget with the access the caller needs. With
// mayBeLink it opens a link itself instead of refusing it.
func openWindowsACLObject(path string, access uint32, mayBeLink bool) (windows.Handle, bool, error) {
	// A RUNTIME ROOT IS OPENED BY HANDLE, NOT BY NAME.
	//
	// FILE_FLAG_OPEN_REPARSE_POINT below protects only the FINAL component; every
	// ancestor in the pathname is resolved normally. The runtime tail is the one
	// part of the tree Zero creates and therefore the one part an unprivileged
	// local user can predict and pre-empt, and junctions need no privilege, so a
	// swap at an owned ancestor between the last check and this open redirects the
	// elevated capability ACL into a directory of their choosing.
	//
	// Everything else here is the user's own tree, where an ancestor reparse point
	// is ordinary configuration and following it is correct.
	if _, _, owned := windowsSandboxRuntimeOwnedTail(path); owned {
		if access&windows.WRITE_DAC != 0 {
			// The stamp of a setup is written through the same handle.
			access |= windows.FILE_TRAVERSE | windowsFileAddFile
		}
		handle, err := openWindowsRuntimeTailDirectory(path, access)
		if err != nil {
			return 0, false, err
		}
		return handle, true, nil
	}
	utf16Path, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, false, fmt.Errorf("encode windows ACL target %s: %w", path, err)
	}
	handle, err := windows.CreateFile(
		utf16Path,
		access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		// syscall.Errno.Is maps ERROR_FILE_NOT_FOUND/ERROR_PATH_NOT_FOUND to
		// os.ErrNotExist, so the %w keeps the caller's errors.Is check working.
		return 0, false, fmt.Errorf("open windows ACL target %s: %w", path, err)
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		_ = windows.CloseHandle(handle)
		return 0, false, fmt.Errorf("inspect windows ACL target %s: %w", path, err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 && !mayBeLink {
		_ = windows.CloseHandle(handle)
		return 0, false, windowsACLLinkError{Target: path}
	}
	isDir := info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0
	return handle, isDir, nil
}

func windowsACLGroupRequiresExistingTarget(group windowsACLPathGroup) bool {
	for _, entry := range group.Entries {
		if entry.Action == WindowsACLAllowWrite {
			return true
		}
	}
	return false
}

// The caller unpins when it no longer uses the entries.
func prepareWindowsACLPathGroupEntries(entries []WindowsACLEntry, isDir bool, oldDACL *windows.ACL, pinner *runtime.Pinner) (*windows.ACL, []windows.EXPLICIT_ACCESS, error) {
	baseDACL := oldDACL
	var out []windows.EXPLICIT_ACCESS
	deletesThroughFolder := windowsUserDeletesThroughFolder(oldDACL) &&
		!slices.ContainsFunc(entries, func(entry WindowsACLEntry) bool { return entry.Action == WindowsACLDenyDeleteInside })
	for _, entry := range entries {
		sid, err := windows.StringToSid(entry.Capability)
		if err != nil {
			return nil, nil, fmt.Errorf("parse windows capability SID %q: %w", entry.Capability, err)
		}
		if entry.Action == WindowsACLRevokeCapability {
			// Clear all explicit write-deny ACEs for sid from baseDACL while preserving any DenyRead
			if baseDACL != nil {
				filtered, err := windowsFilterDACL(baseDACL, sid)
				if err != nil {
					return nil, nil, err
				}
				baseDACL = filtered
			}
			continue
		}
		if entry.Action == WindowsACLDenyWrite {
			// Replace any pre-existing broader DenyWrite mask (e.g. from
			// builds that included SYNCHRONIZE) with the current narrow
			// mask. We patch the mask in-place within a DACL copy rather
			// than filtering the old ACE and re-adding via ACLFromEntries,
			// because SetEntriesInAcl merges DENY entries for the same
			// SID — which would combine the new DenyWrite with any
			// co-resident DenyRead into a single deny-all ACE.
			if baseDACL != nil && windowsHasExplicitDenyWriteForSID(baseDACL, sid) {
				if windowsDenyWriteCounts(baseDACL, sid) {
					migrated, err := windowsMigrateDenyWriteInDACL(baseDACL, sid, isDir, entry.NoInherit)
					if err != nil {
						return nil, nil, err
					}
					baseDACL = migrated
					continue
				}
				// Added again, the entry goes to the front.
				filtered, err := windowsFilterDACL(baseDACL, sid)
				if err != nil {
					return nil, nil, err
				}
				baseDACL = filtered
			}
		}
		accessMode, permissions, err := windowsACLAccess(entry.Action)
		if err != nil {
			return nil, nil, err
		}
		if entry.Action == WindowsACLAllowWrite && deletesThroughFolder && windowsHasExplicitGrant(oldDACL, sid) {
			permissions &^= windows.DELETE
		}
		inheritance := uint32(0)
		if isDir && !entry.NoInherit {
			inheritance = windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT
			if entry.Action == WindowsACLDenyDeleteInside {
				// The same bit means nothing for a file, but who opens it with all rights
				// would be refused.
				inheritance = windows.SUB_CONTAINERS_ONLY_INHERIT
			}
		}
		if accessMode == windows.DENY_ACCESS && windowsAlreadyRefuses(baseDACL, sid, permissions, inheritance) {
			continue
		}
		pinner.Pin(sid)
		out = append(out, windows.EXPLICIT_ACCESS{
			AccessPermissions: permissions,
			AccessMode:        accessMode,
			Inheritance:       inheritance,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_GROUP,
				TrusteeValue: windows.TrusteeValueFromSID(sid),
			},
		})
	}
	return baseDACL, out, nil
}

// windowsAlreadyRefuses reports whether an entry of dacl refuses permissions to sid before
// anything is allowed. In a list where another entry that refuses something stands after
// one that allows, Windows does not find it and would add it again with each command.
func windowsAlreadyRefuses(dacl *windows.ACL, sid *windows.SID, permissions windows.ACCESS_MASK, inheritance uint32) bool {
	for _, ace := range windowsACEs(dacl) {
		if ace.Header.AceType != windows.ACCESS_DENIED_ACE_TYPE {
			return false
		}
		refused, ok := windowsAceSID(ace)
		if ok && refused.Equals(sid) && ace.Mask&permissions == permissions && uint32(ace.Header.AceFlags)&inheritance == inheritance &&
			ace.Header.AceFlags&(windows.INHERITED_ACE|windows.INHERIT_ONLY_ACE|windows.NO_PROPAGATE_INHERIT_ACE) == 0 {
			return true
		}
	}
	return false
}

type windowsACLHeader struct {
	AclRevision byte
	Sbz1        byte
	AclSize     uint16
	AceCount    uint16
	Sbz2        uint16
}

func windowsFilterDACL(oldDACL *windows.ACL, removeSID *windows.SID) (*windows.ACL, error) {
	if oldDACL == nil || removeSID == nil {
		return oldDACL, nil
	}
	var keepBytes uint32 = uint32(unsafe.Sizeof(windowsACLHeader{}))
	var keepCount uint16 = 0
	for i := uint32(0); i < uint32(oldDACL.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(oldDACL, i, &ace); err != nil {
			return nil, fmt.Errorf("read ACE %d for filter: %w", i, err)
		}
		if ace.Header.AceFlags&windows.INHERITED_ACE == 0 {
			if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE || ace.Header.AceType == windowsAccessDeniedObjectAceType {
				if sid, ok := windowsAceSID(ace); ok && sid.Equals(removeSID) {
					if windowsIsExperimentalWriteDenyMask(ace.Mask) {
						continue
					}
				}
			}
		}
		keepBytes += uint32(ace.Header.AceSize)
		keepCount++
	}

	buf := make([]byte, keepBytes)
	hdr := (*windowsACLHeader)(unsafe.Pointer(&buf[0]))
	oldHdr := (*windowsACLHeader)(unsafe.Pointer(oldDACL))
	*hdr = *oldHdr
	hdr.AclSize = uint16(keepBytes)
	hdr.AceCount = keepCount

	offset := unsafe.Sizeof(windowsACLHeader{})
	for i := uint32(0); i < uint32(oldDACL.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(oldDACL, i, &ace); err != nil {
			return nil, fmt.Errorf("read ACE %d for copy: %w", i, err)
		}
		aceSize := uintptr(ace.Header.AceSize)
		if ace.Header.AceFlags&windows.INHERITED_ACE == 0 {
			if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE || ace.Header.AceType == windowsAccessDeniedObjectAceType {
				if sid, ok := windowsAceSID(ace); ok && sid.Equals(removeSID) {
					if windowsIsExperimentalWriteDenyMask(ace.Mask) {
						continue
					}
					// If this is a combined read/write deny ACE, preserve its DenyRead
					// bits by stripping the write-denial bits rather than dropping the ACE.
					if ace.Mask&windowsReadContentBits != 0 && windowsHasWriteDenyBits(ace.Mask) {
						dest := buf[offset : offset+aceSize]
						srcSlice := unsafe.Slice((*byte)(unsafe.Pointer(ace)), aceSize)
						copy(dest, srcSlice)
						migratedAce := (*windows.ACCESS_ALLOWED_ACE)(unsafe.Pointer(&dest[0]))
						const legacyWriteMask = windows.FILE_GENERIC_WRITE | windows.DELETE | windowsFileDeleteChild | windows.WRITE_DAC | windows.WRITE_OWNER
						migratedAce.Mask &^= legacyWriteMask
						offset += aceSize
						continue
					}
				}
			}
		}
		srcSlice := unsafe.Slice((*byte)(unsafe.Pointer(ace)), aceSize)
		copy(buf[offset:offset+aceSize], srcSlice)
		offset += aceSize
	}

	return (*windows.ACL)(unsafe.Pointer(hdr)), nil
}

// windowsMigrateDenyWriteInDACL copies oldDACL and narrows any explicit
// deny-write ACE for targetSID to the current narrow mask, carrying requested
// inheritance (isDir, noInherit) into the migrated ACE. It drops inherit-only
// ACEs when no inheritance is requested, avoiding propagation to children.
// All other ACEs (including DenyRead) are preserved in their original positions.
func windowsMigrateDenyWriteInDACL(oldDACL *windows.ACL, targetSID *windows.SID, isDir bool, noInherit bool) (*windows.ACL, error) {
	if oldDACL == nil || targetSID == nil {
		return oldDACL, nil
	}
	_, narrowMask, err := windowsACLAccess(WindowsACLDenyWrite)
	if err != nil {
		return nil, err
	}

	const inheritFlags = byte(windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE | windows.INHERIT_ONLY_ACE | windows.NO_PROPAGATE_INHERIT_ACE)
	shouldDropInheritOnly := noInherit || !isDir

	var keepBytes uint32 = uint32(unsafe.Sizeof(windowsACLHeader{}))
	var keepCount uint16 = 0
	for i := uint32(0); i < uint32(oldDACL.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(oldDACL, i, &ace); err != nil {
			return nil, fmt.Errorf("read ACE %d for migration size: %w", i, err)
		}
		if ace.Header.AceFlags&windows.INHERITED_ACE == 0 &&
			(ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE || ace.Header.AceType == windowsAccessDeniedObjectAceType) {
			if sid, ok := windowsAceSID(ace); ok && sid.Equals(targetSID) && windowsHasWriteDenyBits(ace.Mask) {
				if shouldDropInheritOnly && (ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0) {
					// Drop inherit-only ACE when no inheritance is requested on the target
					continue
				}
			}
		}
		keepBytes += uint32(ace.Header.AceSize)
		keepCount++
	}

	buf := make([]byte, keepBytes)
	hdr := (*windowsACLHeader)(unsafe.Pointer(&buf[0]))
	oldHdr := (*windowsACLHeader)(unsafe.Pointer(oldDACL))
	*hdr = *oldHdr
	hdr.AclSize = uint16(keepBytes)
	hdr.AceCount = keepCount

	offset := unsafe.Sizeof(windowsACLHeader{})
	for i := uint32(0); i < uint32(oldDACL.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(oldDACL, i, &ace); err != nil {
			return nil, fmt.Errorf("read ACE %d for migration copy: %w", i, err)
		}
		aceSize := uintptr(ace.Header.AceSize)
		if ace.Header.AceFlags&windows.INHERITED_ACE == 0 &&
			(ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE || ace.Header.AceType == windowsAccessDeniedObjectAceType) {
			if sid, ok := windowsAceSID(ace); ok && sid.Equals(targetSID) && windowsHasWriteDenyBits(ace.Mask) {
				if shouldDropInheritOnly && (ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0) {
					continue
				}
				dest := buf[offset : offset+aceSize]
				srcSlice := unsafe.Slice((*byte)(unsafe.Pointer(ace)), aceSize)
				copy(dest, srcSlice)
				migratedAce := (*windows.ACCESS_ALLOWED_ACE)(unsafe.Pointer(&dest[0]))
				migratedAce.Mask = narrowMask
				if ace.Mask&windowsReadContentBits != 0 {
					_, readMask, _ := windowsACLAccess(WindowsACLDenyRead)
					migratedAce.Mask |= (ace.Mask & readMask)
				}
				const legacyWriteMask = windows.FILE_GENERIC_WRITE | windows.DELETE | windowsFileDeleteChild | windows.WRITE_DAC | windows.WRITE_OWNER
				migratedAce.Mask |= (ace.Mask &^ legacyWriteMask)
				if noInherit || !isDir {
					migratedAce.Header.AceFlags &^= inheritFlags
				} else if isDir {
					migratedAce.Header.AceFlags |= byte(windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE)
				}
				offset += aceSize
				continue
			}
		}

		srcSlice := unsafe.Slice((*byte)(unsafe.Pointer(ace)), aceSize)
		copy(buf[offset:offset+aceSize], srcSlice)
		offset += aceSize
	}

	return (*windows.ACL)(unsafe.Pointer(hdr)), nil
}

func windowsHasExplicitDenyWriteForSID(oldDACL *windows.ACL, wantSID *windows.SID) bool {
	if oldDACL == nil || wantSID == nil {
		return false
	}
	for index := uint16(0); index < oldDACL.AceCount; index++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(oldDACL, uint32(index), &ace); err != nil {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_DENIED_ACE_TYPE && ace.Header.AceType != windowsAccessDeniedObjectAceType {
			continue
		}
		if ace.Header.AceFlags&windows.INHERITED_ACE != 0 {
			continue
		}
		sid, ok := windowsAceSID(ace)
		if !ok || !sid.Equals(wantSID) {
			continue
		}
		if windowsHasWriteDenyBits(ace.Mask) {
			return true
		}
	}
	return false
}

// windowsDenyWriteCounts reports whether an entry of dacl itself refuses writes to sid
// for the target and for everything in it. Windows reads a list from the top, so no entry
// that allows a command to write may stand before it. An entry can also be only for what
// is inside, for one level, or for one type of object. Windows tools do not write such a
// list, but a command can make a folder with one.
func windowsDenyWriteCounts(dacl *windows.ACL, sid *windows.SID) bool {
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return false
		}
		if ace.Mask&(windows.GENERIC_ALL|windows.GENERIC_WRITE) == 0 && !windowsHasWriteDenyBits(ace.Mask) {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_DENIED_ACE_TYPE {
			if allowed, ok := windowsAceSID(ace); ok && !windowsMayBeInCommandToken(allowed) {
				continue
			}
			return false
		}
		if ace.Header.AceFlags&(windows.INHERITED_ACE|windows.INHERIT_ONLY_ACE|windows.NO_PROPAGATE_INHERIT_ACE) != 0 {
			continue
		}
		if refused, ok := windowsAceSID(ace); ok && refused.Equals(sid) {
			return true
		}
	}
	return false
}

// windowsPreservedReadDenyAccessEntries returns DENY_ACCESS EXPLICIT_ACCESS
// entries that re-apply any non-write-related DENY ACEs for wantSID from
// oldDACL. Write-related DENY ACEs (the experimental shared/descendant
// DenyWrite shape) are intentionally omitted so migration revoke can drop
// them without also clearing a live DenyRead for the same SID.
func windowsPreservedReadDenyAccessEntries(oldDACL *windows.ACL, wantSID *windows.SID, isDir bool) ([]windows.EXPLICIT_ACCESS, error) {
	if oldDACL == nil || wantSID == nil {
		return nil, nil
	}
	var out []windows.EXPLICIT_ACCESS
	for index := uint16(0); index < oldDACL.AceCount; index++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(oldDACL, uint32(index), &ace); err != nil {
			return nil, fmt.Errorf("read ACE %d while preserving read deny: %w", index, err)
		}
		if ace.Header.AceType != windows.ACCESS_DENIED_ACE_TYPE && ace.Header.AceType != windowsAccessDeniedObjectAceType {
			continue
		}
		if ace.Header.AceFlags&windows.INHERITED_ACE != 0 {
			continue
		}
		sid, ok := windowsAceSID(ace)
		if !ok || !sid.Equals(wantSID) {
			continue
		}
		if windowsIsExperimentalWriteDenyMask(ace.Mask) {
			continue
		}
		// Preserve non-write DENY ACEs (typically DenyRead for the stable
		// sandbox-home ReadOnly SID), keeping their original inheritance
		// scope rather than promoting every variant to container+object or
		// dropping inherit-only ACEs that SET_ACCESS zero-mask already cleared.
		inheritance := uint32(0)
		if isDir {
			inheritance = uint32(ace.Header.AceFlags) & (windows.OBJECT_INHERIT_ACE |
				windows.CONTAINER_INHERIT_ACE |
				windows.NO_PROPAGATE_INHERIT_ACE |
				windows.INHERIT_ONLY_ACE)
		}
		mask := ace.Mask
		const legacyWriteMask = windows.FILE_GENERIC_WRITE | windows.DELETE | windowsFileDeleteChild | windows.WRITE_DAC | windows.WRITE_OWNER
		mask &^= legacyWriteMask
		out = append(out, windows.EXPLICIT_ACCESS{
			AccessPermissions: mask,
			AccessMode:        windows.DENY_ACCESS,
			Inheritance:       inheritance,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_GROUP,
				TrusteeValue: windows.TrusteeValueFromSID(wantSID),
			},
		})
	}
	return out, nil
}

const (
	windowsWriteContentBits = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA |
		windows.FILE_WRITE_EA | windows.FILE_WRITE_ATTRIBUTES |
		windowsFileDeleteChild | windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER
	windowsReadContentBits = windows.FILE_READ_DATA | windows.FILE_READ_EA | windows.FILE_EXECUTE
)

// windowsHasWriteDenyBits reports whether mask contains content-write, delete,
// or ownership deny bits that indicate write denial (whether pure or combined
// with read denial).
func windowsHasWriteDenyBits(mask windows.ACCESS_MASK) bool {
	_, writeMask, err := windowsACLAccess(WindowsACLDenyWrite)
	if err != nil {
		return false
	}
	if mask&writeMask == writeMask {
		return true
	}
	return mask&windowsWriteContentBits != 0
}

// windowsIsExperimentalWriteDenyMask reports whether mask is a synthetic
// DenyWrite (or partial write deny) from earlier broadening builds without any
// co-resident DenyRead bits — the only ACEs migration revoke may drop for the
// stable ReadOnly SID. If the mask also denies read-content bits, it is a combined
// read/write deny rather than a pure experimental write deny.
func windowsIsExperimentalWriteDenyMask(mask windows.ACCESS_MASK) bool {
	if !windowsHasWriteDenyBits(mask) {
		return false
	}
	return mask&windowsReadContentBits == 0
}

func windowsAceSID(ace *windows.ACCESS_ALLOWED_ACE) (sid *windows.SID, ok bool) {
	switch ace.Header.AceType {
	case windows.ACCESS_ALLOWED_ACE_TYPE, windows.ACCESS_DENIED_ACE_TYPE, windowsAccessAllowedCallbackAceType:
		return (*windows.SID)(unsafe.Pointer(&ace.SidStart)), true
	case windowsAccessAllowedObjectAceType, windowsAccessDeniedObjectAceType, windowsAccessAllowedCallbackObjectAceType:
		flags := ace.SidStart
		offset := unsafe.Sizeof(ace.SidStart)
		if flags&windows.ACE_OBJECT_TYPE_PRESENT != 0 {
			offset += 16
		}
		if flags&windows.ACE_INHERITED_OBJECT_TYPE_PRESENT != 0 {
			offset += 16
		}
		return (*windows.SID)(unsafe.Pointer(uintptr(unsafe.Pointer(&ace.SidStart)) + offset)), true
	default:
		return nil, false
	}
}

func windowsACLAccess(action WindowsACLAction) (windows.ACCESS_MODE, windows.ACCESS_MASK, error) {
	switch action {
	case WindowsACLAllowWrite:
		// Without DELETE a command cannot delete or rename its own files. The right to
		// delete everything in a folder (FILE_DELETE_CHILD) stays out: it would win over
		// the entries that protect a file or folder in it.
		return windows.GRANT_ACCESS, windows.FILE_GENERIC_READ | windows.FILE_GENERIC_WRITE | windows.FILE_GENERIC_EXECUTE | windows.DELETE, nil
	case WindowsACLAllowDelete:
		return windows.GRANT_ACCESS, windows.DELETE, nil
	case WindowsACLDenyDelete:
		// Who may change the list or the owner can take this entry away.
		return windows.DENY_ACCESS, windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER, nil
	case WindowsACLDenyDeleteInside:
		return windows.DENY_ACCESS, windowsFileDeleteChild, nil
	case WindowsACLDenyRead:
		return windows.DENY_ACCESS, windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE, nil
	case WindowsACLDenyWrite:
		return windows.DENY_ACCESS, (windows.FILE_GENERIC_WRITE | windows.DELETE | windowsFileDeleteChild | windows.WRITE_DAC | windows.WRITE_OWNER) &^ windows.SYNCHRONIZE, nil
	case WindowsACLRevokeCapability:
		// Handled specially in windowsExplicitAccessEntries (preserve DenyRead).
		return windows.SET_ACCESS, 0, nil
	default:
		return 0, 0, fmt.Errorf("unsupported windows ACL action %q", action)
	}
}

func rollbackWindowsACLSnapshots(snapshots []windowsACLSnapshot) error {
	var errs []error
	for index := len(snapshots) - 1; index >= 0; index-- {
		snapshot := snapshots[index]
		// A NAME IS NOT AN OBJECT ONCE THE APPLY HANDLE HAS CLOSED.
		//
		// The forward apply and its stamp go through one handle, so they are
		// provably about one object. Compensation runs later, after a network or
		// marker failure, and resolves these names again. Opening no-follow stops
		// a reparse point but accepts an ORDINARY directory moved into the name
		// since: the original is renamed aside, a substitute is created, and
		// rollback then restores the pre-apply DACL onto the substitute, strips a
		// stamp there, and reports success, while the moved original keeps this
		// run's capability ACE and a valid stamp. Setup would claim a completed
		// rollback with the modified object still reachable elsewhere, having
		// also mutated something it never touched going forward.
		//
		// So every compensation proves it holds the object it changed, and
		// otherwise leaves the substitute alone and says plainly what was left
		// behind.
		if snapshot.Materialized {
			// NOT identity-checked, and the reason is a real limit rather than an
			// oversight. A materialized target is one this run created, and its
			// plan routinely denies Everyone read (that is what a protected
			// metadata carve-out IS), so the attributes identity needs cannot be
			// read back even by the owner: the check turned rollback of every
			// materialized directory into "Access is denied". Establishing
			// identity here would mean holding the apply handle open until the
			// last failure point, which is a larger change than this one.
			if err := os.RemoveAll(snapshot.Path); err != nil {
				errs = append(errs, fmt.Errorf("remove materialized windows ACL target %s: %w", snapshot.Path, err))
			}
			continue
		}
		dacl, _, err := snapshot.Descriptor.DACL()
		if err != nil {
			errs = append(errs, fmt.Errorf("read rollback windows DACL for %s: %w", snapshot.Path, err))
			continue
		}
		// Re-open no-follow rather than restoring by pathname: the restore must
		// land on the real object, not a reparse point swapped in since apply. The
		// residual window is small because the target is ACL-restricted by now, but
		// a handle keeps the restore honest. On a materialized-target rollback we
		// remove it above, so only the restore-existing path opens here.
		//
		// ONE OPEN, AND THE IDENTITY COMES FROM THE HANDLE THAT GETS MUTATED.
		//
		// Checking identity through a separate open and then resolving the name
		// again for the restore proves nothing about the second handle: the two
		// opens are a check-then-use, and the fact established (this NAME resolved
		// to the object we changed) is not the fact the write depends on (this
		// HANDLE is that object). Opening once and asking the handle who it is
		// removes the window rather than narrowing it.
		handle, _, err := openWindowsACLObject(snapshot.Path, windows.READ_CONTROL|windows.WRITE_DAC, snapshot.MayBeLink)
		if err != nil {
			errs = append(errs, fmt.Errorf("re-open windows ACL target %s for rollback: %w", snapshot.Path, err))
			continue
		}
		// TWO DIFFERENT REFUSALS. A snapshot whose identity was never established
		// fails the match below exactly as a replaced target does, and both must
		// leave the object alone, but telling the operator it was replaced when it
		// was never identified sends them looking for a substitution that did not
		// happen. Reported by CodeRabbit.
		if !snapshot.Identity.valid {
			_ = windows.CloseHandle(handle)
			errs = append(errs, fmt.Errorf(
				"windows ACL target %s could not be identified when this setup changed it, "+
					"so rollback cannot prove it is the same object and leaves it with this run's grant",
				snapshot.Path))
			continue
		}
		if !snapshot.Identity.matches(windowsIdentityFromHandle(handle)) {
			_ = windows.CloseHandle(handle)
			errs = append(errs, fmt.Errorf(
				"windows ACL target %s is no longer the object this setup modified; "+
					"leaving the replacement untouched, and the original still carries this run's grant",
				snapshot.Path))
			continue
		}
		// The list to restore can be one that a command chose, and a link above can lead
		// somewhere else by now.
		err = verifyWindowsACLHandleUnderAnchor(handle, snapshot.Anchor, snapshot.Path)
		if err == nil {
			err = windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("rollback windows ACL for %s: %w", snapshot.Path, err))
		}
		_ = windows.CloseHandle(handle)
	}
	return errors.Join(errs...)
}
