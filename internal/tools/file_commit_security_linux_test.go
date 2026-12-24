//go:build linux

package tools

import (
	"bytes"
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

// When the group cannot be carried, the ACL's entry for the owning group would
// admit the staged file's group instead. It is cut to what everyone has, and the
// named user and the mask stay as they were.
func TestLostGroupNarrowsTheACL(t *testing.T) {
	const groupPermissions, othersPermissions = 4 + 2*8 + 2, 4 + 4*8 + 2
	for _, testCase := range []struct{ group, others, want byte }{
		{group: 6, others: 0, want: 0},
		{group: 6, others: 4, want: 4},
		{group: 4, others: 6, want: 4},
	} {
		acl := aclReadingUser()
		acl[groupPermissions], acl[othersPermissions] = testCase.group, testCase.others
		want := bytes.Clone(acl)
		want[groupPermissions] = testCase.want
		security := &fileSecurity{groupLost: true, attributes: []extendedAttribute{{name: accessACLAttribute, value: acl}}}
		if err := narrowLostGroup(security); err != nil {
			t.Fatal(err)
		}
		if got := security.attributes[0].value; !bytes.Equal(got, want) {
			t.Errorf("group %o, others %o: ACL = %x, want %x", testCase.group, testCase.others, got, want)
		}
		if got := carriedPermissions(0o660, security); got != 0o660 {
			t.Errorf("the mask was changed: mode %04o", got)
		}
	}
	damaged := &fileSecurity{groupLost: true, attributes: []extendedAttribute{{name: accessACLAttribute, value: []byte{2, 0, 0}}}}
	if narrowLostGroup(damaged) == nil {
		t.Error("an ACL that cannot be read was carried as it was")
	}
}
