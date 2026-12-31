package tools

import (
	"errors"
	"io"
	"io/fs"
	"os"
)

var errNotFile = errors.New("it is a pipe, a socket or a device, and not a file")

// notFileModes are the kinds of entries that have no contents to read to an end.
// ModeIrregular is not one of them, because Windows reports it for some files.
const notFileModes = fs.ModeNamedPipe | fs.ModeSocket | fs.ModeDevice | fs.ModeCharDevice

// checkIsFile refuses pipes, sockets and devices. It has to be asked before the
// path is opened: opening a named pipe waits until something writes to it, and
// neither a deadline nor a cancelled run ends that wait.
func checkIsFile(path string, info os.FileInfo) error {
	if info.Mode()&notFileModes != 0 {
		return &fs.PathError{Op: "open", Path: path, Err: errNotFile}
	}
	return nil
}

// openFile is os.Open for paths that a tool was given or found.
func openFile(path string) (*os.File, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if err := checkIsFile(path, info); err != nil {
		return nil, err
	}
	return os.Open(path)
}

// readFile is os.ReadFile for paths that a tool was given or found.
func readFile(path string) ([]byte, error) {
	file, err := openFile(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(file)
}
