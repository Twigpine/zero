//go:build windows

package sandbox

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/windows"

	"github.com/Twigpine/zero/internal/lockutil"
)

// windowsSharedFoldersWait is how long a command waits for the look for shared
// folders. It takes a fraction of a second, unless a shared folder holds very
// many files, because Windows writes the new entry to each of them. Then the
// command starts, and the work goes on beside it.
var windowsSharedFoldersWait = 5 * time.Second

// These end a look that takes too long, before a command and in the elevated setup.
const (
	windowsSharedFoldersScanTime      = 2 * time.Second
	windowsSharedFoldersSetupScanTime = time.Minute
)

type windowsSharedFolderRoot struct {
	path  string
	depth int
}

// windowsSharedFolderRoots lists where to look, and how many levels down.
// Windows does not make such folders in places people work in. Installers do,
// nearly always below ProgramData, and share folders are at the top of a drive.
// A complete search would take minutes.
//
// It is a variable so that tests never touch the folders of the machine.
var windowsSharedFolderRoots = func() []windowsSharedFolderRoot {
	var roots []windowsSharedFolderRoot
	add := func(path string, depth int) {
		roots = append(roots, windowsSharedFolderRoot{path, depth})
	}
	// A program that everyone can replace is worse than any other file.
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		add(dir, 0)
	}
	add(os.Getenv("ProgramData"), 3)
	add(os.Getenv("PUBLIC"), 2)
	add(os.Getenv("SystemRoot"), 1)
	if drives, err := windows.GetLogicalDrives(); err == nil {
		for i := range 26 {
			if drives&(1<<i) != 0 {
				add(string(rune('A'+i))+`:\`, 1)
			}
		}
	}
	return roots
}

// windowsSharedFolderSID is the identity that the deny entries on shared folders
// name. Every sandbox token carries it and nothing grants it anything. It is made
// from the user's SID, so that another sandbox home adds no second entry to a
// folder, and an entry never stops another user's sandbox.
func windowsSharedFolderSID(user *windows.SID) (*windows.SID, error) {
	sum := sha256.Sum256([]byte("zero sandbox shared folders\x00" + user.String()))
	text := "S-1-5-21"
	for i := range 4 {
		text += fmt.Sprintf("-%d", max(binary.LittleEndian.Uint32(sum[i*4:]), 1))
	}
	sid, err := windows.StringToSid(text)
	if err != nil {
		return nil, fmt.Errorf("create shared folder SID: %w", err)
	}
	return sid, nil
}

// windowsSharedFolderGuard finds shared folders and denies the sandbox writing there.
type windowsSharedFolderGuard struct {
	everyone *windows.SID
	deny     *windows.SID
	// workspaces is only set for a look, which leaves workspaces alone.
	workspaces windowsWorkspaces
}

func newWindowsSharedFolderGuard() (windowsSharedFolderGuard, error) {
	everyone, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		return windowsSharedFolderGuard{}, fmt.Errorf("create world SID: %w", err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return windowsSharedFolderGuard{}, fmt.Errorf("read token user: %w", err)
	}
	deny, err := windowsSharedFolderSID(user.User.Sid)
	if err != nil {
		return windowsSharedFolderGuard{}, err
	}
	return windowsSharedFolderGuard{everyone: everyone, deny: deny}, nil
}

// guardWindowsSharedFolders looks for shared folders if the last look is too old,
// and denies the sandbox writing there. A folder it may not change stays open and
// `zero doctor` names it, so a failure here never stops a command. The result is
// closed when the work is done, which can be later than the return.
func guardWindowsSharedFolders(config WindowsSandboxCommandConfig) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = refreshWindowsSharedFolders(config, false)
	}()
	select {
	case <-done:
	case <-time.After(windowsSharedFoldersWait):
	}
	return done
}

func refreshWindowsSharedFolders(config WindowsSandboxCommandConfig, always bool) error {
	guard, err := newWindowsSharedFolderGuard()
	if err != nil {
		return err
	}
	last := func() (folders WindowsSharedFolders, fresh, done bool) {
		folders, _, err := LoadWindowsSharedFolders(config.SandboxHome)
		fresh = !always && err == nil && folders.Identity == guard.deny.String() && folders.fresh(time.Now())
		return folders, fresh, fresh && len(folders.Pending) == 0
	}
	if _, _, done := last(); done {
		return nil
	}
	if err := os.MkdirAll(config.SandboxHome, 0o700); err != nil {
		return err
	}
	deadline := time.Now().Add(windowsSharedFoldersWait)
	for {
		lock, err := lockutil.TryAcquireFileLock(windowsSharedFoldersPath(config.SandboxHome) + ".lock")
		if err == nil {
			defer func() { _ = lock.Release() }()
			break
		}
		if !errors.Is(err, lockutil.ErrLockHeld) || !time.Now().Before(deadline) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
		// Also when folders are pending: the command that holds the lock closes them.
		if _, fresh, _ := last(); fresh {
			return nil
		}
	}
	previous, resume, done := last()
	if done {
		return nil
	}
	if guard.workspaces, err = loadWindowsWorkspaces(config.SandboxHome); err != nil {
		return err
	}
	limit := windowsSharedFoldersScanTime
	if always {
		limit = windowsSharedFoldersSetupScanTime
	}
	roots := windowsSharedFolderRoots()
	// Not another look, which would find the folder again that took too long. The time
	// stays that of the last look, so that the next one is not put off.
	look, looked := windowsSharedFolderLook{shared: previous.Pending, complete: !previous.Incomplete}, previous.CheckedAt
	if !resume {
		look, looked = guard.find(roots, time.Now().Add(limit)), time.Now()
		if previous, _, err = LoadWindowsSharedFolders(config.SandboxHome); err != nil {
			return err
		}
	}
	result := func(more ...string) WindowsSharedFolders {
		folders := WindowsSharedFolders{CheckedAt: looked, Identity: guard.deny.String(), Incomplete: !look.complete, Protected: slices.Clone(more), Open: slices.Clone(look.shared)}
		// A command can have opened one of these for its workspace in the meantime.
		for _, folder := range slices.Concat(look.denied, previous.Protected) {
			if state := guard.state(folder); state.denied {
				folders.Protected = appendMissingWindowsPath(folders.Protected, folder)
			} else if state.open {
				folders.Open = appendMissingWindowsPath(folders.Open, folder)
			}
		}
		return folders
	}
	var failed error
	if len(look.shared) > 0 {
		for i, folder := range look.shared {
			// Saved first, with the folders as open and as protected. The command can end
			// before a large folder is done. Then the next one goes on after it instead of
			// starting over, and an entry that is there must be known, or it would never be
			// taken off.
			folders := result(look.shared...)
			folders.Pending = look.shared[i+1:]
			if err := saveWindowsSharedFolders(config.SandboxHome, folders); err != nil {
				return err
			}
			failed = errors.Join(failed, guard.protectUnlessWorkspace(config.SandboxHome, folder))
		}
		previous.Protected = append(previous.Protected, look.shared...)
		// A second look, because not every folder can be closed, and Windows does not
		// say so when it cannot pass the entry on to a folder below.
		look, looked = guard.find(roots, time.Now().Add(limit)), time.Now()
	}
	return errors.Join(saveWindowsSharedFolders(config.SandboxHome, result()), failed)
}

func appendMissingWindowsPath(paths []string, path string) []string {
	if containsWindowsPath(paths, path) {
		return paths
	}
	return append(paths, path)
}

func containsWindowsPath(paths []string, path string) bool {
	return slices.ContainsFunc(paths, func(known string) bool {
		return windowsCapabilityPathKey(known) == windowsCapabilityPathKey(path)
	})
}

// windowsWorkspaces are the folders that a sandbox was ever given to write to.
type windowsWorkspaces struct {
	// bySID has the folder for each identity. The permission list of the folder names
	// the identity once the folder is set up.
	bySID map[string]string
	roots []string
	// real has where the folders are, for the identities that were asked for.
	real map[string]string
}

func loadWindowsWorkspaces(sandboxHome string) (windowsWorkspaces, error) {
	caps, err := LoadOrCreateWindowsCapabilitySIDs(sandboxHome)
	if err != nil {
		return windowsWorkspaces{}, err
	}
	workspaces := windowsWorkspaces{bySID: map[string]string{}, real: map[string]string{}}
	for _, known := range []map[string]string{caps.WorkspaceByRoot, caps.WritableRootByPath} {
		for root, sid := range known {
			workspaces.bySID[sid] = root
			workspaces.roots = append(workspaces.roots, root)
		}
	}
	return workspaces, nil
}

// has reports whether a folder is the one that an identity stands for, or in it. The
// folder is given by its real path. A command can write its own identity into the list
// of any shared folder, so the entry alone does not make a workspace.
//
// A workspace behind a link in another one, which can be old, is not recognised, because
// a command could have made the link. Its next command takes the entry off again.
func (workspaces windowsWorkspaces) has(sid, path string) bool {
	root, ok := workspaces.bySID[sid]
	if !ok {
		return false
	}
	if windowsPathKeyWithin(root, windowsCapabilityPathKey(path)) {
		return true
	}
	real, known := workspaces.real[sid]
	if !known {
		if _, path, ok := windowsWriteRootPath(root, workspaces.roots); ok {
			real = windowsCapabilityPathKey(path)
		}
		workspaces.real[sid] = real
	}
	return windowsPathKeyWithin(real, windowsCapabilityPathKey(path))
}

// windowsWriteRootPath returns where a folder is that a sandbox may write to, and as
// anchor where the outermost of the given folders around it is. These are folders in
// which a command can replace what is there with a link to any other place. So the
// folder has to be where its name says, or ok is false. The setup does not accept a
// folder that is a link itself, so it is one only if it was replaced later.
func windowsWriteRootPath(root string, around []string) (anchor, path string, ok bool) {
	outer, outerKey := root, windowsCapabilityPathKey(root)
	for _, other := range around {
		if key := windowsCapabilityPathKey(other); windowsPathKeyWithin(key, outerKey) {
			outer, outerKey = other, key
		}
	}
	anchor, err := windowsRealPath(outer)
	if err != nil {
		return "", "", false
	}
	if path, err = windowsRealPath(root); err != nil {
		return "", "", false
	}
	if itself, err := windowsFinalPathOf(root); err != nil || !strings.EqualFold(windowsPlainPath(itself), path) {
		return "", "", false
	}
	inside, ok := windowsACLTailUnderAnchor(outer, root)
	return anchor, path, ok && strings.EqualFold(path, filepath.Join(anchor, inside))
}

// windowsSharedFolderLook is what a look for shared folders found. Folders that are
// only shared because one above them is are not in it.
type windowsSharedFolderLook struct {
	// shared are the open folders, and those with an entry that a file in them did not get.
	shared []string
	// denied are the folders that have a deny entry already.
	denied []string
	// complete says that there was enough time, and that the permissions of every file
	// in a closed folder could be read.
	complete bool
}

func (guard windowsSharedFolderGuard) find(roots []windowsSharedFolderRoot, deadline time.Time) windowsSharedFolderLook {
	type item struct {
		windowsSharedFolderRoot
		aboveIsOpen bool
	}
	queue := make([]item, 0, len(roots))
	for _, root := range roots {
		if path, ok := windowsLocalFolder(root.path); ok {
			queue = append(queue, item{windowsSharedFolderRoot: windowsSharedFolderRoot{path, root.depth}})
		}
	}
	// A folder can be reached twice, the second time from a root with more levels.
	seen := map[string]int{}
	var closed []string
	var found windowsSharedFolderLook
	for len(queue) > 0 && time.Now().Before(deadline) {
		next := queue[0]
		queue = queue[1:]
		key := windowsCapabilityPathKey(next.path)
		depth, again := seen[key]
		if again && depth >= next.depth {
			continue
		}
		seen[key] = next.depth
		state := guard.state(next.path)
		if !again {
			if state.denied {
				found.denied = append(found.denied, next.path)
			}
			if state.open && (state.own || !next.aboveIsOpen) {
				found.shared = append(found.shared, next.path)
			}
			if state.closed && !state.open {
				closed = append(closed, next.path)
			}
		}
		if next.depth == 0 {
			continue
		}
		entries, err := os.ReadDir(next.path)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			// Not links and junctions: what they lead to has its own permissions.
			if entry.IsDir() && entry.Type()&(os.ModeSymlink|os.ModeIrregular) == 0 {
				queue = append(queue, item{windowsSharedFolderRoot{filepath.Join(next.path, entry.Name()), next.depth - 1}, state.open})
			}
		}
	}
	found.complete = len(queue) == 0
	// Last, because there can be very many files.
	for _, folder := range closed {
		open, complete := guard.hasOpenFile(folder, deadline)
		if open {
			found.shared = append(found.shared, folder)
		}
		found.complete = found.complete && complete
	}
	return found
}

// hasOpenFile reports whether a sandboxed command can write to a file in a folder that
// is closed. Windows does not pass an entry on to a file whose permissions the user may
// not change, such as one that another account made, and it does not say so.
func (guard windowsSharedFolderGuard) hasOpenFile(folder string, deadline time.Time) (open, complete bool) {
	if !time.Now().Before(deadline) {
		return false, false
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return false, errors.Is(err, os.ErrNotExist)
	}
	complete = true
	for _, entry := range entries {
		if !time.Now().Before(deadline) {
			return false, false
		}
		if !entry.Type().IsRegular() {
			continue
		}
		state := guard.state(filepath.Join(folder, entry.Name()))
		if state.open {
			return true, true
		}
		complete = complete && !state.unknown
	}
	return false, complete
}

// isInWorkspace reports whether a folder above this one is a workspace.
func (guard windowsSharedFolderGuard) isInWorkspace(path string) bool {
	for filepath.Dir(path) != path {
		path = filepath.Dir(path)
		if guard.state(path).workspace {
			return true
		}
	}
	return false
}

// windowsLocalFolder returns where a folder is, behind links and junctions, and
// whether it is on a drive of this machine. A network drive is left out: a server
// that does not answer would hold up every command.
func windowsLocalFolder(path string) (string, bool) {
	local := func(path string) bool {
		drive := filepath.VolumeName(path)
		if len(drive) != 2 || !filepath.IsAbs(path) {
			return false
		}
		name, err := windows.UTF16PtrFromString(drive + `\`)
		return err == nil && windows.GetDriveType(name) == windows.DRIVE_FIXED
	}
	if !local(path) {
		return "", false
	}
	real, err := windowsRealPath(path)
	return real, err == nil && local(real)
}

// windowsRealPath returns where a file or folder is, behind links and junctions.
func windowsRealPath(path string) (string, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	handle, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	real, err := windowsFinalPathByHandle(handle)
	return windowsPlainPath(real), err
}

// windowsPlainPath takes off the prefix that Windows puts before the path of a handle.
func windowsPlainPath(path string) string {
	if share, ok := strings.CutPrefix(path, `\\?\UNC\`); ok {
		return `\\` + share
	}
	return strings.TrimPrefix(path, `\\?\`)
}

type windowsSharedFolderState struct {
	// open says that a sandboxed command can write to the folder because everyone
	// can, and own that an entry of the folder itself is the reason.
	open, own bool
	// denied says that the folder has the entry against that, and closed that it or one
	// above it has.
	denied, closed bool
	// workspace says that the list names a sandbox that was given the folder, or one
	// above it.
	workspace bool
	// unknown says that the permissions could not be read.
	unknown bool
}

func (guard windowsSharedFolderGuard) state(path string) windowsSharedFolderState {
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return windowsSharedFolderState{unknown: !errors.Is(err, os.ErrNotExist)}
	}
	dacl, _, err := descriptor.DACL()
	if err != nil || dacl == nil {
		// Without a list everyone may do everything.
		open := err == nil || errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND)
		return windowsSharedFolderState{open: open, own: open}
	}
	state := windowsSharedFolderState{denied: windowsHasExplicitDenyWriteForSID(dacl, guard.deny)}
	state.open, state.own = guard.openByDACL(dacl)
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(dacl, i, &ace) != nil {
			continue
		}
		sid, ok := windowsAceSID(ace)
		if !ok {
			continue
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			state.closed = state.closed || sid.Equals(guard.deny)
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			state.workspace = state.workspace || guard.workspaces.has(sid.String(), path)
		}
	}
	return state
}

const windowsSharedFolderWriteBits = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA |
	windows.FILE_WRITE_ATTRIBUTES | windowsFileDeleteChild | windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER

// openByDACL reads the list as Windows does for a token with only these two
// identities: in order, where the first entry that names a right decides it.
func (guard windowsSharedFolderGuard) openByDACL(dacl *windows.ACL) (open bool, own bool) {
	// A folder's own rights, and those that new files in it get, can differ.
	for _, inherited := range []bool{false, true} {
		var denied windows.ACCESS_MASK
		for i := uint32(0); i < uint32(dacl.AceCount); i++ {
			var ace *windows.ACCESS_ALLOWED_ACE
			if windows.GetAce(dacl, i, &ace) != nil {
				return true, true
			}
			flags := ace.Header.AceFlags
			if inherited && flags&(windows.OBJECT_INHERIT_ACE|windows.CONTAINER_INHERIT_ACE) == 0 ||
				!inherited && flags&windows.INHERIT_ONLY_ACE != 0 {
				continue
			}
			sid, ok := windowsAceSID(ace)
			if !ok || !sid.Equals(guard.everyone) && !sid.Equals(guard.deny) {
				continue
			}
			mask := ace.Mask
			if mask&windows.GENERIC_ALL != 0 {
				mask |= windowsSharedFolderWriteBits
			}
			if mask&windows.GENERIC_WRITE != 0 {
				mask |= windows.FILE_GENERIC_WRITE
			}
			mask &= windowsSharedFolderWriteBits
			if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
				denied |= mask
			} else if mask&^denied != 0 {
				open = true
				own = own || flags&windows.INHERITED_ACE == 0
			}
		}
	}
	return open, own
}

// protectWindowsSharedFolder is a variable so that a test can do something in between.
var protectWindowsSharedFolder = windowsSharedFolderGuard.protect

// protectUnlessWorkspace closes a folder, but not one that a sandbox was given, which
// has to stay writable. Another command can start in the folder at any time. It takes
// the entry off before it runs, and if it did that too early, it is taken off here.
func (guard windowsSharedFolderGuard) protectUnlessWorkspace(sandboxHome, folder string) error {
	isWorkspace := func() bool {
		if workspaces, err := loadWindowsWorkspaces(sandboxHome); err == nil {
			guard.workspaces = workspaces
		}
		return guard.state(folder).workspace || guard.isInWorkspace(folder)
	}
	if isWorkspace() {
		return nil
	}
	protectWindowsSharedFolder(guard, folder)
	if isWorkspace() {
		if _, err := guard.release(filepath.VolumeName(folder)+`\`, folder); err != nil {
			return fmt.Errorf("open %s again, which is a workspace: %w", folder, err)
		}
	}
	return nil
}

// protect denies the sandbox writing to a folder and what is in it. Not everybody may
// do that, so the next look decides whether it worked. Everyone can replace a folder in
// a shared one with a link, so the folder still has to be where the look found it.
//
// Windows works out again what the files in the folder inherit, as with any change to
// its permissions. A file that was moved there from a private folder kept the entries
// of that one until now, and gets those of the shared folder.
func (guard windowsSharedFolderGuard) protect(path string) {
	_, _, _ = applyWindowsACLPathGroup(windowsACLPathGroup{Path: path, Anchor: filepath.VolumeName(path) + `\`, Entries: []WindowsACLEntry{{
		Action: WindowsACLDenyWrite, Path: path, Capability: guard.deny.String(),
	}}})
}

// releaseWindowsSharedFolders takes the deny entries off the folders that this
// command may write to. One can be there because the folder was found before it
// became a workspace. A folder below a workspace where that fails stays closed for
// the command, which can still work in the rest.
func releaseWindowsSharedFolders(config WindowsSandboxCommandConfig) error {
	guard, err := newWindowsSharedFolderGuard()
	if err != nil {
		return err
	}
	folders, _, err := LoadWindowsSharedFolders(config.SandboxHome)
	if err != nil {
		return err
	}
	var roots, opened []string
	for _, root := range config.PermissionProfile.FileSystem.WriteRoots {
		roots = append(roots, root.Root)
	}
	for _, root := range roots {
		// Every command can also replace what is in a folder that is open to everyone, or
		// could before the folder was closed.
		around := slices.Clone(roots)
		for dir := root; filepath.Dir(dir) != dir; {
			dir = filepath.Dir(dir)
			if state := guard.state(dir); state.open || state.denied {
				around = append(around, dir)
			}
		}
		// The setup of the workspace reports a folder that is not there.
		anchor, path, ok := windowsWriteRootPath(root, around)
		if !ok {
			continue
		}
		done, err := guard.release(anchor, path)
		if err != nil {
			return fmt.Errorf("open shared folder %s for its own sandbox: %w. Run `zero sandbox setup` there from an elevated (Administrator) terminal", root, err)
		}
		if done {
			opened = append(opened, path)
		}
		// The last look can have found a folder open that another sandbox home closed.
		for _, folder := range slices.Concat(folders.Protected, folders.Open) {
			if windowsPathKeyWithin(windowsCapabilityPathKey(path), windowsCapabilityPathKey(folder)) {
				if done, _ := guard.release(anchor, folder); done {
					opened = append(opened, folder)
				}
			}
		}
	}
	if len(opened) > 0 {
		_ = guard.noteOpened(config.SandboxHome, opened)
	}
	return nil
}

// release takes the deny entry off a folder in a workspace, and reports whether there
// was one. A command can put a link into its workspace, so the folder has to be where
// its name says.
func (guard windowsSharedFolderGuard) release(anchor, path string) (bool, error) {
	if !guard.state(path).denied {
		return false, nil
	}
	_, _, err := applyWindowsACLPathGroup(windowsACLPathGroup{Path: path, Anchor: anchor, Entries: []WindowsACLEntry{{
		Action: WindowsACLRevokeCapability, Path: path, Capability: guard.deny.String(),
	}}})
	return err == nil, err
}

// noteOpened changes the last result, because the folders are open for every sandbox
// now and `zero doctor` should not wait a day to say so. A look that holds the lock
// ends with a result of its own.
func (guard windowsSharedFolderGuard) noteOpened(sandboxHome string, opened []string) error {
	lock, err := lockutil.TryAcquireFileLock(windowsSharedFoldersPath(sandboxHome) + ".lock")
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()
	folders, ok, err := LoadWindowsSharedFolders(sandboxHome)
	if err != nil || !ok {
		return err
	}
	folders.Protected = slices.DeleteFunc(folders.Protected, func(path string) bool { return containsWindowsPath(opened, path) })
	for _, path := range opened {
		if guard.state(path).open {
			folders.Open = appendMissingWindowsPath(folders.Open, path)
		}
	}
	return saveWindowsSharedFolders(sandboxHome, folders)
}
