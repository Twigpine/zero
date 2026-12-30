package installtest

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// A release run must build only the revision it was started at, and must not
// take build inputs from the Actions cache. Otherwise a run started from main
// could execute another commit and poison the cache that release builds restore.
func TestReleaseWorkflowBuildsOnlyItsOwnRevision(t *testing.T) {
	var workflow struct {
		On struct {
			Dispatch struct {
				Inputs map[string]yaml.Node
			} `yaml:"workflow_dispatch"`
		}
		Jobs map[string]struct {
			Steps []struct {
				Name, Uses string
				With       map[string]string
			}
		}
	}
	if err := yaml.Unmarshal([]byte(readRepoText(t, ".github/workflows/release-artifacts.yml")), &workflow); err != nil {
		t.Fatal(err)
	}
	if _, ok := workflow.On.Dispatch.Inputs["ref"]; ok {
		t.Error("workflow_dispatch must not accept a ref input")
	}
	var checkouts, setups int
	for jobName, job := range workflow.Jobs {
		for _, step := range job.Steps {
			action, _, _ := strings.Cut(step.Uses, "@")
			switch action {
			case "actions/checkout":
				checkouts++
				for _, key := range []string{"ref", "repository"} {
					if value, ok := step.With[key]; ok {
						t.Errorf("%s: step %q must not set %s (got %q)", jobName, step.Name, key, value)
					}
				}
			case "actions/setup-go":
				setups++
				// setup-go caches by default, so the opt-out must be explicit.
				if got := step.With["cache"]; got != "false" {
					t.Errorf("%s: step %q must set cache: false (got %q)", jobName, step.Name, got)
				}
			case "actions/cache", "actions/cache/restore", "actions/cache/save":
				t.Errorf("%s: step %q must not use the Actions cache", jobName, step.Name)
			}
		}
	}
	if checkouts == 0 || setups == 0 {
		t.Fatalf("found %d checkout and %d setup-go steps, want at least one of each", checkouts, setups)
	}
}
