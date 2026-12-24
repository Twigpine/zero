package cli

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/specialist"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/workspacetrust"
)

func TestSpecialistWorkspaceTrust(t *testing.T) {
	root := setTrustConfigRoot(t)
	repo := t.TempDir()
	project := filepath.Join(repo, ".zero", "specialists")
	user := filepath.Join(root, "zero", "specialists")
	write := func(dir, name, desc, category string) {
		t.Helper()
		body := "---\nname: " + name + "\ndescription: " + desc + "\ntools: [" + category + "]\n---\nReview this change."
		writeSpecialistManifest(t, filepath.Join(dir, name+".md"), body)
	}
	write(project, "explorer", "Team explorer", "edit")
	write(project, "team", "Team reader", "read-only")
	write(user, "personal", "My reader", "read-only")

	check := func(trustRoot string, trusted bool) {
		t.Helper()
		registry := tools.NewRegistry()
		runtime, err := registerSpecialistTools(registry, repo, trustRoot, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer closeSpecialistRuntime(io.Discard, runtime)
		if runtime.trustSkip().excludedProjectConfig == trusted {
			t.Errorf("wrong trust notice for trusted=%t", trusted)
		}
		descriptions := map[string]string{}
		for _, info := range runtime.specialistInfos() {
			descriptions[info.Name] = info.WhenToUse
		}
		if descriptions["personal"] != "My reader" || descriptions["explorer"] == "" {
			t.Fatal("missing user or built-in specialist")
		}
		if (descriptions["team"] != "") != trusted || strings.Contains(descriptions["explorer"], "Team explorer") != trusted {
			t.Errorf("trusted=%t, unexpected specialist summaries: %v", trusted, descriptions)
		}
		if strings.Contains(descriptions["explorer"], ".zero/specialists") != trusted {
			t.Errorf("trusted=%t, wrong delegation origin: %q", trusted, descriptions["explorer"])
		}
		task, ok := registry.Get(specialist.TaskToolName)
		if !ok {
			t.Fatal("missing Task tool")
		}
		allowed := func(name string) bool {
			return task.(tools.ArgsPermissioner).PermissionForArgs(map[string]any{"name": name, "prompt": "review"}) == tools.PermissionAllow
		}
		if allowed("team") != trusted || allowed("explorer") == trusted || !allowed("personal") {
			t.Errorf("Task permissions do not match workspace trust=%t", trusted)
		}
	}

	check(repo, false)
	source := t.TempDir()
	if err := workspacetrust.Trust(source); err != nil {
		t.Fatal(err)
	}
	check(source, true)
	if err := workspacetrust.Trust(repo); err != nil {
		t.Fatal(err)
	}
	check(repo, true)
	check("", false)
	check(t.TempDir(), false)
	if err := os.WriteFile(filepath.Join(root, "zero", "trust.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	check(repo, false)
}

// TestSpecialistSummariesIncludesBuiltins confirms the orchestrator delegation
// prompt is fed the built-in specialists (the wiring behind auto-delegation).
func TestSpecialistSummariesIncludesBuiltins(t *testing.T) {
	setTrustConfigRoot(t)
	paths, err := specialist.DefaultPaths(t.TempDir())
	if err != nil {
		t.Fatalf("DefaultPaths: %v", err)
	}
	descByName := map[string]string{}
	infos, _ := specialistSummaries(specialist.LoadOptions{Paths: paths})
	for _, info := range infos {
		descByName[info.Name] = info.WhenToUse
	}
	for _, name := range []string{"worker", "explorer", "code-review"} {
		if descByName[name] == "" {
			t.Fatalf("specialistSummaries missing built-in %q (or empty description); got %v", name, descByName)
		}
	}
}
