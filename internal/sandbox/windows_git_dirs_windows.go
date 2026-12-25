//go:build windows

package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// windowsMaxLinkedTrees is only there so that no command keeps the next one from starting
// for minutes by making folders. No command starts if there are more.
const windowsMaxLinkedTrees = 5000

// windowsGitEntries returns the entries for the git directories in the write roots, and
// the paths in them that may not appear while a command runs. A repository gets linked
// working trees at any time, so this is looked up for every command and is not part of the
// plan that a setup records.
func windowsGitEntries(config WindowsSandboxCommandConfig) ([]WindowsACLEntry, []string, error) {
	roots, err := windowsWriteRootCapabilities(config)
	if err != nil {
		return nil, nil, err
	}
	var entries []WindowsACLEntry
	var absent []string
	for _, root := range roots {
		git := protectGitDir(root.GitDir, config.PermissionProfile.FileSystem, windowsMaxLinkedTrees)
		if git.Unreadable != nil {
			// An entry for the whole folder would stay there.
			return nil, nil, fmt.Errorf("look for the settings of git: %w", git.Unreadable)
		}
		for _, path := range git.Folders {
			if filepath.Base(path) == "HEAD" && windowsGitDirAbove(path) == "" {
				// A folder in the project. It may go, but no file may come in its place.
				absent = append(absent, path)
				continue
			}
			entries = append(entries, WindowsACLEntry{Action: WindowsACLDenyDelete, Path: path, Capability: root.SID, NoInherit: true, Anchor: root.Root})
		}
		for _, path := range git.Settings {
			entries = append(entries, WindowsACLEntry{Action: WindowsACLDenyWrite, Path: path, Capability: root.SID, Anchor: root.Root})
		}
		absent = append(absent, git.Absent...)
	}
	return entries, absent, nil
}

// addWindowsGitEntries adds the entries for the git directories to plan.
func addWindowsGitEntries(config WindowsSandboxCommandConfig, plan WindowsACLPlan) (WindowsACLPlan, error) {
	entries, _, err := windowsGitEntries(config)
	plan.Entries = append(plan.Entries, entries...)
	return plan, err
}

// windowsGitDirAbove returns the folder .git that path is in, or "".
func windowsGitDirAbove(path string) string {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if strings.EqualFold(filepath.Base(dir), ".git") {
			return dir
		}
		if dir == filepath.Dir(dir) {
			return ""
		}
	}
}

// No entry can refuse a file by its name. So somebody looks for the files that may not
// appear, as on Linux: the runner while it waits for the command, and then the holder.
const windowsAppearedPollInterval = 20 * time.Millisecond

// windowsAppearedWait returns how long to wait after a look that took this long. There can
// be thousands of linked working trees, and looking must not take a whole processor.
func windowsAppearedWait(took time.Duration) time.Duration {
	return max(windowsAppearedPollInterval, 10*took)
}

// removeWindowsPathsThatAppeared ends the programs in the job if one of the paths exists,
// and removes it. It returns what to tell about the first one, or "".
func removeWindowsPathsThatAppeared(job windows.Handle, paths []string) string {
	message := ""
	for _, path := range paths {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) || err == nil && info.IsDir() && filepath.Base(path) == "HEAD" {
			// A folder with this name means nothing to git.
			continue
		}
		_ = windows.TerminateJobObject(job, 1)
		err = removeWindowsPathOfCommand(path)
		if message == "" {
			message = "sandbox blocked creation of protected workspace metadata path " + path
			if err != nil {
				message += ". It could not be removed, so delete it before you use git here: " + err.Error()
			}
		}
	}
	return message
}

// removeWindowsPathOfCommand removes what a command made. A program that has it open is
// about to end.
func removeWindowsPathOfCommand(path string) error {
	for deadline := time.Now().Add(windowsHoldWait); ; time.Sleep(10 * time.Millisecond) {
		err := os.RemoveAll(path)
		if err == nil || time.Now().After(deadline) {
			return err
		}
		// The command chose the list of its own file, and may have refused the user.
		_ = allowUserOnWindowsPath(path)
	}
}

// allowUserOnWindowsPath gives the user all rights to a path that belongs to the user, or
// to a link itself.
func allowUserOnWindowsPath(path string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	list, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	parent, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer parent.Close()
	name, err := windows.NewNTUnicodeString(filepath.Base(path))
	if err != nil {
		return err
	}
	// An owner may always change the list. CreateFile would ask for more than that.
	object := windows.OBJECT_ATTRIBUTES{RootDirectory: windows.Handle(parent.Fd()), ObjectName: name, Attributes: windows.OBJ_CASE_INSENSITIVE}
	object.Length = uint32(unsafe.Sizeof(object))
	var handle windows.Handle
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	if err := windows.NtCreateFile(&handle, windows.WRITE_DAC, &object, &windows.IO_STATUS_BLOCK{}, nil, 0, share, windows.FILE_OPEN, windows.FILE_OPEN_REPARSE_POINT, 0, 0); err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	return windows.SetKernelObjectSecurity(handle, windows.DACL_SECURITY_INFORMATION, list)
}

// watch looks for the paths that may not appear until the returned function is called.
// That returns what to tell about the first one that did, or "".
func (job *windowsCommandJob) watch() func() string {
	if len(job.absent) == 0 {
		return func() string { return "" }
	}
	stop, found := make(chan struct{}), make(chan string, 1)
	go func() {
		for {
			started := time.Now()
			if message := removeWindowsPathsThatAppeared(job.job, job.absent); message != "" {
				found <- message
				return
			}
			select {
			case <-stop:
				found <- removeWindowsPathsThatAppeared(job.job, job.absent)
				return
			case <-time.After(windowsAppearedWait(time.Since(started))):
			}
		}
	}()
	return func() string {
		close(stop)
		return <-found
	}
}
