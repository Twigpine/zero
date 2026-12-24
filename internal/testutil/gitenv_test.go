package testutil

import (
	"os"
	"testing"
)

func TestClearGitLocationLastsForOneTest(t *testing.T) {
	t.Setenv("GIT_DIR", "elsewhere")
	t.Run("cleared", func(t *testing.T) {
		ClearGitLocation(t)
		if value, ok := os.LookupEnv("GIT_DIR"); ok {
			t.Errorf("GIT_DIR is still set to %q", value)
		}
	})
	if got := os.Getenv("GIT_DIR"); got != "elsewhere" {
		t.Errorf("GIT_DIR is %q after the test, want the old value back", got)
	}
}
