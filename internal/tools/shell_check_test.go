package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// Finding the shell on Windows starts PowerShell, which can take as long as the
// rest of the startup. A program that lists the shell tools must not start it
// before something asks for the shell, and not more than once.
func TestShellToolsStartPowerShellOnceAndOnlyWhenAsked(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only Windows starts PowerShell")
	}
	const dirEnv = "ZERO_TEST_POWERSHELL_DIR"
	dir := os.Getenv(dirEnv)
	if dir == "" {
		// The shell is kept for the life of the process, and other tests ask for
		// it too, so the check needs a process of its own.
		dir = t.TempDir()
		script := "@echo started>>\"%~dp0started\"\r\n@exit /b 0\r\n"
		if err := os.WriteFile(filepath.Join(dir, "pwsh.bat"), []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
		command := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
		command.Env = append(os.Environ(), dirEnv+"="+dir, "PATH="+dir, "PATHEXT=.COM;.EXE;.BAT")
		output, err := command.CombinedOutput()
		if err != nil || !strings.Contains(string(output), "--- PASS: "+t.Name()) {
			t.Fatalf("%v\n%s", err, output)
		}
		return
	}

	// A check under the sandbox token cannot write here, so it is not counted.
	started := func() int {
		data, err := os.ReadFile(filepath.Join(dir, "started"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return strings.Count(string(data), "started")
	}
	registry := NewRegistry()
	for _, tool := range CoreShellToolsScoped(dir, nil) {
		registry.Register(tool)
	}
	UseHostShell(registry)
	if count := started(); count != 0 {
		t.Errorf("PowerShell starts before anything asked for the shell: %d, want 0", count)
	}
	for _, tool := range registry.All() {
		if tool.Name() != WriteStdinToolName && !strings.Contains(tool.Description(), "Uses PowerShell syntax") {
			t.Errorf("%s does not name the shell: %q", tool.Name(), tool.Description())
		}
	}
	bash, _ := registry.Get("bash")
	if description := bash.Parameters().Properties["command"].Description; !strings.Contains(description, "Uses PowerShell syntax") {
		t.Errorf("bash does not name the shell in its command argument: %q", description)
	}
	if guidance := ShellEnvironmentGuidance(registry); !strings.Contains(guidance, "Shell syntax: PowerShell") {
		t.Errorf("the prompt does not name the shell: %q", guidance)
	}
	if executable, _ := HostShellCommand("exit 0"); executable != filepath.Join(dir, "pwsh.bat") {
		t.Errorf("the shell is %q, want the one in %q", executable, dir)
	}
	if count := started(); count != 1 {
		t.Errorf("PowerShell starts to find one shell: %d, want 1", count)
	}
}

// The check in the background is the one for the shell the tools really use, and
// whoever needs the answer gets it from that check instead of starting another.
func TestStartShellCheckAnswersForTheShellInUse(t *testing.T) {
	for _, hostOnly := range []bool{false, true} {
		var sandboxChecks, hostChecks atomic.Int32
		var over atomic.Bool
		running, finish := make(chan struct{}), make(chan struct{})
		check := func(count *atomic.Int32, syntax string) func() shellRuntime {
			return sync.OnceValue(func() shellRuntime {
				count.Add(1)
				close(running)
				<-finish
				over.Store(true)
				return shellRuntime{GOOS: "windows", Kind: shellKindCmd, Syntax: syntax}
			})
		}
		oldSandbox, oldHost := sandboxShell, hostShell
		t.Cleanup(func() { sandboxShell, hostShell = oldSandbox, oldHost })
		sandboxShell, hostShell = check(&sandboxChecks, "sandbox-shell"), check(&hostChecks, "host-shell")

		registry := NewRegistry()
		for _, tool := range CoreShellToolsScoped(t.TempDir(), nil) {
			registry.Register(tool)
		}
		want, wantSandbox, wantHost := "Uses sandbox-shell syntax", int32(1), int32(0)
		if hostOnly {
			UseHostShell(registry)
			want, wantSandbox, wantHost = "Uses host-shell syntax", 0, 1
		}
		wait := StartShellCheck(registry)
		<-running
		descriptions := make(chan string)
		names := []string{ExecCommandToolName, "bash"}
		for _, name := range names {
			tool, _ := registry.Get(name)
			go func() { descriptions <- tool.Description() }()
		}
		close(finish)
		wait()
		if !over.Load() {
			t.Error("the check was still running after the wait for it")
		}
		for range names {
			if description := <-descriptions; !strings.Contains(description, want) {
				t.Errorf("a description does not say %q: %q", want, description)
			}
		}
		if sandbox, host := sandboxChecks.Load(), hostChecks.Load(); sandbox != wantSandbox || host != wantHost {
			t.Errorf("host shell only: %v: %d checks for the sandbox and %d for the host, want %d and %d", hostOnly, sandbox, host, wantSandbox, wantHost)
		}
	}
}
