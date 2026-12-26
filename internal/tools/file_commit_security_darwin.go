//go:build darwin

package tools

import "golang.org/x/sys/unix"

const (
	errNoExtendedAttribute = unix.ENOATTR
	lastExtendedAttribute  = "" // the order does not matter here
)

// carriesExtendedAttribute leaves out the two attributes that macOS keeps for
// itself. It accepts a value for them and stores its own.
func carriesExtendedAttribute(name string) bool {
	return name != "com.apple.provenance" && name != "com.apple.macl"
}

// An ACL is not an extended attribute here, so there is none to adjust.

func narrowLostGroup(*fileSecurity) error { return nil }

func dropInheritedACL(int, []extendedAttribute) error { return nil }
