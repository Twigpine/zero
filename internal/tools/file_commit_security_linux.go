//go:build linux

package tools

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

const (
	errNoExtendedAttribute = unix.ENODATA
	accessACLAttribute     = "system.posix_acl_access"
	// lastExtendedAttribute is set after all others. The ACL can take the write
	// permission away that the owner needs to set them.
	lastExtendedAttribute = accessACLAttribute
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

// narrowLostGroup cuts the ACL's entry for the owning group down to what the
// ACL gives everyone, because the staged file belongs to another group. It is
// done before the ACL is set, so the entry never applies to that group. With an
// ACL the group bits of the mode are its mask, which also limits the named users
// and groups; those did not change, so the mask is left as it was.
//
// The attribute is a 4 byte version followed by 8 byte entries: tag and
// permissions, 2 bytes each, and an id.
func narrowLostGroup(security *fileSecurity) error {
	const owningGroup, others = 0x04, 0x20
	for index, attribute := range security.attributes {
		if attribute.name != accessACLAttribute {
			continue
		}
		acl := bytes.Clone(attribute.value)
		if len(acl) < 4 || (len(acl)-4)%8 != 0 || binary.LittleEndian.Uint32(acl) != 2 {
			return errors.New("carrying the ACL: unknown format")
		}
		var group []byte
		var everyone uint16
		for entry := acl[4:]; len(entry) > 0; entry = entry[8:] {
			switch binary.LittleEndian.Uint16(entry) {
			case owningGroup:
				group = entry[2:4]
			case others:
				everyone = binary.LittleEndian.Uint16(entry[2:])
			}
		}
		if group == nil {
			return errors.New("carrying the ACL: no entry for the owning group")
		}
		binary.LittleEndian.PutUint16(group, binary.LittleEndian.Uint16(group)&everyone)
		security.attributes[index].value = acl
		security.groupLost = false
		return nil
	}
	return nil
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
