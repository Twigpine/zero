//go:build !windows

package sandbox

import "path/filepath"

// resolvedChild returns the path of name in folder. Only Windows has other names for
// the same file that are not links.
func resolvedChild(folder string, name string) (string, error) {
	return filepath.Join(folder, name), nil
}
