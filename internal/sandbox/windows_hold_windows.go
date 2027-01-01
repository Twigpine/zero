//go:build windows

package sandbox

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The permission entries of a protected path cannot keep it in place where the user has
// full control, as everywhere in the user's profile. There the folder above lets the user
// delete and rename what is in it, and Windows does not ask the restricting identities of
// the token about that right. So a command could move .git\hooks away and put its own
// folder there.
//
// Windows deletes and renames nothing that someone has open without sharing deletes, and
// no folder above it. A process of its own, the holder, keeps the protected paths open
// that way until the last program of the command has ended. It is not the runner that
// does it, because the command runs as the same user and may end the runner.

// windowsHoldArgument makes the runner a holder. The next argument is the inherited
// handle of the job with the programs of the command. The handles of the protected paths
// are inherited too, nothing has to know them.
const windowsHoldArgument = "--hold-protected-paths"

const (
	windowsHoldPollInterval = 250 * time.Millisecond
	// A program that looks at the folder can be in the way for a moment.
	windowsHoldWait = 2 * time.Second
)

// windowsCommandJob holds the programs of a command and the protected paths that have to
// stay in place while one of them runs.
type windowsCommandJob struct {
	job       windows.Handle
	held      []windows.Handle
	heldPaths map[string]bool
	holder    *exec.Cmd
	// absent are the paths that may not appear while a program is left.
	absent []string
	// ended tells the holder that the command has ended. If it closes without that, the
	// runner was killed, and the holder ends what is left of the command.
	ended *os.File
}

// newWindowsCommandJob keeps the protected paths of plan in place and then runs setup,
// which looks at their permissions. In this order the permissions are those of what stays
// in place. If another process makes one of the paths meanwhile, both are done again.
func newWindowsCommandJob(plan WindowsACLPlan, absent []string, setup func() error) (_ *windowsCommandJob, err error) {
	job := &windowsCommandJob{absent: absent, heldPaths: map[string]bool{}}
	if job.job, err = windows.CreateJobObject(nil, nil); err != nil {
		return nil, fmt.Errorf("create the job of the command: %w", err)
	}
	defer func() {
		if err != nil {
			job.close()
		}
	}()
	for ready := false; ; ready = true {
		before := len(job.held)
		if err := job.hold(plan); err != nil {
			return nil, err
		}
		if ready && len(job.held) == before {
			break
		}
		if err := setup(); err != nil {
			return nil, err
		}
	}
	if len(job.held) > 0 || len(job.absent) > 0 {
		if err := job.startHolder(); err != nil {
			return nil, fmt.Errorf("keep the protected paths in place: %w", err)
		}
	}
	return job, nil
}

// close leaves the job and the paths to the holder, which goes on while a program is
// left.
func (job *windowsCommandJob) close() {
	wait := 100 * time.Millisecond
	if job.holder != nil {
		// Nearly always nothing is left. Then the paths have to be free when the runner ends.
		if empty, err := windowsJobIsEmpty(job.job); err == nil && empty {
			wait = windowsHoldWait
		}
		_, _ = job.ended.Write([]byte{1})
		_ = job.ended.Close()
	}
	for _, handle := range append(job.held, job.job) {
		_ = windows.CloseHandle(handle)
	}
	if job.holder != nil {
		_ = job.holder.Process.WithHandle(func(handle uintptr) {
			_, _ = windows.WaitForSingleObject(windows.Handle(handle), uint32(wait.Milliseconds()))
		})
		_ = job.holder.Process.Release()
	}
}

// hold opens the protected paths that are there and not open yet.
func (job *windowsCommandJob) hold(plan WindowsACLPlan) error {
	for _, entry := range plan.Entries {
		if entry.Action != WindowsACLDenyWrite {
			continue
		}
		path := windowsPathToHold(entry.Path)
		key := windowsCapabilityPathKey(path)
		if job.heldPaths[key] {
			continue
		}
		handle, err := holdWindowsPath(path)
		switch {
		case err == nil:
			job.held = append(job.held, handle)
			job.heldPaths[key] = true
		case errors.Is(err, os.ErrNotExist):
		case entry.Anchor == "" && errors.Is(err, windows.ERROR_ACCESS_DENIED):
			// Named by the user, anywhere on the computer.
		default:
			return fmt.Errorf("keep %s in place: %w", path, err)
		}
	}
	return nil
}

// windowsPathToHold returns the path to keep open for a protected one. Git replaces its
// config file when it changes a setting, and removes linked working trees. That has to
// work while a command runs, so only .git and its hooks are kept in place. The entries are
// enough for what is deeper, see windowsDeleteInsideEntries.
//
// A protected file elsewhere is kept open itself. While a command runs nobody can delete,
// rename or replace it, also not an editor that saves by renaming a new file over it.
// Writing to it works. Windows cannot tell the user's programs from the command there.
// In practice that is the .git file of a linked working tree, which git rarely changes,
// and a file in DenyWrite, which no setting fills today.
func windowsPathToHold(path string) string {
	dir := windowsGitDirAbove(path)
	if dir == "" || strings.EqualFold(path, filepath.Join(dir, "hooks")) {
		return path
	}
	return dir
}

