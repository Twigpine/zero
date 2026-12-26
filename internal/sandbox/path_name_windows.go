package sandbox

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// resolvedChild returns the path of name in folder the way filepath.EvalSymlinks
// writes it: with the long name in its real case, and the drive letter in upper case.
// The folder has to be resolved already, and name must not be a link.
func resolvedChild(folder string, name string) (string, error) {
	path := filepath.Join(folder, name)
	pattern, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	var data windows.Win32finddata
	handle, err := windows.FindFirstFile(pattern, &data)
	if err != nil {
		return "", err
	}
	_ = windows.FindClose(handle)
	if volume := filepath.VolumeName(folder); len(volume) == 2 {
		folder = strings.ToUpper(volume) + folder[len(volume):]
	}
	return filepath.Join(folder, windows.UTF16ToString(data.FileName[:])), nil
}
