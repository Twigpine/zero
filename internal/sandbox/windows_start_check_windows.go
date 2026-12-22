//go:build windows

package sandbox

import (
	"context"
	"os"
	"os/exec"
	"syscall"
)

// windowsStartCheckSID stands in for the workspace ID that a real sandboxed
// command carries. No permission entry names it, so it opens nothing.
const windowsStartCheckSID = "S-1-5-21-0-0-0-0"

// StartsInWindowsSandbox reports whether the program at path starts and exits
// with 0 under the token that every sandboxed command gets. A program can work
// for the user and still not start there: Windows PowerShell 5.1 stops with
// "Starting the CLR failed with HRESULT 80070005", because it creates objects
// at startup that the token may not create.
//
// The error is set when the check gave no answer, also because ctx ended before
// the program did.
func StartsInWindowsSandbox(ctx context.Context, path string, args ...string) (bool, error) {
	token, err := createWindowsRestrictedTokenForCapabilitySIDs([]string{windowsStartCheckSID}, true)
	if err != nil {
		return false, err
	}
	defer token.Close()
	command := exec.CommandContext(ctx, path, args...)
	// With a token and no environment, os/exec asks Windows for the user's
	// default one. A sandboxed command gets this process's environment.
	command.Env = os.Environ()
	command.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token)}
	err = command.Run()
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return err == nil, nil
}
