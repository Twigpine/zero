package tools

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/Twigpine/zero/internal/sandbox"
)

// This file is the mandatory, engine-independent half of the daemon-token
// boundary for direct file tools. Registry.Run and RunWithOptions without a
// sandbox engine never reach Engine.Evaluate, so the tools must enforce the
// process-owned credential set themselves.
//
// Reads open through an os.Root tied to the selected workspace/scope root, then
// compare metadata from that same handle with the protected credential set.
// Writes open through the same root, verify the opened identity before the file
// is replaced, and exclusively create new files. Consequently path resolution
// cannot be redirected to the token between authorization and use.

// protectedReadOpen opens path through the workspace root and verifies the
// identity obtained from that same handle before any content is consumed. Like
// protectedRootRead it refuses folders, pipes, sockets and devices, and does not
// wait on a FIFO.
func protectedReadOpen(path, workspaceRoot string) (*os.File, os.FileInfo, error) {
	rootPath, relative, err := rootedPathWithin([]string{workspaceRoot}, path)
	if err != nil {
		// Explicitly granted extra roots and spill files have already passed their
		// own canonical containment checks. Bind their final lookup to the
		// canonical parent rather than falling back to an unrestricted os.Open.
		rootPath = filepath.Dir(path)
		relative = filepath.Base(path)
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, nil, err
	}
	file, err := root.OpenFile(relative, os.O_RDONLY|openNonblocking, 0)
	closeErr := root.Close()
	if err != nil {
		return nil, nil, err
	}
	if closeErr != nil {
		file.Close()
		return nil, nil, closeErr
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	exclusions := sandbox.ProtectedCredentialExclusions(workspaceRoot)
	if exclusions.FileHandleExcluded(path, file, info) {
		file.Close()
		return nil, nil, protectedCredentialErr(path, "readable")
	}
	if info.IsDir() {
		file.Close()
		return nil, nil, fmt.Errorf("%s is a directory", path)
	}
	if err := checkIsFile(path, info); err != nil {
		file.Close()
		return nil, nil, err
	}
	return file, info, nil
}

// ProtectedReadOpen opens path through a rooted handle and rejects any handle
// whose identity belongs to a protected credential. Callers must read from the
// returned handle rather than reopening path.
func ProtectedReadOpen(path, workspaceRoot string) (*os.File, os.FileInfo, error) {
	return protectedReadOpen(path, workspaceRoot)
}

// protectedRootRead is the equivalent for callers that already hold the root,
// notably structured and staged unified patches.
//
// Folders, pipes, sockets and devices are refused. The open does not wait, so a
// FIFO put in the file's place does not hold up the tool call.
func protectedRootRead(root *os.Root, relative, absolute, workspaceRoot string) (*os.File, os.FileInfo, error) {
	file, err := root.OpenFile(relative, os.O_RDONLY|openNonblocking, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	exclusions := sandbox.ProtectedCredentialExclusions(workspaceRoot)
	if exclusions.FileHandleExcluded(absolute, file, info) {
		file.Close()
		return nil, nil, protectedCredentialErr(absolute, "readable")
	}
	if info.IsDir() {
		file.Close()
		return nil, nil, fmt.Errorf("%s is a directory", relative)
	}
	if err := checkIsFile(relative, info); err != nil {
		file.Close()
		return nil, nil, err
	}
	return file, info, nil
}

// protectedMutationDenied is the early, lexical refusal. Existing files are
// checked again from the handle that commitRootedFileContents opens, closing a
// swap race.
func protectedMutationDenied(path, workspaceRoot string) error {
	exclusions := sandbox.ProtectedCredentialExclusions(workspaceRoot)
	if exclusions.PathExcluded(path) {
		return protectedCredentialErr(path, "writable")
	}
	return nil
}

func protectedCredentialErr(path, verb string) error {
	return &protectedCredentialError{path: path, verb: verb}
}

// protectedCredentialError is its own type so that a tool which can go on after
// an ordinary read error still stops at the token.
type protectedCredentialError struct{ path, verb string }

func (err *protectedCredentialError) Error() string {
	return fmt.Sprintf("%s holds the remote bridge token and is never %s", err.path, err.verb)
}
