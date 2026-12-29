package sandbox

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/testutil"
)

func TestHasSandboxMarkers(t *testing.T) {
	// A single marker does not indicate possible nesting.
	t.Setenv(EnvSandboxBackend, "")
	t.Setenv(EnvSandboxed, "1")
	if hasSandboxMarkers() {
		t.Fatalf("hasSandboxMarkers must be false when only %s=1 is set without %s", EnvSandboxed, EnvSandboxBackend)
	}
	// The backend marker alone (no ZERO_SANDBOXED=1) must not count either.
	t.Setenv(EnvSandboxBackend, string(BackendLinuxBwrap))
	t.Setenv(EnvSandboxed, "")
	if hasSandboxMarkers() {
		t.Fatalf("hasSandboxMarkers must be false when only %s is set", EnvSandboxBackend)
	}
	// Both markers suggest nesting without proving isolation.
	t.Setenv(EnvSandboxed, "1")
	if !hasSandboxMarkers() {
		t.Fatalf("hasSandboxMarkers must be true when both %s=1 and %s are set", EnvSandboxed, EnvSandboxBackend)
	}
	t.Setenv(EnvSandboxed, "0")
	if hasSandboxMarkers() {
		t.Fatalf("hasSandboxMarkers must be false when %s=0", EnvSandboxed)
	}
}

func TestSandboxEnvironmentMarksSandboxed(t *testing.T) {
	env := sandboxEnvironment(DefaultPolicy(), BackendLinuxBwrap, "/home/agent")
	// Both correlated markers must be set: hasSandboxMarkers requires BOTH, so a
	// regression that drops either one would silently break re-entrancy detection.
	wantSandboxed := EnvSandboxed + "=1"
	wantBackend := EnvSandboxBackend + "=" + string(BackendLinuxBwrap)
	var gotSandboxed, gotBackend bool
	for _, entry := range env {
		switch entry {
		case wantSandboxed:
			gotSandboxed = true
		case wantBackend:
			gotBackend = true
		}
	}
	if !gotSandboxed || !gotBackend {
		t.Fatalf("sandboxEnvironment must set %q and %q so a wrapped command is detectable; got %#v", wantSandboxed, wantBackend, env)
	}
}

func TestSandboxEnvironmentPreservesCallerEnv(t *testing.T) {
	env := sandboxEnvironmentForCommand(
		[]string{
			"PATH=/custom/bin",
			"TERM=xterm-256color",
			"HOME=/home/user",
			EnvSandboxed + "=0",
			EnvSandboxBackend + "=other",
		},
		DefaultPolicy(),
		BackendMacOSSeatbelt,
		"",
	)

	for _, want := range []string{
		"TERM=xterm-256color",
		"HOME=/home/user",
		EnvSandboxed + "=1",
		EnvSandboxBackend + "=" + string(BackendMacOSSeatbelt),
		"ZERO_SANDBOX_NETWORK=deny",
	} {
		if !stringSliceContains(env, want) {
			t.Fatalf("sandbox env = %#v, missing %q", env, want)
		}
	}
	path := envListValue(env, "PATH", "")
	if !pathListContains(path, "/custom/bin") {
		t.Fatalf("sandbox PATH = %q, want it to preserve caller path segment /custom/bin", path)
	}
	if stringSliceContains(env, EnvSandboxed+"=0") || stringSliceContains(env, EnvSandboxBackend+"=other") {
		t.Fatalf("sandbox env did not replace stale sandbox markers: %#v", env)
	}
}

func pathListContains(path string, want string) bool {
	for _, entry := range strings.Split(path, ":") {
		if entry == want {
			return true
		}
	}
	return false
}

func isolateMarkerTestDirs(t *testing.T) {
	t.Helper()
	restore, err := testutil.IsolateUserDirs(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := restore(); err != nil {
			t.Error(err)
		}
	})
	temp := t.TempDir()
	for _, key := range []string{"TMPDIR", "TEMP", "TMP"} {
		t.Setenv(key, temp)
	}
}

func TestBuildCommandPlanKeepsNativeWrappingWithInheritedMarkers(t *testing.T) {
	isolateMarkerTestDirs(t)
	root := t.TempDir()
	backends := []Backend{
		{Name: BackendLinuxBwrap, Platform: "linux", Available: true, Executable: "/usr/bin/zero-linux-sandbox"},
		{Name: BackendMacOSSeatbelt, Platform: "darwin", Available: true, Executable: "/usr/bin/sandbox-exec"},
	}
	if runtime.GOOS == "windows" {
		original := windowsSandboxInitialized
		windowsSandboxInitialized = func() bool { return true }
		t.Cleanup(func() { windowsSandboxInitialized = original })
		backends = append(backends, Backend{Name: BackendWindowsRestrictedToken, Platform: "windows", Available: true, Executable: `C:\zero\zero-windows-command-runner.exe`})
	}
	for _, backend := range backends {
		engine := NewEngine(EngineOptions{WorkspaceRoot: root, Policy: DefaultPolicy(), Backend: backend})
		for _, tc := range []struct{ name, flag, marker string }{
			{"absent", "", ""},
			{"flag only", "1", ""},
			{"matching backend", "1", string(backend.Name)},
			{"unknown backend", "1", "unknown"},
		} {
			t.Run(backend.Platform+"/"+tc.name, func(t *testing.T) {
				t.Setenv(EnvSandboxed, tc.flag)
				t.Setenv(EnvSandboxBackend, tc.marker)
				plan, err := engine.BuildCommandPlan(CommandSpec{Name: "echo", Args: []string{"hello"}, Dir: root})
				if err != nil {
					t.Fatal(err)
				}
				defer plan.Cleanup()
				if !plan.Wrapped || plan.Name != backend.Executable || plan.EnforcementLevel != EnforcementNative {
					t.Fatalf("expected native wrapper %q, got %q with enforcement %q", backend.Executable, plan.Name, plan.EnforcementLevel)
				}
			})
		}
	}
}

func TestInheritedMarkersRespectExplicitDenyAndDisabledPolicy(t *testing.T) {
	isolateMarkerTestDirs(t)
	t.Setenv(EnvSandboxed, "1")
	t.Setenv(EnvSandboxBackend, string(BackendLinuxBwrap))
	root := t.TempDir()
	spec := CommandSpec{Name: "echo", Args: []string{"hello"}, Dir: root}
	policy := DefaultPolicy()
	policy.DenyRead = []string{filepath.Join(root, "private")}
	engine := NewEngine(EngineOptions{WorkspaceRoot: root, Policy: policy, Backend: Backend{Name: BackendUnavailable, Platform: "linux"}})
	plan, err := engine.BuildCommandPlan(spec)
	defer plan.Cleanup()
	if err == nil || !strings.Contains(err.Error(), "cannot be enforced") {
		t.Errorf("expected refusal for an unenforceable deny rule, got %v", err)
	}

	disabled := DefaultPolicy()
	disabled.Mode = ModeDisabled
	off := NewEngine(EngineOptions{WorkspaceRoot: root, Policy: disabled, Backend: nativeWrappingBackend})
	direct, err := off.BuildCommandPlan(spec)
	defer direct.Cleanup()
	if err != nil || direct.Wrapped || direct.Name != spec.Name || direct.EnforcementLevel != EnforcementDisabled {
		t.Errorf("explicitly disabled policy: wrapped=%v level=%q err=%v", direct.Wrapped, direct.EnforcementLevel, err)
	}
}
