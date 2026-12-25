//go:build !windows

package sandbox

import "path/filepath"

// PhysicalPath reports where the file or folder that path opens really lives.
func PhysicalPath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}
