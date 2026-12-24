package fsutil

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"testing"
)

func TestRenameWithRetryRetriesOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("RenameWithRetry only retries on Windows")
	}
	var attempts int
	err := RenameWithRetry("src", "dst", func(src, dst string) error {
		attempts++
		switch attempts {
		case 1:
			return syscall.Errno(32) // ERROR_SHARING_VIOLATION
		case 2:
			return syscall.Errno(33) // ERROR_LOCK_VIOLATION
		default:
			return nil
		}
	})
	if err != nil {
		t.Fatalf("expected success after retries, got: %v", err)
	}
	if attempts != 3 {
		t.Errorf("expected 3 attempts, got %d", attempts)
	}
}

func TestRenameWithRetryNonRetryableError(t *testing.T) {
	sentinel := errors.New("disk on fire")
	var attempts int
	err := RenameWithRetry("src", "dst", func(src, dst string) error {
		attempts++
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error, got: %v", err)
	}
	if attempts != 1 {
		t.Errorf("expected only 1 attempt for non-retryable error, got %d", attempts)
	}
}

func TestReadFileWithRetry(t *testing.T) {
	broken := errors.New("disk on fire")
	inUse, denied := error(syscall.Errno(32)), error(syscall.Errno(5))
	if runtime.GOOS != "windows" {
		inUse, denied = nil, nil
	}
	for _, tc := range []struct {
		name    string
		answers []error
		want    error
		reads   int
	}{
		{"at once", []error{nil}, nil, 1},
		{"after a replacement", []error{inUse, denied, nil}, nil, map[bool]int{true: 3, false: 1}[runtime.GOOS == "windows"]},
		{"another error", []error{broken, nil}, broken, 1},
		{"missing", []error{syscall.ENOENT, nil}, syscall.ENOENT, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			content, err := ReadFileWithRetry("file", func(string) ([]byte, error) {
				reads++
				return []byte("text"), tc.answers[reads-1]
			})
			if !errors.Is(err, tc.want) || string(content) != "text" || reads != tc.reads {
				t.Fatalf("got %q, %v after %d reads, want %v after %d", content, err, reads, tc.want, tc.reads)
			}
		})
	}
	if runtime.GOOS != "windows" {
		return
	}
	reads := 0
	if _, err := ReadFileWithRetry("file", func(string) ([]byte, error) { reads++; return nil, inUse }); !errors.Is(err, inUse) || reads != 10 {
		t.Fatalf("a file that stays in use: %v after %d reads, want the error after 10", err, reads)
	}
}

// Errno 32 and 33 are EPIPE and EDOM on Unix, so only Windows may classify them.
func TestIsSharingOrLockViolation(t *testing.T) {
	onWindows := runtime.GOOS == "windows"
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{syscall.Errno(32), onWindows},
		{fmt.Errorf("wrapped: %w", syscall.Errno(33)), onWindows},
		{syscall.Errno(5), false}, // ERROR_ACCESS_DENIED
		{errors.New("other"), false},
		{nil, false},
	} {
		if got := IsSharingOrLockViolation(tc.err); got != tc.want {
			t.Errorf("IsSharingOrLockViolation(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}
