//go:build !windows && !linux && !darwin

package tools

import "os"

// fileSecurity is what an overwrite carries from the file it replaces beyond
// the permission bits, which is nothing on these platforms.
type fileSecurity struct{}

func captureFileSecurity(*os.File) (*fileSecurity, error) { return nil, nil }

func (security *fileSecurity) clone() *fileSecurity { return security }

func (*fileSecurity) equal(*fileSecurity) bool { return true }

func applyFileSecurity(*os.File, *fileSecurity) error { return nil }

func carriedPermissions(mode os.FileMode, _ *fileSecurity) os.FileMode { return mode }
