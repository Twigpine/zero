package testutil

import (
	"os"
	"testing"
)

// ClearGitLocation removes, for one test, the variables that make git use a
// given repository instead of the one it is started in. Git exports them to its
// hooks, so without this a test run from a hook would init, add and commit in
// the developer's own repository, also with "git -C dir".
func ClearGitLocation(t testing.TB) {
	t.Helper()
	for _, name := range []string{
		"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR",
		"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_PREFIX",
	} {
		t.Setenv(name, "") // puts the old value back after the test
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}
