package tools

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	zeroSandbox "github.com/Twigpine/zero/internal/sandbox"
)

func TestDetectShellRuntimePrefersPowerShellSevenOnWindows(t *testing.T) {
	lookPath := func(name string) (string, error) {
		if name == "pwsh.exe" {
			return `C:\Program Files\PowerShell\7\pwsh.exe`, nil
		}
		return "", errors.New("not found")
	}
	shell := detectShellRuntimeWithLookup("windows", lookPath, func(string) string { return "" })
	if shell.Kind != shellKindPowerShell || !strings.HasSuffix(strings.ToLower(shell.Executable), `\pwsh.exe`) {
		t.Fatalf("shell = %#v, want PowerShell 7", shell)
	}
}

func TestDetectShellRuntimeFallsBackThroughWindowsPowerShellToCmd(t *testing.T) {
	t.Run("windows powershell", func(t *testing.T) {
		lookPath := func(name string) (string, error) {
			if name == "powershell.exe" {
				return `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, nil
			}
			return "", errors.New("not found")
		}
		shell := detectShellRuntimeWithLookup("windows", lookPath, func(string) string { return "" })
		if shell.Kind != shellKindPowerShell || !strings.HasSuffix(strings.ToLower(shell.Executable), `\powershell.exe`) {
			t.Fatalf("shell = %#v, want Windows PowerShell", shell)
		}
	})

	t.Run("cmd", func(t *testing.T) {
		shell := detectShellRuntimeWithLookup(
			"windows",
			func(string) (string, error) { return "", errors.New("not found") },
			func(string) string { return "" },
		)
		if shell.Kind != shellKindCmd || shell.Executable != "cmd.exe" {
			t.Fatalf("shell = %#v, want cmd.exe fallback", shell)
		}
	})
}

func TestDetectShellRuntimeSkipsUnusablePowerShell(t *testing.T) {
	lookPath := func(name string) (string, error) {
		switch name {
		case "pwsh.exe":
			return `C:\broken\pwsh.exe`, nil
		case "powershell.exe":
			return `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, nil
		default:
			return "", errors.New("not found")
		}
	}
	shell := detectShellRuntimeWithProbe(
		"windows",
		lookPath,
		func(string) string { return "" },
		func(path string) bool { return !strings.Contains(path, `\broken\`) },
	)
	if shell.Kind != shellKindPowerShell || strings.Contains(shell.Executable, `\broken\`) {
		t.Fatalf("shell = %#v, want usable Windows PowerShell fallback", shell)
	}
}

// Windows PowerShell 5.1 can be installed and work for the user, and still not
// start inside the sandbox.
func TestDetectShellRuntimeUsesCmdWhenPowerShellDoesNotStart(t *testing.T) {
	const installed = `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`
	lookPath := func(name string) (string, error) {
		switch {
		case name == "powershell.exe":
			return installed, nil
		case strings.Contains(strings.ToLower(name), "powershell"):
			return strings.ToUpper(installed), nil
		default:
			return "", errors.New("not found")
		}
	}
	getenv := func(name string) string {
		if name == "SystemRoot" {
			return `C:\Windows`
		}
		return ""
	}
	var tried []string
	shell := detectShellRuntimeWithProbe("windows", lookPath, getenv, func(path string) bool {
		tried = append(tried, path)
		return false
	})
	if shell.Kind != shellKindCmd || shell.Executable != "cmd.exe" {
		t.Fatalf("shell = %#v, want cmd.exe", shell)
	}
	if len(tried) != 1 {
		t.Fatalf("started the same PowerShell %d times: %q", len(tried), tried)
	}
	for _, guidance := range []string{shellGuidanceForRuntime(shell), hostShellEnvironmentGuidanceForRuntime(shell)} {
		if !strings.Contains(guidance, "the installed PowerShell does not start here, so do not call it from a command either") {
			t.Errorf("the guidance does not warn about PowerShell: %q", guidance)
		}
	}

	none := detectShellRuntimeWithProbe("windows", func(string) (string, error) { return "", errors.New("not found") }, getenv, func(string) bool { return false })
	for _, guidance := range []string{shellGuidanceForRuntime(none), hostShellEnvironmentGuidanceForRuntime(none)} {
		if !strings.Contains(guidance, "because PowerShell is not installed") {
			t.Errorf("the guidance does not say why cmd.exe is used: %q", guidance)
		}
	}
}

// Whatever this machine has installed, the shell Zero picks has to start inside
// the sandbox, with PowerShell 7 and without it.
func TestDetectedShellStartsInWindowsSandbox(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows sandbox test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	starts := func(shell shellRuntime) bool {
		t.Helper()
		ok, err := zeroSandbox.StartsInWindowsSandbox(ctx, shell.Executable, shell.arguments("exit 0")...)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if shell := detectShellRuntime("windows"); !starts(shell) {
		t.Errorf("the shell is %s, which does not start in the sandbox", shell.Executable)
	}
	withoutPowerShell7 := func(name string) (string, error) {
		if strings.Contains(strings.ToLower(name), "pwsh") {
			return "", exec.ErrNotFound
		}
		return exec.LookPath(name)
	}
	if shell := detectShellRuntimeWithProbe("windows", withoutPowerShell7, os.Getenv, powerShellStartsInSandbox); !starts(shell) {
		t.Errorf("without PowerShell 7 the shell is %s, which does not start in the sandbox", shell.Executable)
	}
}

func TestShellToolsRunAndDescribeTheirShell(t *testing.T) {
	registry := NewRegistry()
	for _, tool := range CoreShellToolsScoped(t.TempDir(), nil) {
		registry.Register(tool)
	}
	shellOf := func(name string) shellRuntime {
		t.Helper()
		tool, _ := registry.Get(name)
		switch tool := tool.(type) {
		case execCommandTool:
			return tool.shell()
		case writeStdinTool:
			return tool.shell()
		case bashTool:
			return tool.shell()
		}
		t.Fatalf("%s is not a shell tool: %T", name, tool)
		return shellRuntime{}
	}
	names := []string{ExecCommandToolName, WriteStdinToolName, "bash"}
	for _, name := range names {
		if got, want := shellOf(name), detectShellRuntime(runtime.GOOS); got != want {
			t.Errorf("%s starts with shell %#v, want the one for the sandbox %#v", name, got, want)
		}
	}

	missing := shellRuntime{GOOS: "windows", Executable: filepath.Join(t.TempDir(), "no-such-shell"), Syntax: "no-such-shell", Kind: shellKindCmd}
	for _, name := range names {
		tool, _ := registry.Get(name)
		registry.Register(tool.(interface {
			withShell(func() shellRuntime) Tool
		}).withShell(func() shellRuntime { return missing }))
	}
	for name, argument := range map[string]string{ExecCommandToolName: "cmd", "bash": "command"} {
		tool, _ := registry.Get(name)
		if !strings.Contains(tool.Description(), "Uses no-such-shell syntax") {
			t.Errorf("%s does not describe its shell: %q", name, tool.Description())
		}
		result := registry.RunWithOptions(context.Background(), name, map[string]any{argument: "echo hi"}, RunOptions{PermissionGranted: true})
		if result.Status == StatusOK || !strings.Contains(result.Output, "no-such-shell") {
			t.Errorf("%s did not run its shell: %s %q", name, result.Status, result.Output)
		}
	}
	bash, _ := registry.Get("bash")
	if description := bash.Parameters().Properties["command"].Description; !strings.Contains(description, "Uses no-such-shell syntax") {
		t.Errorf("bash does not describe its shell in the command argument: %q", description)
	}
	if got, want := ShellEnvironmentGuidance(registry), hostShellEnvironmentGuidanceForRuntime(missing); got != want {
		t.Errorf("the prompt describes %q, want the registry's shell %q", got, want)
	}

	UseHostShell(registry)
	for _, name := range names {
		if got, want := shellOf(name), hostShell(); got != want {
			t.Errorf("%s has shell %#v without the sandbox, want the user's own %#v", name, got, want)
		}
	}
}

func TestDetectShellOutputIssueExplainsPowerShellInTheSandbox(t *testing.T) {
	// It writes UTF-16LE, and the capture keeps the bytes.
	output := strings.Join(strings.Split("Starting the CLR failed with HRESULT 80070005.\r\n", ""), "\x00") + "\x00"
	for kind, want := range map[shellKind]string{shellKindCmd: "Use Windows cmd.exe syntax", shellKindPowerShell: "pass the command itself"} {
		issue := detectShellOutputIssueForRuntime(output, shellRuntime{GOOS: "windows", Kind: kind})
		if issue == nil || issue.Kind != "windows_powershell_sandbox" || !strings.Contains(issue.Suggestion, want) {
			t.Errorf("%s: issue = %#v, want the PowerShell hint with %q", kind, issue, want)
		}
	}
	if issue := detectShellOutputIssueForRuntime(output, shellRuntime{GOOS: "linux", Kind: shellKindPOSIX}); issue != nil {
		t.Errorf("issue on Linux = %#v, want none", issue)
	}
}

func TestPowerShellArgumentsDisableProfilesAndRequestUTF8(t *testing.T) {
	shell := shellRuntime{GOOS: "windows", Executable: "pwsh.exe", Syntax: "PowerShell", Kind: shellKindPowerShell}
	args := shell.arguments("Write-Output 'hello'")
	joined := strings.Join(args, "\n")
	for _, want := range []string{
		"-NoLogo",
		"-NoProfile",
		"-Command",
		windowsPowerShellUTF8Prefix,
		"$ErrorActionPreference = 'Stop'",
		"Write-Output 'hello'",
		"exit $LASTEXITCODE",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("PowerShell args missing %q: %#v", want, args)
		}
	}
	script := args[len(args)-1]
	preferenceIndex := strings.Index(script, "$ErrorActionPreference")
	commandIndex := strings.Index(script, "Write-Output 'hello'")
	exitIndex := strings.Index(script, "exit $LASTEXITCODE")
	if preferenceIndex < 0 || commandIndex <= preferenceIndex || exitIndex <= commandIndex {
		t.Fatalf("PowerShell failure handling is not ordered around the command: %q", script)
	}
}

func TestPowerShellBlockForRedirectedErrors(t *testing.T) {
	const legacy = `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`
	for _, test := range []struct {
		executable, command string
		block               bool
	}{
		{legacy, "go build ./... 2>&1", true},
		{legacy, "git fetch 2>$null", true},
		{legacy, "go vet ./... *>&1 | Select-Object -Last 20", true},
		{legacy, "$PSDefaultParameterValues['Out-File:Encoding'] = 'utf8'; go build ./... 2>&1", true},
		{legacy, "git fetch 2>$null; if ($LASTEXITCODE -eq 0) { git merge }", true},
		{legacy, "# Let's test the trap\ngo test ./internal/trap 2>&1", true},
		{legacy, "Write-Output \"$(go version 2>&1)\"", true},
		{legacy, "powershell -NoProfile -File .\\build.ps1 2>&1", true},
		{legacy, "powershell -file 'C:\\my app\\build.ps1' 2>&1; .\\test.ps1", false},
		{legacy, "go build ./...", false},
		{legacy, "go list ./... > packages.txt", false},
		{legacy, "'<h2>Title</h2>' | Set-Content index.html", false},
		{legacy, "go list ./pkg2>packages.txt", false},
		{legacy, "$erroractionpreference = 'Continue'; go build ./... 2>&1", false},
		{legacy, "$PSDefaultParameterValues = @{'*:Encoding' = 'utf8'}; go build ./... 2>&1", false},
		{legacy, "$PSDefaultParameterValues += @{'*:Encoding' = 'utf8'}; go build ./... 2>&1", false},
		{legacy, "$PSDefaultParameterValues.Add('*:Encoding', 'utf8'); go build ./... 2>&1", false},
		{legacy, "trap { continue }; go build ./... 2>&1", false},
		{legacy, "trap [System.IO.IOException] { continue }; go build ./... 2>&1", false},
		{legacy, "git fetch 2>$null; if ($?) { git merge }", false},
		{legacy, "git fetch 2>&1; Write-Output \"fetched: $?\"", false},
		{legacy, "git fetch 2>$null; if (${?}) { git merge }", false},
		{legacy, "& 'C:\\my app\\build.ps1' 2>&1", false},
		{legacy, "Import-Module .\\tools.psd1; go build ./... 2>&1", true},
		{legacy, "$PSDefaultParameterValues['Disabled'] = $true; go build ./... 2>&1", false},
		{legacy, "${PSDefaultParameterValues}[\"Get-Item:ErrorAction\"] = 'Ignore'; go build ./... 2>&1", false},
		{legacy, "Set-Variable -Name PSDefaultParameterValues -Value @{}; go build ./... 2>&1", false},
		{legacy, "$PSDefaultParameterValues['Out-File:Encoding'] = 'utf8'; $PSDefaultParameterValues.Clear(); go build ./... 2>&1", false},
		{legacy, "$WhatIfPreference = $true; go build ./... 2>&1", false},
		{legacy, "$global:WarningPreference = 'Stop'; go build ./... 2>&1", false},
		{legacy, "Set-Variable VerbosePreference Continue; go build ./... 2>&1", false},
		{legacy, "$ProgressPreference = 'SilentlyContinue'; go build ./... 2>&1", true},
		{legacy, "npm test -- UserPreference 2>&1", true},
		{legacy, "go build ./... 2>&1; $LASTEXITCODE = 0", false},
		{legacy, "go build ./... 2>&1; $LASTEXITCODE--", false},
		{legacy, "go build ./... 2>&1; ++$global:LASTEXITCODE", false},
		{legacy, "go build ./... 2>&1; Set-Variable LASTEXITCODE 0", false},
		{legacy, "go build ./... 2>&1; Set-Item variable:LASTEXITCODE 0", false},
		{legacy, "powershell -File .\\build.ps1; go build ./... 2>&1", true},
		{legacy, "$ok = $true; function Test-It { go vet ./... 2>&1; $global:ok = $? }; Test-It", false},
		{legacy, "function Step($c) { & $c 2>&1; if ($LASTEXITCODE) { ${script:failed}++ } }; Step { go vet ./... }", false},
		{legacy, "function Step($c) { & $c 2>&1; Set-Item variable:script:code $LASTEXITCODE }; Step { go vet ./... }", false},
		{legacy, "go build ./... 2>&1; Set-Variable failed 1 -Scope Script", false},
		{legacy, "go build ./... 2>&1; Set-Variable failed 1 -Scope:'Global'", false},
		{legacy, "$FormatEnumerationLimit = -1; go build ./... 2>&1", false},
		{legacy, "$ErrorView = 'CategoryView'; go build ./... 2>&1", false},
		{legacy, "Register-ObjectEvent $timer Elapsed -Action { Write-Output $name }; go build ./... 2>&1", false},
		{legacy, "$m = New-Module { $limit }; go build ./... 2>&1", false},
		{legacy, "Install-Module Pester -Scope CurrentUser; go build ./... 2>&1", true},
		{legacy, "npm run script:build 2>&1", true},
		{legacy, "$global:ProgressPreference = 'SilentlyContinue'; go build ./... 2>&1", true},
		{legacy, "powershell -File .\\build.ps1;.\\test.ps1 2>&1", false},
		{legacy, "powershell -File 'a;b.ps1' 2>&1", true},
		{legacy, "powershell -File \"$dir\\build.ps1\" 2>&1", true},
		{legacy, "powershell -File \"$($PSDefaultParameterValues.Clear())\" 2>&1", false},
		{`C:\Program Files\PowerShell\7\pwsh.exe`, "go build ./... 2>&1", false},
	} {
		shell := shellRuntime{GOOS: "windows", Executable: test.executable, Syntax: "PowerShell", Kind: shellKindPowerShell}
		args := shell.arguments(test.command)
		want := test.command
		if test.block {
			want = "$PSDefaultParameterValues['*:ErrorAction'] = 'Stop'\n& {\n$ErrorActionPreference = 'Continue'\ntrap { break }\n" + want + "\n}"
		}
		want = windowsPowerShellUTF8Prefix + windowsPowerShellFailurePrefix + want + windowsPowerShellExitSuffix
		if got := args[len(args)-1]; got != want {
			t.Errorf("%s: script = %q, want %q", test.executable, got, want)
		}
	}
}

func TestWindowsPowerShellArgumentsPropagateFailures(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows PowerShell integration test")
	}
	executable, err := exec.LookPath("powershell.exe")
	if err != nil {
		t.Skipf("Windows PowerShell unavailable: %v", err)
	}
	shell := shellRuntime{
		GOOS:       "windows",
		Executable: executable,
		Syntax:     "PowerShell",
		Kind:       shellKindPowerShell,
	}

	t.Run("native exit code after cmdlet", func(t *testing.T) {
		command := exec.Command(executable, shell.arguments("cmd /c exit 5; Write-Output done")...)
		output, err := command.CombinedOutput()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 5 {
			t.Fatalf("exit = %v, output = %q; want exact native exit code 5", err, output)
		}
		if !strings.Contains(string(output), "done") {
			t.Fatalf("output = %q, want command output before propagated failure", output)
		}
	})

	t.Run("cmdlet error stops script", func(t *testing.T) {
		missing := strings.ReplaceAll(t.TempDir()+`\missing`, `'`, `''`)
		commandText := "Get-Item -LiteralPath '" + missing + "'; Write-Output after"
		command := exec.Command(executable, shell.arguments(commandText)...)
		output, err := command.CombinedOutput()
		if err == nil {
			t.Fatalf("cmdlet failure reported success: %q", output)
		}
		if strings.Contains(string(output), "after") {
			t.Fatalf("script continued after cmdlet failure: %q", output)
		}
	})

	dir := t.TempDir()
	const module = "function Invoke-Simple { Get-Item no-such-item; Write-Output done }\nfunction Invoke-Warn { Write-Warning careful; Write-Output done }\n"
	if err := os.MkdirAll(filepath.Join(dir, "modules", "Auto"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"modules/Auto/Auto.psm1": module,
		"silent.ps1":             "$ErrorActionPreference = 'SilentlyContinue'\nGet-Item no-such-item\nWrite-Output done\n",
		"stderr.ps1":             "cmd /c 'echo one>&2& echo two>&2'\n",
		"tools.psm1":             module,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		name, command string
		exitCode      int
		want          string
		continues     bool
	}{
		{"native stderr with success", "cmd /c 'echo one>&2& echo two>&2' 2>&1; Write-Output after", 0, "two", true},
		{"discarded native stderr", "cmd /c 'echo one>&2& echo two>&2' 2>$null; Write-Output after", 0, "after", true},
		{"native stderr with failure", "cmd /c 'echo one>&2& echo two>&2& exit 5' 2>&1; Write-Output after", 5, "two", true},
		{"exit code after native stderr", "cmd /c 'echo one>&2& echo two>&2' 2>&1; if ($LASTEXITCODE -eq 0) { Write-Output after }", 0, "two", true},
		{"status after native stderr", "cmd /c 'echo one>&2& echo two>&2' 2>&1; if ($?) { Write-Output after }", 1, "NativeCommandError", false},
		{"script file in another process", "powershell -NoProfile -File .\\stderr.ps1 2>&1; Write-Output after", 0, "two", true},
		{"script file with its own preference", ".\\silent.ps1 2>&1; Write-Output after", 0, "done", true},
		{"redirected cmdlet error with disabled defaults", "$PSDefaultParameterValues['Disabled'] = $true; Get-Item no-such-item 2>&1; Write-Output after", 1, "PathNotFound", false},
		{"redirected cmdlet error with new defaults", "Set-Variable -Name PSDefaultParameterValues -Value @{}; Get-Item no-such-item 2>&1; Write-Output after", 1, "PathNotFound", false},
		{"exit code set by the command", "cmd /c exit 5 2>&1; $LASTEXITCODE = 0; Write-Output after", 0, "after", true},
		{"failures counted in a function", "$failed = 0; function Step($c) { & $c 2>&1; if ($LASTEXITCODE -ne 0) { $script:failed++ } }; Step { cmd /c exit 3 }; Step { cmd /c exit 0 }; Write-Output \"failed=$failed\"; Write-Output after; exit $failed", 1, "failed=1", true},
		{"result set in a function", "$ok = $true; function Step($c) { & $c 2>&1; if ($LASTEXITCODE -ne 0) { $global:ok = $false } }; Step { cmd /c exit 3 }; Write-Output \"ok=$ok\"; Write-Output after; exit 1", 1, "ok=False", true},
		{"variable set by its scope", "$n = 1; function Set-N { Set-Variable n 5 -Scope Script }; Set-N; cmd /c exit 0 2>&1; Write-Output \"n=$n\"; Write-Output after", 0, "n=5", true},
		{"variable set on its drive", "$n = 1; function Set-N { Set-Item variable:script:n 5 }; Set-N; cmd /c exit 0 2>&1; Write-Output \"n=$n\"; Write-Output after", 0, "n=5", true},
		{"display of a long list", "$FormatEnumerationLimit = -1; cmd /c exit 0 2>&1; [pscustomobject]@{ A = 1..9 } | Format-List; Write-Output after", 0, "A : {1, 2, 3, 4, 5, 6, 7, 8, 9}", true},
		{"variable in the action of an event", "$name = 'zero'; $job = Register-EngineEvent ping -Action { \"got $name\" }; $null = New-Event ping; for ($i = 0; $i -lt 500 -and -not $job.HasMoreData; $i++) { Start-Sleep -Milliseconds 20 }; cmd /c exit 0 2>&1; Receive-Job $job; Write-Output after", 0, "got zero", true},
		{"variable in a new module", "$name = 'zero'; $null = New-Module { function Get-Name { \"got $name\" } }; cmd /c exit 0 2>&1; Get-Name; Write-Output after", 0, "got zero", true},
		{"redirected cmdlet error in a module that loads by itself", "Invoke-Simple 2>&1; Write-Output after", 1, "PathNotFound", false},
		{"warning in a module that has to stop", "$WarningPreference = 'Stop'; Invoke-Warn 2>&1; Write-Output after", 1, "ActionPreferenceStop", false},
		{"return after native stderr", "cmd /c 'echo one>&2& echo two>&2' 2>&1; Write-Output after; return", 0, "two", true},
		{"redirected cmdlet error in a module", "Import-Module .\\tools.psm1; Invoke-Simple 2>&1; Write-Output after", 1, "PathNotFound", false},
		{"redirected cmdlet error", "Get-Item no-such-item 2>&1; Write-Output after", 1, "PathNotFound", false},
		{"redirected unknown command", "no-such-command 2>&1; Write-Output after", 1, "CommandNotFoundException", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			command := exec.Command(executable, shell.arguments(test.command)...)
			command.Dir = dir
			// CI starts the tests from PowerShell 7, whose module path hides modules
			// of Windows PowerShell.
			command.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool {
				name, _, _ := strings.Cut(entry, "=")
				return strings.EqualFold(name, "PSModulePath")
			})
			modules := filepath.Join(dir, "modules") + ";" + filepath.Join(filepath.Dir(executable), "Modules")
			// Windows does not run script files by default.
			command.Env = append(command.Env, "PSModulePath="+modules, "PSExecutionPolicyPreference=Bypass")
			output, _ := command.CombinedOutput()
			if got := command.ProcessState.ExitCode(); got != test.exitCode {
				t.Errorf("exit code = %d, want %d", got, test.exitCode)
			}
			// PowerShell repeats the command in its error text, so what a program
			// printed has to be a line of its own.
			lines := strings.Split(strings.ReplaceAll(string(output), "\r\n", "\n"), "\n")
			if test.continues && !slices.Contains(lines, test.want) || !strings.Contains(string(output), test.want) {
				t.Errorf("output has no %q: %s", test.want, output)
			}
			if got := slices.Contains(lines, "after"); got != test.continues {
				t.Errorf("ran the next statement = %t, want %t: %s", got, test.continues, output)
			}
		})
	}
}

func TestWindowsPowerShellGuidanceAvoidsUnsupportedChainOperators(t *testing.T) {
	shell := shellRuntime{
		GOOS:       "windows",
		Executable: `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`,
		Syntax:     "PowerShell",
		Kind:       shellKindPowerShell,
	}
	for _, guidance := range []string{
		shellGuidanceForRuntime(shell),
		hostShellEnvironmentGuidanceForRuntime(shell),
	} {
		for _, want := range []string{"Windows PowerShell 5.1", "&&", "||", "if ($?)", "2>&1 is not needed", "$LASTEXITCODE -eq 0"} {
			if !strings.Contains(guidance, want) {
				t.Fatalf("legacy PowerShell guidance missing %q: %q", want, guidance)
			}
		}
	}
}

func TestWindowsPowerShellCommandIssueFlagsUnsupportedChainOperators(t *testing.T) {
	legacy := shellRuntime{
		GOOS:       "windows",
		Executable: "powershell.exe",
		Syntax:     "PowerShell",
		Kind:       shellKindPowerShell,
	}
	for _, command := range []string{
		"Write-Output one && Write-Output two",
		"Write-Output one || Write-Output two",
	} {
		issue := detectShellCommandIssueForRuntime(command, legacy)
		if issue == nil || issue.Kind != "windows_powershell_version" {
			t.Fatalf("legacy PowerShell command %q issue = %#v, want version issue", command, issue)
		}
	}
	for _, command := range []string{
		`Write-Output "one && two"`,
		"Write-Output 'one || two'",
		"Write-Output one `&`& Write-Output two",
	} {
		if issue := detectShellCommandIssueForRuntime(command, legacy); issue != nil {
			t.Fatalf("literal legacy PowerShell operators in %q produced issue %#v", command, issue)
		}
	}

	modern := shellRuntime{GOOS: "windows", Executable: "pwsh.exe", Syntax: "PowerShell", Kind: shellKindPowerShell}
	if issue := detectShellCommandIssueForRuntime("Write-Output one && Write-Output two", modern); issue != nil {
		t.Fatalf("PowerShell 7 chain operator produced issue %#v", issue)
	}
}

func TestPowerShellCommandIssueAllowsAliasesAndBlocksMsysExecutables(t *testing.T) {
	shell := shellRuntime{GOOS: "windows", Executable: "pwsh.exe", Syntax: "PowerShell", Kind: shellKindPowerShell}
	for _, command := range []string{
		`ls -Force`,
		`cat README.md`,
		`Get-ChildItem | Select-Object -First 10`,
		`Write-Output 'grep README.md; head file.txt'`,
		`Write-Output 'cd /tmp'`,
	} {
		if issue := detectShellCommandIssueForRuntime(command, shell); issue != nil {
			t.Fatalf("PowerShell-native command %q was blocked: %#v", command, issue)
		}
	}
	for _, command := range []string{
		`grep README.md`,
		`Get-Content README.md | head -10`,
		`cat.exe README.md`,
		`bash -lc "make test"`,
		`Write-Output ok; sed -n '1,5p' README.md`,
	} {
		if issue := detectShellCommandIssueForRuntime(command, shell); issue == nil || issue.Kind != windowsMsysSandboxKind {
			t.Fatalf("MSYS-prone command %q was not blocked: %#v", command, issue)
		}
	}
}

func TestDetectShellCommandIssueFlagsMsysBinaryPaths(t *testing.T) {
	for _, command := range []string{
		`for /F %i in ('whoami') do echo %i | "C:\Program Files\Git\usr\bin\head.exe" -1`,
		`C:\Git\usr\bin\grep.exe pattern file.txt`,
	} {
		issue := detectShellCommandIssue(command, "windows")
		if issue == nil {
			t.Fatalf("expected MSYS path issue for %q", command)
		}
		if issue.Kind != "windows_msys_sandbox" {
			t.Fatalf("expected windows_msys_sandbox kind, got %q", issue.Kind)
		}
		if !strings.Contains(issue.Suggestion, "require_escalated") {
			t.Fatalf("expected escalation guidance, got %#v", issue)
		}
	}
}

func TestDetectShellCommandIssueFlagsStandaloneCat(t *testing.T) {
	issue := detectShellCommandIssue(`cat README.md`, "windows")
	if issue == nil || issue.Kind != "windows_msys_sandbox" {
		t.Fatalf("expected MSYS sandbox issue for cat, got %#v", issue)
	}
}

// TestDetectShellCommandIssueFlagsShells covers bash/sh invocations: every
// executable a bare `bash` resolves to on Windows fails under the restricted
// token (Git-for-Windows MSYS bash dies during runtime init; the System32 WSL
// launcher is denied its WSL service connection), so both names are blocked
// upfront like the MSYS coreutils.
func TestDetectShellCommandIssueFlagsShells(t *testing.T) {
	for _, command := range []string{
		`bash -c "make test"`,
		`bash.exe -lc ls`,
		`sh -c "echo hi"`,
		`sh.exe -c "echo hi"`,
		`git status && bash -c "echo hi"`,
	} {
		issue := detectShellCommandIssue(command, "windows")
		if issue == nil || issue.Kind != "windows_msys_sandbox" {
			t.Fatalf("expected windows_msys_sandbox for %q, got %#v", command, issue)
		}
	}

	// Shell names inside quoted argument text are not invocations.
	for _, command := range []string{
		`git commit -m "bash fails under the sandbox"`,
		`gh pr comment --body "run sh -c manually"`,
	} {
		if issue := detectShellCommandIssue(command, "windows"); issue != nil {
			t.Fatalf("expected quoted shell mention to pass for %q, got %#v", command, issue)
		}
	}
}

func TestDetectShellOutputIssueFlagsMsysCreateFileMappingError(t *testing.T) {
	output := `0 [main] head (3568) C:\Program Files\Git\usr\bin\head.exe: *** fatal error - CreateFileMapping S-1-5-21-3149109338-1484423945-518236903-1001.1, Win32 error 5.  Terminating.`
	issue := detectShellOutputIssue(output, "windows")
	if issue == nil || issue.Kind != "windows_msys_sandbox" {
		t.Fatalf("expected MSYS output issue, got %#v", issue)
	}
	if !strings.Contains(issue.Suggestion, "require_escalated") {
		t.Fatalf("expected escalation guidance, got %#v", issue)
	}
}

func TestDetectShellOutputIssueFlagsMsysSignalPipeError(t *testing.T) {
	output := `0 [main] head (39684) cygheap_user::init: NtSetInformationToken (TokenDefaultDacl), 0xC0000022
648 [main] head (39684) C:\Program Files\Git\usr\bin\head.exe: *** fatal error - couldn't create signal pipe, Win32 error 5`
	issue := detectShellOutputIssue(output, "windows")
	if issue == nil || issue.Kind != "windows_msys_sandbox" {
		t.Fatalf("expected MSYS output issue, got %#v", issue)
	}
}

func TestDetectShellOutputIssueFlagsMsysTerminatingWithMsysMarker(t *testing.T) {
	output := `1 [main] tail (4321) tail: *** MapViewOfFileEx failed, Win32 error 5.  Terminating.`
	issue := detectShellOutputIssue(output, "windows")
	if issue == nil || issue.Kind != "windows_msys_sandbox" {
		t.Fatalf("expected MSYS output issue, got %#v", issue)
	}
}

// TestDetectShellOutputIssueFlagsWslServiceDenied pins detection of the WSL
// bash launcher's failure under the restricted token. The launcher writes
// UTF-16LE to a piped stderr, so the captured text carries a NUL byte after
// every ASCII character; the fixture reproduces that shape.
func TestDetectShellOutputIssueFlagsWslServiceDenied(t *testing.T) {
	var utf16ish strings.Builder
	for _, r := range "Access is denied.\r\nError code: Bash/Service/CreateInstance/E_ACCESSDENIED\r\n" {
		utf16ish.WriteRune(r)
		utf16ish.WriteByte(0)
	}
	issue := detectShellOutputIssue(utf16ish.String(), "windows")
	if issue == nil || issue.Kind != "windows_msys_sandbox" {
		t.Fatalf("expected WSL service-denied output issue, got %#v", issue)
	}
	if !strings.Contains(issue.Message, "WSL") {
		t.Fatalf("expected WSL-specific message, got %#v", issue)
	}
}

func TestDetectShellOutputIssueIgnoresNonMsysWin32Error5(t *testing.T) {
	output := `myapp.exe: unable to open service handle, Win32 error 5 (access denied). Terminating worker.`
	issue := detectShellOutputIssue(output, "windows")
	if issue != nil {
		t.Fatalf("expected no issue for non-MSYS access-denied output, got %#v", issue)
	}
}

func TestShellIssueBlockResultMsysCommand(t *testing.T) {
	result := shellIssueBlockResult(*detectShellCommandIssue(`cat README.md`, "windows"))
	if result.Status != StatusError {
		t.Fatalf("status = %q, want error", result.Status)
	}
	for _, want := range []string{"[zero] shell issue:", "MSYS/Cygwin", "grep", "read_file", "require_escalated"} {
		if !strings.Contains(result.Output, want) {
			t.Fatalf("expected %q in blocked output, got %q", want, result.Output)
		}
	}
	if result.Meta["shell_issue"] != "windows_msys_sandbox" {
		t.Fatalf("meta shell_issue = %q", result.Meta["shell_issue"])
	}
}

func TestCmdRefusesCommandsWithSeveralLines(t *testing.T) {
	shell := shellRuntime{GOOS: "windows", Executable: "cmd.exe", Syntax: "Windows cmd.exe", Kind: shellKindCmd}
	for _, command := range []string{
		"echo one> a.txt\necho two> b.txt",
		"echo one> a.txt\r\necho two> b.txt",
		"echo one> a.txt& echo \"title\n\nbody\"",
		"echo one> a.txt& echo two ^\n> b.txt",
		"echo one> a.txt| cat\necho two> b.txt",
	} {
		root := t.TempDir()
		for _, tool := range []Tool{NewExecCommandTool(root, nil), NewScopedBashTool(root, nil)} {
			result := tool.(interface {
				withShell(func() shellRuntime) Tool
			}).withShell(func() shellRuntime { return shell }).Run(context.Background(), map[string]any{"cmd": command})
			if result.Status != StatusError || result.Meta["shell_issue"] != "windows_shell_syntax" {
				t.Errorf("%s ran %q: status %s, output %q", tool.Name(), command, result.Status, result.Output)
				continue
			}
			for _, want := range []string{"Nothing was run", "&&", "git commit -F message.txt"} {
				if !strings.Contains(result.Output, want) {
					t.Errorf("%s: the hint for %q has no %q: %q", tool.Name(), command, want, result.Output)
				}
			}
		}
		if files, err := os.ReadDir(root); err != nil || len(files) != 0 {
			t.Errorf("%q left files: %v %v", command, files, err)
		}
	}
	if guidance := shellGuidanceForRuntime(shell); !strings.Contains(guidance, "only one line") {
		t.Errorf("the guidance does not say that a command has one line: %q", guidance)
	}
}

func TestDetectShellCommandIssueAllowsLineBreaks(t *testing.T) {
	const lines = "echo one\r\necho two\necho three"
	for _, test := range []struct {
		command string
		shell   shellRuntime
	}{
		{"\r\n\necho one& echo two\r\n", shellRuntime{GOOS: "windows", Executable: "cmd.exe", Kind: shellKindCmd}},
		{lines, shellRuntime{GOOS: "windows", Executable: "powershell.exe", Kind: shellKindPowerShell}},
		{lines, shellRuntime{GOOS: "windows", Executable: "pwsh.exe", Kind: shellKindPowerShell}},
		{lines, shellRuntime{GOOS: "linux", Executable: "/bin/sh", Kind: shellKindPOSIX}},
	} {
		if issue := detectShellCommandIssueForRuntime(test.command, test.shell); issue != nil {
			t.Errorf("%s: %q was refused: %#v", test.shell.Executable, test.command, issue)
		}
	}
}

func TestMsysProneCommandName(t *testing.T) {
	if !MsysProneCommandName("HEAD") || !MsysProneCommandName("bash") || MsysProneCommandName("echo") {
		t.Fatalf("unexpected MsysProneCommandName results")
	}
}

// TestDetectShellCommandIssueFlagsExprAndLsConsistently guards against the
// preflight regex list drifting from the canonical windowsMsysProneNames set
// (both listed expr and ls as MSYS-prone, but the old regex alternations
// omitted expr entirely and let ls hit the older windows_shell_syntax branch
// first, so it never got MSYS-kind guidance).
func TestDetectShellCommandIssueFlagsExprAndLsConsistently(t *testing.T) {
	for _, command := range []string{
		`expr 1 + 1`,
		`expr.exe 1 + 1`,
		`ls -la`,
		`ls`,
	} {
		issue := detectShellCommandIssue(command, "windows")
		if issue == nil || issue.Kind != windowsMsysSandboxKind {
			t.Fatalf("expected windows_msys_sandbox for %q, got %#v", command, issue)
		}
	}
}

// TestDetectShellCommandIssueIgnoresQuotedMsysMentions guards against
// treating an MSYS-prone name that only appears inside a quoted argument
// (e.g. a commit message, a PR comment body, or a doc string discussing the
// command) as an actual invocation. The preflight check must anchor on the
// first word of each command segment, not scan the raw text anywhere.
func TestDetectShellCommandIssueIgnoresQuotedMsysMentions(t *testing.T) {
	for _, command := range []string{
		`git commit -m "fix head.exe crash"`,
		`gh pr comment --body "grep.exe fails under MSYS"`,
		`echo "log | head is broken on windows"`,
		`git commit -m "note: | head does not work here"`,
	} {
		if issue := detectShellCommandIssue(command, "windows"); issue != nil {
			t.Fatalf("expected quoted MSYS mention to pass for %q, got %#v", command, issue)
		}
	}

	// A real invocation alongside quoted text must still be caught.
	if issue := detectShellCommandIssue(`echo "not a real command" && head file.txt`, "windows"); issue == nil || issue.Kind != windowsMsysSandboxKind {
		t.Fatalf("expected real head invocation to still be flagged, got %#v", issue)
	}
}

// TestDetectShellCommandIssueIgnoresQuotedMsysPathMentions guards the
// explicit MSYS-binary-path check the same way as the coreutil-name check:
// a full usr\bin\ path that only appears inside a quoted argument (e.g. a
// commit message describing the failure) must not be treated as an
// invocation, since the path check is now anchored to the first word of each
// command segment rather than scanned across the raw command text.
func TestDetectShellCommandIssueIgnoresQuotedMsysPathMentions(t *testing.T) {
	for _, command := range []string{
		`git commit -m "C:\Program Files\Git\usr\bin\head.exe fails"`,
		`gh pr comment --body "C:\Git\usr\bin\grep.exe is blocked"`,
	} {
		if issue := detectShellCommandIssue(command, "windows"); issue != nil {
			t.Fatalf("expected quoted MSYS path mention to pass for %q, got %#v", command, issue)
		}
	}

	// A real invocation by full path must still be caught.
	if issue := detectShellCommandIssue(`C:\Git\usr\bin\grep.exe pattern file.txt`, "windows"); issue == nil || issue.Kind != windowsMsysSandboxKind {
		t.Fatalf("expected real MSYS path invocation to still be flagged, got %#v", issue)
	}
}

// TestDetectShellCommandIssueRespectsCaretEscapedOperators guards against
// misreading cmd.exe's ^ escape character: `echo ^| head` prints the pipe and
// "head" as literal text (the caret escapes the pipe so it never splits into
// a separate `head` invocation), and `echo foo; head` is a single `echo`
// command with literal arguments since cmd.exe (unlike bash) does not treat
// ; as a statement separator.
func TestDetectShellCommandIssueRespectsCaretEscapedOperators(t *testing.T) {
	for _, command := range []string{
		`echo ^| head`,
		`echo ^& head`,
		`echo foo; head`,
	} {
		if issue := detectShellCommandIssue(command, "windows"); issue != nil {
			t.Fatalf("expected no issue for %q, got %#v", command, issue)
		}
	}

	// An unescaped pipe must still split into a real head invocation.
	if issue := detectShellCommandIssue(`echo foo | head`, "windows"); issue == nil || issue.Kind != windowsMsysSandboxKind {
		t.Fatalf("expected real head invocation to still be flagged, got %#v", issue)
	}
}

// TestDetectShellCommandIssueFlagsRedirectionAttachedToCommand guards against
// firstCommandWord treating cmd.exe redirection operators as part of the
// command name. cmd.exe accepts redirection with no separating space
// (head>out.txt, cat<in.txt), so splitting only on whitespace would return
// "head>out.txt" as one word and miss the invoked command entirely.
func TestDetectShellCommandIssueFlagsRedirectionAttachedToCommand(t *testing.T) {
	for _, command := range []string{
		`some-command | head>out.txt`,
		`cat<in.txt`,
		`grep>matches.txt pattern`,
	} {
		issue := detectShellCommandIssue(command, "windows")
		if issue == nil || issue.Kind != windowsMsysSandboxKind {
			t.Fatalf("expected windows_msys_sandbox for %q, got %#v", command, issue)
		}
	}
}

// TestDetectShellOutputIssueSignatureOmitsCommandText documents, at the type
// level, that detectShellOutputIssue can no longer take the command line as
// evidence: it only accepts the real output. Harmless output must not be
// flagged, and output that genuinely carries the MSYS failure markers must
// still be flagged.
func TestDetectShellOutputIssueSignatureOmitsCommandText(t *testing.T) {
	if issue := detectShellOutputIssue("hello from bash", "windows"); issue != nil {
		t.Fatalf("expected no issue for harmless output, got %#v", issue)
	}
	output := `0 [main] head (3568) C:\Program Files\Git\usr\bin\head.exe: *** fatal error - CreateFileMapping ..., Win32 error 5.  Terminating.`
	if issue := detectShellOutputIssue(output, "windows"); issue == nil || issue.Kind != windowsMsysSandboxKind {
		t.Fatalf("expected real MSYS output to still be flagged, got %#v", issue)
	}
}
