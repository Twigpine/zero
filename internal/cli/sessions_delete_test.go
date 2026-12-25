package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/sessions"
)

func TestSessionsDelete(t *testing.T) {
	root, _, deps := pruneCLIFixture(t)
	code, stdout, stderr := runPruneCLI(t, deps, "delete", "recent-session", "--dry-run")
	if code != exitSuccess || !strings.Contains(stdout, "Would delete session recent-session") || !pruneSessionExists(t, root, "recent-session") {
		t.Fatalf("dry run: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	code, stdout, stderr = runPruneCLI(t, deps, "delete", "recent-session")
	if code != exitSuccess || !strings.Contains(stdout, "Deleted session recent-session") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if pruneSessionExists(t, root, "recent-session") || !pruneSessionExists(t, root, "old-session") {
		t.Fatal("delete did not remove exactly the session it was given")
	}
}

func TestSessionsDeleteSaysWhyItRefuses(t *testing.T) {
	root, _, deps := pruneCLIFixture(t)
	other := sessions.NewStore(sessions.StoreOptions{RootDir: root})
	if _, err := other.Fork("old-session", sessions.ForkInput{SessionID: "fork"}); err != nil {
		t.Fatal(err)
	}
	other.Release("old-session")
	for _, test := range []struct {
		id, refused, message string
		code                 int
	}{
		{"fork", "open", "is open in a Zero process", exitCrash},
		{"old-session", "has_children", "delete those first: fork", exitCrash},
		{"missing", "not_found", "Zero session missing not found", exitUsage},
	} {
		code, stdout, stderr := runPruneCLI(t, deps, "delete", test.id)
		if code != test.code || stdout != "" || !strings.Contains(stderr, test.message) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", test.id, code, stdout, stderr)
		}
		code, stdout, _ = runPruneCLI(t, deps, "delete", test.id, "--json")
		var report struct {
			SessionID string
			Deleted   bool
			Refused   string
		}
		if err := json.Unmarshal([]byte(stdout), &report); err != nil {
			t.Fatalf("%s: %v in %q", test.id, err, stdout)
		}
		if code != test.code || report.SessionID != test.id || report.Deleted || report.Refused != test.refused {
			t.Errorf("%s --json: exit %d, %+v", test.id, code, report)
		}
	}
}

func TestSessionsDeleteNeedsOneSessionAndItsOwnFlags(t *testing.T) {
	root, _, deps := pruneCLIFixture(t)
	for _, args := range [][]string{
		{"delete"},
		{"delete", "old-session", "recent-session"},
		{"delete", "old-session", "--older-than", "30d"},
		{"delete", "../old-session"},
		{"list", "--dry-run"},
	} {
		if code, stdout, _ := runPruneCLI(t, deps, args...); code != exitUsage || stdout != "" {
			t.Errorf("%v: exit %d, stdout %q, want a usage error", args, code, stdout)
		}
	}
	if !pruneSessionExists(t, root, "old-session") || !pruneSessionExists(t, root, "recent-session") {
		t.Fatal("a refused command removed a session")
	}
}

func TestSessionsDeleteRedactsItsErrors(t *testing.T) {
	_, _, deps := pruneCLIFixture(t)
	code, stdout, stderr := runPruneCLI(t, deps, "delete", "api_key=example-value")
	if code != exitUsage || stdout != "" || !strings.Contains(stderr, "invalid zero session id") || strings.Contains(stderr, "example-value") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}
