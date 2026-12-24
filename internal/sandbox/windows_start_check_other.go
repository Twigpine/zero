//go:build !windows

package sandbox

import (
	"context"
	"errors"
)

// StartsInWindowsSandbox is only available on Windows.
func StartsInWindowsSandbox(context.Context, string, ...string) (bool, error) {
	return false, errors.New("the Windows sandbox is only available on Windows")
}