// holdWindowsPath opens a path, or a link itself, so that nobody can delete or rename it.
// Its content stays usable. Only a handle that may read or write counts for that.
func holdWindowsPath(path string) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	for deadline := time.Now().Add(windowsHoldWait); ; time.Sleep(20 * time.Millisecond) {
		handle, err := windows.CreateFile(name, windows.FILE_READ_DATA, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil,
			windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || time.Now().After(deadline) {
			return handle, err
		}
	}
}

// attributes returns the list that makes Windows start a process inside the job.
func (job *windowsCommandJob) attributes() (*windows.ProcThreadAttributeListContainer, error) {
	const jobList = 0x0002000D // PROC_THREAD_ATTRIBUTE_JOB_LIST, since Windows 10
	attributes, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return nil, err
	}
	if err := attributes.Update(jobList, unsafe.Pointer(&job.job), unsafe.Sizeof(job.job)); err != nil {
		attributes.Delete()
		return nil, err
	}
	return attributes, nil
}

func windowsJobIsEmpty(job windows.Handle) (bool, error) {
	var info struct {
		TotalUserTime, TotalKernelTime, ThisPeriodTotalUserTime, ThisPeriodTotalKernelTime int64
		TotalPageFaultCount, TotalProcesses, ActiveProcesses, TotalTerminatedProcesses     uint32
	}
	if err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
		return false, err
	}
	return info.ActiveProcesses == 0, nil
}

// startHolder starts the process that keeps the paths in place. The command can neither
// end it nor reach into it: the user is only allowed to look at it, and a sandboxed
// program cannot change that.
func (job *windowsCommandJob) startHolder() error {
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job.job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	const look = windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.SYNCHRONIZE | windows.READ_CONTROL
	security, err := windows.SecurityDescriptorFromString(fmt.Sprintf("D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;%#x;;;%s)", look, user.User.Sid))
	if err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	var args []string
	if len(os.Args) > 1 && os.Args[1] == WindowsCommandRunnerSubcommand {
		args = append(args, WindowsCommandRunnerSubcommand)
	}
	holder := exec.Command(executable, append(args, windowsHoldArgument, strconv.FormatUint(uint64(job.job), 10))...)
	holder.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.DETACHED_PROCESS,
		ProcessAttributes: &syscall.SecurityAttributes{
			Length:             uint32(unsafe.Sizeof(syscall.SecurityAttributes{})),
			SecurityDescriptor: uintptr(unsafe.Pointer(security)),
		},
	}
	inherited := append([]windows.Handle{job.job}, job.held...)
	for _, handle := range inherited {
		if err := windows.SetHandleInformation(handle, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			return err
		}
		holder.SysProcAttr.AdditionalInheritedHandles = append(holder.SysProcAttr.AdditionalInheritedHandles, syscall.Handle(handle))
	}
	wait, ended, err := os.Pipe()
	if err != nil {
		return err
	}
	defer wait.Close()
	holder.Stdin = wait
	err = holder.Start()
	runtime.KeepAlive(security)
	if err != nil {
		_ = ended.Close()
		return err
	}
	job.holder, job.ended = holder, ended
	if err := json.NewEncoder(ended).Encode(job.absent); err != nil {
		return err
	}
	// The command gets every handle that can be inherited.
	for _, handle := range append(inherited, windows.Handle(ended.Fd())) {
		if err := windows.SetHandleInformation(handle, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
			return err
		}
	}
	return nil
}

// runWindowsHolder does the work of a holder if args ask for one.
func runWindowsHolder(args []string) bool {
	if len(args) != 2 || args[0] != windowsHoldArgument {
		return false
	}
	value, err := strconv.ParseUint(args[1], 10, 64)
	job := windows.Handle(value)
	if err != nil || job == 0 {
		return true
	}
	input := bufio.NewReader(os.Stdin)
	var absent []string
	line, err := input.ReadBytes('\n')
	if err == nil {
		err = json.Unmarshal(line, &absent)
	}
	if err == nil {
		_, err = input.ReadByte()
	}
	if err != nil {
		_ = windows.TerminateJobObject(job, 1)
	}
	for wait := time.Millisecond; ; wait *= 2 {
		// Asked first, so that the last look comes after the last program.
		empty, err := windowsJobIsEmpty(job)
		started := time.Now()
		removeWindowsPathsThatAppeared(job, absent)
		if err != nil || empty {
			return true
		}
		longest := windowsHoldPollInterval
		if len(absent) > 0 {
			longest = windowsAppearedWait(time.Since(started))
		}
		wait = min(wait, longest)
		time.Sleep(wait)
	}
}
