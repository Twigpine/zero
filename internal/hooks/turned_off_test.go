package hooks

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadConfigWithABrokenHook(t *testing.T) {
	const (
		missing  = ""
		broken   = `"hooks":[{"id":"check","event":"beforeTool"}]`
		valid    = `"hooks":[{"id":"check","event":"beforeTool","command":"git"}]`
		notAList = `"hooks":"check"`
	)
	for _, tc := range []struct {
		name, user, project string
		wantField           string // empty: no error
	}{
		{"on", `{` + broken + `}`, missing, "hooks.0.command: "},
		{"turned off in the same file", `{"enabled":false,` + broken + `}`, missing, ""},
		{"hooks is not a list, turned off", `{"enabled":false,` + notAList + `}`, missing, ""},
		{"project turns it on again", `{"enabled":false,` + broken + `}`, `{"enabled":true,` + valid + `}`, "hooks.0.command: "},
		{"broken project turns it on again", `{"enabled":false,` + valid + `}`, `{"enabled":true,` + broken + `}`, "hooks.0.command: "},
		{"project turns hooks off", `{` + broken + `}`, `{"enabled":false}`, ""},
		{"broken project turns hooks off", `{` + valid + `}`, `{"enabled":false,` + broken + `}`, ""},
		{"project says nothing", `{"enabled":false,` + broken + `}`, `{` + valid + `}`, ""},
		{"enabled is not a boolean", `{"enabled":"false",` + valid + `}`, `{"enabled":false}`, "enabled: "},
		{"not an object", `[]`, `{"enabled":false}`, "JSON object"},
		{"not JSON", `{"enabled":false,`, `{"enabled":false}`, "unexpected end"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			user, project := filepath.Join(dir, "user.json"), filepath.Join(dir, "project.json")
			for path, content := range map[string]string{user: tc.user, project: tc.project} {
				if content == missing {
					continue
				}
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			result, err := LoadConfig(LoadOptions{Cwd: dir, UserConfigPath: user, ProjectConfigPath: project})
			if len(result.Diagnostics) == 0 {
				t.Error("the broken file is not in the diagnostics")
			}
			if !result.Incomplete() {
				t.Error("the result does not say that something was left out")
			}
			if tc.wantField != "" {
				if !errors.Is(err, ErrInvalidConfig) || !strings.Contains(err.Error(), tc.wantField) {
					t.Fatalf("err = %v, want one with %q", err, tc.wantField)
				}
				return
			}
			if err != nil {
				t.Fatalf("hooks are off, but loading failed: %v", err)
			}
			if result.Config.Enabled {
				t.Error("hooks are on, want off")
			}
			if selected := Select(result.Config, SelectInput{Event: EventBeforeTool, ToolName: "bash"}); len(selected) != 0 {
				t.Errorf("hooks are off, but %v would run", selected)
			}
		})
	}
}

// A command that edits the file must still refuse it, or it would write the
// file back without the hooks that it could not read.
func TestStoreRefusesABrokenHookWhileHooksAreOff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hooks.json")
	content := `{"enabled":false,"hooks":[{"id":"check","event":"beforeTool"}]}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewConfigStore(StoreOptions{ConfigPath: path})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Upsert(Definition{ID: "new", Event: EventAfterTool, Command: "git", Enabled: true}); err == nil || !strings.Contains(err.Error(), "hooks.0.command") {
		t.Fatalf("Upsert error = %v, want one that names the field", err)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != content {
		t.Fatalf("the file changed: %q, %v", after, err)
	}
}
