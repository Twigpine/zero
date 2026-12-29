//go:build windows

package sandbox

import "testing"

// Another session that saves an approval has the file for a moment. The saved
// deny still has to be found, and saving must not fail either.
func TestSavedApprovalsInUseAreWaitedFor(t *testing.T) {
	engine, path := deniedByUser(t)
	holdFile(t, path)
	if decision := evaluateUnasked(engine, "bash"); !decision.GrantMatched {
		t.Errorf("the saved deny was not found: %+v", decision)
	}
	state, err := engine.store.readState()
	if err != nil {
		t.Fatal(err)
	}
	holdFile(t, path)
	if err := engine.store.writeState(state); err != nil {
		t.Errorf("save approvals: %v", err)
	}
}
