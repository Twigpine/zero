//go:build windows

package sandbox

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Temporary: shows on the CI machine what each PowerShell says under the
// sandbox's token. It fails so that the output is printed.
func TestZZShellStart(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TEMP", temp)
	t.Setenv("TMP", temp)
	t.Logf("elevated=%v", windows.GetCurrentProcessToken().IsElevated())

	report := func(name string, out []byte, err error, took time.Duration) {
		text := strings.ReplaceAll(string(out), "\x00", "")
		if len(text) > 1800 {
			text = text[:1800]
		}
		t.Logf("%-46s %v err=%v out=%q", name, took.Round(time.Millisecond), err, text)
	}
	underToken := func(name, path string, writeRestricted bool, extraEnv []string, args ...string) {
		token, err := createWindowsRestrictedTokenForCapabilitySIDs([]string{windowsStartCheckSID}, writeRestricted)
		if err != nil {
			t.Logf("%s: token: %v", name, err)
			return
		}
		defer token.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, path, args...)
		command.Env = append(os.Environ(), extraEnv...)
		command.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token)}
		start := time.Now()
		out, err := command.CombinedOutput()
		report(name, out, err, time.Since(start))
	}
	throughRunner := func(name, path string, extraEnv map[string]string, args ...string) {
		root := t.TempDir()
		env := map[string]string{}
		for _, entry := range os.Environ() {
			if key, value, ok := strings.Cut(entry, "="); ok && key != "" {
				env[key] = value
			}
		}
		for key, value := range extraEnv {
			env[key] = value
		}
		out, err := os.Create(filepath.Join(t.TempDir(), "out"))
		if err != nil {
			t.Fatal(err)
		}
		input, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		stdin, stdout, stderr := os.Stdin, os.Stdout, os.Stderr
		os.Stdin, os.Stdout, os.Stderr = input, out, out
		var problems bytes.Buffer
		start := time.Now()
		code := runWindowsSandboxCommand(WindowsSandboxCommandConfig{
			SandboxHome:    filepath.Join(root, "home"),
			CommandCWD:     root,
			WorkspaceRoots: []string{root},
			PermissionProfile: PermissionProfile{
				FileSystem: FileSystemPolicy{
					Kind:                 FileSystemRestricted,
					ReadRoots:            []string{root},
					WriteRoots:           []WritableRoot{{Root: root}},
					IncludePlatformRoots: true,
					AllowTemp:            true,
				},
				Network: NetworkPolicy{Mode: NetworkAllow},
			},
			Env:          env,
			SandboxLevel: WindowsSandboxLevelUnelevated,
			Command:      append([]string{path}, args...),
		}, &problems)
		took := time.Since(start)
		os.Stdin, os.Stdout, os.Stderr = stdin, stdout, stderr
		_ = input.Close()
		_ = out.Close()
		text, _ := os.ReadFile(out.Name())
		t.Logf("exit code %d", code)
		report(name, append(text, problems.Bytes()...), nil, took)
	}

	probe := []string{"-NoLogo", "-NoProfile", "-Command", "exit 0"}
	echo := []string{"-NoLogo", "-NoProfile", "-Command", "Write-Output hi"}
	for _, name := range []string{"cmd.exe", "powershell.exe", "pwsh.exe"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Logf("%s: %v", name, err)
			continue
		}
		if name == "cmd.exe" {
			throughRunner("runner cmd", path, nil, "/d", "/c", "echo hi")
			continue
		}
		underToken("token probe "+name, path, true, nil, probe...)
		underToken("token echo "+name, path, true, nil, echo...)
		underToken("token with Everyone "+name, path, false, nil, echo...)
		throughRunner("runner echo "+name, path, nil, echo...)
		if name != "pwsh.exe" {
			continue
		}
		underToken("token -Version", path, true, nil, "-Version")
		for _, env := range []string{"DOTNET_EnableDiagnostics=0", "POWERSHELL_DIAGNOSTICS_OPTOUT=1", "POWERSHELL_TELEMETRY_OPTOUT=1", "DOTNET_EnableWriteXorExecute=0", "DOTNET_TieredCompilation=0"} {
			underToken("token "+env, path, true, []string{env}, echo...)
			key, value, _ := strings.Cut(env, "=")
			throughRunner("runner "+env, path, map[string]string{key: value}, echo...)
		}
		plain := exec.Command(path, "-NoLogo", "-NoProfile", "-Command", "$PSVersionTable | Out-String")
		out, err := plain.CombinedOutput()
		report("without the sandbox", out, err, 0)
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Error("printed for diagnosis")
	}
}
