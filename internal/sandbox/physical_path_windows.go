//go:build windows

package sandbox

import (
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

// PhysicalPath reports where the file or folder that path opens really lives.
// filepath.EvalSymlinks does not follow a junction on Windows, opening it does.
// The path is opened without any access, which also works while another program
// has the file locked and where the user may not read it.
func PhysicalPath(path string) (string, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", &os.PathError{Op: "open", Path: path, Err: err}
	}
	handle, err := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer windows.CloseHandle(handle)
	final, err := windowsFinalPathByHandle(handle)
	if err != nil {
		return "", err
	}
	if share, ok := strings.CutPrefix(final, `\\?\UNC\`); ok {
		return `\\` + share, nil
	}
	return strings.TrimPrefix(final, `\\?\`), nil
}
