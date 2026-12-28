//go:build windows

package sessions

import "golang.org/x/sys/windows"

// keepsFileNumbersApart reports whether path is on a drive that never gives a new
// file the number of the one it replaced. NTFS on this computer is one. ReFS can
// answer with the same number for different files, and a shared folder calls itself
// NTFS whatever the other computer uses. Tests replace it.
var keepsFileNumbersApart = func(path string) bool {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	// Without read access, a virus scanner does not check the file first.
	file, err := windows.CreateFile(name, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return false
	}
	defer func() { _ = windows.CloseHandle(file) }()
	var system [windows.MAX_PATH + 1]uint16
	if err := windows.GetVolumeInformationByHandle(file, nil, 0, nil, nil, nil, &system[0], uint32(len(system))); err != nil {
		return false
	}
	if windows.UTF16ToString(system[:]) != "NTFS" {
		return false
	}
	// Only a file on a drive of this computer has a path that starts with the
	// identifier of a volume. Asked with no room for it, Windows returns its length.
	const volumeNameGUID = 1
	length, err := windows.GetFinalPathNameByHandle(file, nil, 0, volumeNameGUID)
	return err == nil && length > 0
}
