//go:build linux

package tools

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

const (
	errNoExtendedAttribute = unix.ENODATA
	accessACLAttribute     = "system.posix_acl_access"
)

// carriesExtendedAttribute leaves out the attributes that belong to the old
// bytes. The kernel removes file capabilities when a file is written, and the
// integrity ones hold a hash or signature of the content.
func carriesExtendedAttribute(name string) bool {
	switch name {
	case "security.capability", "security.ima", "security.evm":
		return false
	}
	return true
}

// dropInheritedACL removes the ACL that the directory's default gave the staged
// file when the replaced file had none. Left there, it would admit people the
// replaced file did not.
func dropInheritedACL(fd int, carried []extendedAttribute) error {
	for _, attribute := range carried {
		if attribute.name == accessACLAttribute {
			return nil
		}
	}
	err := unix.Fremovexattr(fd, accessACLAttribute)
	if err == nil || errors.Is(err, errNoExtendedAttribute) || errors.Is(err, unix.ENOTSUP) {
		return nil
	}
	return fmt.Errorf("removing the directory's default ACL: %w", err)
}
