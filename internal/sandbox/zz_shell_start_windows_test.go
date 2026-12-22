//go:build windows

package sandbox

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
		if len(text) > 260 {
			text = text[:260]
		}
		t.Logf("%-46s %v err=%v out=%q", name, took.Round(time.Millisecond), err, text)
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

	echo := []string{"-NoLogo", "-NoProfile", "-Command", "Write-Output hi"}
	for _, extra := range [][]string{nil, {"S-1-1-0"}} {
		zzExtraSIDs = extra
		t.Logf("######## extra %v", extra)
		for _, name := range []string{"powershell.exe", "pwsh.exe"} {
			path, err := exec.LookPath(name)
			if err == nil {
				throughRunner("runner "+name, path, nil, echo...)
			}
		}
		for _, line := range [][]string{
			{"node.exe", "-e", "console.log('hi', require('crypto').randomBytes(4).length)"},
			{"go.exe", "version"},
			{"go.exe", "env", "GOROOT"},
			{"git.exe", "--version"},
			{"python.exe", "-c", "import os,random; print('hi', len(os.urandom(4)))"},
			{"cargo.exe", "--version"},
			{"rustc.exe", "--version"},
			{"rg.exe", "--version"},
			{"dotnet.exe", "--version"},
			{"java.exe", "-version"},
			{"bash.exe", "-c", "echo hi"},
			{"gh.exe", "--version"},
			{"curl.exe", "--version"},
		} {
			path, err := exec.LookPath(line[0])
			if err != nil {
				t.Logf("%s: %v", line[0], err)
				continue
			}
			throughRunner("tool "+strings.Join(line[:2], " ")+" "+path, path, nil, line[1:]...)
		}
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Error("printed for diagnosis")
	}
}
