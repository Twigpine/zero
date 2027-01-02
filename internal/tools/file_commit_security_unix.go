//go:build linux || darwin

package tools

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// fileSecurity is what an overwrite carries from the file it replaces beyond
// the permission bits: its owner and group, and its extended attributes. On
// Linux a POSIX ACL and a SELinux label are extended attributes too, so they
// travel the same way. A macOS ACL is not one and is not carried.
type fileSecurity struct {
	uid, gid   int
	attributes []extendedAttribute
	// groupLost is set by applyFileSecurity when the staged file could not be
	// given the replaced file's group. See carriedPermissions.
	groupLost bool
}

type extendedAttribute struct {
	name  string
	value []byte
}

// maxCarriedAttributes bounds what is held in memory for one file. Linux allows
// 64 KiB per attribute, but a macOS resource fork is one too and has no such
// limit.
const maxCarriedAttributes = 16 << 20

var errAttributesTooLarge = errors.New("the file's extended attributes are too large to carry")

// captureFileSecurity reads the owner, group and extended attributes through
// the handle whose identity the caller has already validated.
func captureFileSecurity(file *os.File) (*fileSecurity, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, fmt.Errorf("reading the file's owner: unexpected %T", info.Sys())
	}
	security := &fileSecurity{uid: int(stat.Uid), gid: int(stat.Gid)}
	fd := int(file.Fd())
	names, err := listExtendedAttributes(fd)
	if err != nil {
		if errors.Is(err, unix.ENOTSUP) { // this file system has none
			return security, nil
		}
		return nil, fmt.Errorf("listing extended attributes: %w", err)
	}
	remaining := maxCarriedAttributes
	for _, name := range names {
		if !carriesExtendedAttribute(name) {
			continue
		}
		value, err := readExtendedAttribute(fd, name, remaining)
		if errors.Is(err, errNoExtendedAttribute) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading extended attribute %s: %w", name, err)
		}
		remaining -= cap(value) // what is held, also when the value shrank while it was read
		security.attributes = append(security.attributes, extendedAttribute{name: name, value: value})
	}
	return security, nil
}

// clone keeps what was read, because applyFileSecurity adjusts what it carries.
func (security *fileSecurity) clone() *fileSecurity {
	if security == nil {
		return nil
	}
	copied := *security
	copied.attributes = slices.Clone(security.attributes)
	return &copied
}

// equal compares two captures of one file.
func (security *fileSecurity) equal(other *fileSecurity) bool {
	if security == nil || other == nil {
		return security == other
	}
	byName := func(a, b extendedAttribute) int { return strings.Compare(a.name, b.name) }
	return security.uid == other.uid && security.gid == other.gid && slices.EqualFunc(
		slices.SortedFunc(slices.Values(security.attributes), byName),
		slices.SortedFunc(slices.Values(other.attributes), byName),
		func(a, b extendedAttribute) bool { return a.name == b.name && bytes.Equal(a.value, b.value) },
	)
}

// applyFileSecurity puts the captured metadata on the staged file. An extended
// attribute that cannot be set refuses the write. The owner and group are
// different: only root can give a file away, and only a member can give it to a
// group, so refusing would stop people editing files they are allowed to write.
// There the staged file keeps the writer's, and narrowLostGroup and
// carriedPermissions make sure that the wrong group gains nothing by it.
func applyFileSecurity(staged *os.File, security *fileSecurity) error {
	if security == nil {
		return nil
	}
	info, err := staged.Stat()
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("reading the staged file's owner: unexpected %T", info.Sys())
	}
	if int(stat.Uid) != security.uid || int(stat.Gid) != security.gid {
		if staged.Chown(security.uid, security.gid) != nil && int(stat.Gid) != security.gid {
			security.groupLost = staged.Chown(-1, security.gid) != nil
		}
	}

	if security.groupLost {
		if err := narrowLostGroup(security); err != nil {
			return err
		}
	}

	fd := int(staged.Fd())
	if err := dropInheritedACL(fd, security.attributes); err != nil {
		return err
	}
	last := func(attribute extendedAttribute) int {
		if attribute.name == lastExtendedAttribute {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(security.attributes, func(a, b extendedAttribute) int { return last(a) - last(b) })
	for _, attribute := range security.attributes {
		// A label the staged file already has needs no permission to change.
		if current, err := readExtendedAttribute(fd, attribute.name, len(attribute.value)); err == nil && bytes.Equal(current, attribute.value) {
			continue
		}
		if err := unix.Fsetxattr(fd, attribute.name, attribute.value, 0); err != nil {
			return fmt.Errorf("carrying extended attribute %s: %w", attribute.name, err)
		}
	}
	return nil
}

// carriedPermissions returns the permission bits to publish with. When the
// group could not be carried, the group bits would admit the members of some
// other group, so they are cut down to what everyone already had.
func carriedPermissions(mode os.FileMode, security *fileSecurity) os.FileMode {
	if security == nil || !security.groupLost {
		return mode
	}
	return mode&^0o070 | mode&0o070&(mode<<3)
}

func listExtendedAttributes(fd int) ([]string, error) {
	buffer, err := readSized(maxCarriedAttributes, func(dest []byte) (int, error) { return unix.Flistxattr(fd, dest) })
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(string(buffer), func(r rune) bool { return r == 0 }), nil
}

func readExtendedAttribute(fd int, name string, limit int) ([]byte, error) {
	return readSized(limit, func(dest []byte) (int, error) { return unix.Fgetxattr(fd, name, dest) })
}

// readSized asks for the size, then for the data, and starts again when the
// data grew in between. It allocates nothing for data over the limit.
func readSized(limit int, read func([]byte) (int, error)) ([]byte, error) {
	for {
		size, err := read(nil)
		if err != nil || size == 0 {
			return nil, err
		}
		if size > limit {
			return nil, errAttributesTooLarge
		}
		buffer := make([]byte, size)
		size, err = read(buffer)
		if errors.Is(err, unix.ERANGE) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return buffer[:size], nil
	}
}
