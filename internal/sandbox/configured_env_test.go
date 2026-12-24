package sandbox

import (
	"slices"
	"strings"
	"testing"
)

// Values set for one command reach it on every backend, under a filtered name
// too, and an inherited value of the same name does not come along.
func TestCommandPlanKeepsConfiguredEnv(t *testing.T) {
	workspace := t.TempDir()
	windowsProfile := func(policy Policy) PermissionProfile {
		profile := PermissionProfileFromPolicy(workspace, policy, nil)
		profile.FileSystem.DenyRead = nil // not supported by the Windows runner
		return profile
	}
	for name, test := range map[string]struct {
		mode    PolicyMode
		backend Backend
	}{
		"direct":  {ModeDisabled, Backend{}},
		"linux":   {ModeEnforce, Backend{Name: BackendLinuxBwrap, Available: true, Executable: "/usr/bin/zero-linux-sandbox", Platform: "linux"}},
		"macos":   {ModeEnforce, Backend{Name: BackendMacOSSeatbelt, Available: true, Executable: "/usr/bin/sandbox-exec", Platform: "darwin"}},
		"windows": {ModeEnforce, Backend{Name: BackendWindowsRestrictedToken, Available: true, Executable: `C:\zero\zero-windows-command-runner.exe`, Platform: "windows"}},
	} {
		t.Run(name, func(t *testing.T) {
			policy := DefaultPolicy()
			policy.Mode = test.mode
			spec := CommandSpec{
				Name: "server",
				Dir:  workspace,
				Env: []string{
					"PATH=/usr/bin", "NOTES_API_KEY=inherited", "OTHER_TOKEN=inherited", "ACME_AUTH=inherited", "ZERO_SANDBOXED=0",
				},
				ConfiguredEnv:    []string{"NOTES_API_KEY=configured", "ACME_AUTH=configured", "--MODE=configured", "ZERO_SANDBOXED=0"},
				sensitiveEnvKeys: []string{"ACME_AUTH"},
			}
			var plan CommandPlan
			var err error
			if name == "windows" {
				plan, err = NewSandboxManager(SandboxManagerOptions{GOOS: "windows", Backend: test.backend}).BuildCommandPlan(SandboxManagerRequest{
					WorkspaceRoot: workspace, Command: spec, Policy: policy, Profile: windowsProfile(policy),
					Preference: SandboxPreferenceAuto, ValidateExecution: true,
				})
			} else {
				engine := NewEngine(EngineOptions{WorkspaceRoot: workspace, Policy: policy, Backend: test.backend, SensitiveEnvKeys: []string{"ACME_AUTH"}})
				plan, err = engine.BuildCommandPlan(spec)
			}
			if err != nil {
				t.Fatalf("BuildCommandPlan: %v", err)
			}
			defer plan.Cleanup()

			for _, want := range []string{"NOTES_API_KEY=configured", "ACME_AUTH=configured"} {
				if !slices.Contains(plan.Env, want) {
					t.Errorf("environment has no %s: %v", want, plan.Env)
				}
			}
			if strings.Contains(strings.Join(plan.Env, "\n"), "=inherited") {
				t.Errorf("an inherited credential reached the command: %v", plan.Env)
			}
			if plan.Wrapped && envListValue(plan.Env, EnvSandboxed, "") != "1" {
				t.Errorf("a configured entry replaced the sandbox marker: %v", plan.Env)
			}
			// Other programs can read the arguments of a process.
			if strings.Contains(strings.Join(plan.Args, "\n"), "configured") {
				t.Errorf("a configured value is in the arguments: %v", plan.Args)
			}
			if name != "windows" {
				return
			}
			// The runner is started with plan.Env and hands the values on from there.
			for _, entry := range plan.Env {
				key, value, _ := strings.Cut(entry, "=")
				t.Setenv(key, value)
			}
			config, err := ParseWindowsSandboxCommandArgs(plan.Args)
			if err != nil {
				t.Fatalf("ParseWindowsSandboxCommandArgs: %v", err)
			}
			if config.Env["NOTES_API_KEY"] != "configured" || config.Env["ACME_AUTH"] != "configured" || config.Env["--MODE"] != "configured" || config.Env[EnvSandboxed] != "1" {
				t.Errorf("runner environment = %v, want the configured values and the marker", config.Env)
			}
		})
	}
}
