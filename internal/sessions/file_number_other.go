//go:build !windows

package sessions

// keepsFileNumbersApart is false here: a new file often gets the number of the one
// it replaced. Tests replace it.
var keepsFileNumbersApart = func(string) bool { return false }
