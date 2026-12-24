//go:build linux

package tools

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// aclReadingUser is an ACL in the kernel's attribute format: the owner may read
// and write, user 12345 may read, and nobody else has access.
func aclReadingUser() []byte {
	const undefined = 0xffffffff
	acl := binary.LittleEndian.AppendUint32(nil, 2)
	for _, entry := range []struct {
		tag, permissions uint16
		id               uint32
	}{
		{0x01, 6, undefined}, // owner
		{0x02, 4, 12345},     // named user
		{0x04, 0, undefined}, // owning group
		{0x10, 4, undefined}, // mask
		{0x20, 0, undefined}, // others
	} {
		acl = binary.LittleEndian.AppendUint16(acl, entry.tag)
		acl = binary.LittleEndian.AppendUint16(acl, entry.permissions)
		acl = binary.LittleEndian.AppendUint32(acl, entry.id)
	}
	return acl
}

func TestOverwriteKeepsThePOSIXACL(t *testing.T) {
	var want string
	overwriteWithBothTools(t, func(t *testing.T, path string) {
		setExtendedAttribute(t, path, accessACLAttribute, aclReadingUser())
		want, _ = extendedAttributeOf(t, path, accessACLAttribute)
	}, func(t *testing.T, path string) {
		if got, ok := extendedAttributeOf(t, path, accessACLAttribute); !ok || got != want {
			t.Errorf("ACL = %x, present %t, want %x", got, ok, want)
		}
	})
}

// The staged file is new, so the directory's default ACL lands on it. A file
// that had no ACL must not come out of an overwrite with that one.
func TestOverwriteDoesNotTakeTheDirectoryDefaultACL(t *testing.T) {
	overwriteWithBothTools(t, func(t *testing.T, path string) {
		setExtendedAttribute(t, filepath.Dir(path), "system.posix_acl_default", aclReadingUser())
	}, func(t *testing.T, path string) {
		if got, ok := extendedAttributeOf(t, path, accessACLAttribute); ok {
			t.Errorf("the file took the directory's ACL: %x", got)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
			t.Errorf("mode = %v, %v, want 0640", info.Mode(), err)
		}
	})
}
