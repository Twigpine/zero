//go:build !windows

package tools

import "syscall"

// openNonblocking keeps an open from waiting for the other side of a FIFO. It
// changes nothing for a regular file.
const openNonblocking = syscall.O_NONBLOCK
