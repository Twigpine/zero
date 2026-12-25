//go:build !windows

package sandbox

import "path/filepath"

// physicalPath reports where the file or folder that path opens really lives.
func physicalPath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}
