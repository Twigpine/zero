package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// deniedByUser returns an engine whose approvals file says that bash must never
// run, in a mode that asks for nothing else.
func deniedByUser(t *testing.T) (*Engine, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sandbox-grants.json")
	store, err := NewGrantStore(StoreOptions{FilePath: path})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Grant(GrantInput{ToolName: "bash", Decision: GrantDeny}); err != nil {
		t.Fatal(err)
	}
	return NewEngine(EngineOptions{WorkspaceRoot: t.TempDir(), Policy: DefaultPolicy(), Store: store}), path
}

func evaluateUnasked(engine *Engine, tool string) Decision {
	return engine.Evaluate(context.Background(), Request{
		ToolName:       tool,
		SideEffect:     SideEffectShell,
		Permission:     PermissionPrompt,
		PermissionMode: PermissionFullAuto,
		Args:           map[string]any{"command": "echo hi"},
	})
}

// A saved "deny" must not turn into a run because the file it is in cannot be
// read.
func TestEvaluateRefusesWhenSavedApprovalsCannotBeRead(t *testing.T) {
	for _, test := range []struct {
		name  string
		spoil func(t *testing.T, path string)
	}{
		{"damaged", func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte(`{"schemaVersion": 3, "grants": {`), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"not a file", func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			engine, path := deniedByUser(t)
			if decision := evaluateUnasked(engine, "bash"); decision.Action != ActionDeny || !decision.GrantMatched {
				t.Fatalf("precondition: the saved deny does not work: %+v", decision)
			}
			test.spoil(t, path)
			decision := evaluateUnasked(engine, "bash")
			if decision.Action != ActionDeny {
				t.Fatalf("action = %q, want the call refused", decision.Action)
			}
			if !strings.Contains(decision.Reason, "saved approvals could not be read") || !strings.Contains(decision.Reason, filepath.Base(path)) {
				t.Errorf("reason = %q, want it to name the approvals file", decision.Reason)
			}
		})
	}
}

func TestEvaluateRunsWithoutSavedApprovals(t *testing.T) {
	engine, path := deniedByUser(t)
	// The store refuses such a name, so there cannot be a saved deny for it.
	if decision := evaluateUnasked(engine, "odd name"); decision.Action != ActionAllow {
		t.Errorf("a tool with an unusual name: action = %q, %s", decision.Action, decision.Reason)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if decision := evaluateUnasked(engine, "bash"); decision.Action != ActionAllow {
		t.Errorf("no approvals file: action = %q, %s", decision.Action, decision.Reason)
	}
}
