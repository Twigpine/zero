//go:build windows

package sandbox

import (
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

// physicalPath reports where the file or folder that path opens really lives.
// filepath.EvalSymlinks does not follow a junction on Windows, opening it does.
func physicalPath(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	final, err := windowsFinalPathByHandle(windows.Handle(file.Fd()))
	if err != nil {
		return "", err
	}
	if share, ok := strings.CutPrefix(final, `\\?\UNC\`); ok {
		return `\\` + share, nil
	}
	return strings.TrimPrefix(final, `\\?\`), nil
}
