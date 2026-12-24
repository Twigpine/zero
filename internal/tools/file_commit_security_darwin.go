//go:build darwin

package tools

import "golang.org/x/sys/unix"

const errNoExtendedAttribute = unix.ENOATTR

// carriesExtendedAttribute leaves out the two attributes that macOS keeps for
// itself. It accepts a value for them and stores its own.
func carriesExtendedAttribute(name string) bool {
	return name != "com.apple.provenance" && name != "com.apple.macl"
}

func dropInheritedACL(int, []extendedAttribute) error { return nil }
