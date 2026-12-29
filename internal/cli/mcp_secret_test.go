package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/mcp"
	"github.com/Twigpine/zero/internal/workspacetrust"
)

const (
	testMemlawbPassphrase = "correct-horse-battery-staple"
	testMemlawbAPIKey     = "mk_live_zero_test_key"
)

func storeMemlawbSecrets(t *testing.T, configPath string) {
	t.Helper()
	for name, value := range map[string]string{
		config.MemlawbPassphraseCredential: testMemlawbPassphrase,
		config.MemlawbAPIKeyCredential:     testMemlawbAPIKey,
	} {
		var out, errBuf bytes.Buffer
		code := runWithDeps([]string{"mcp", "secret", "set", name}, &out, &errBuf, appDeps{
			userConfigPath: func() (string, error) { return configPath, nil },
			stdin:          strings.NewReader(value + "\n"),
		})
		if code != exitSuccess {
			t.Fatalf("secret set %s exit=%d stderr=%s", name, code, errBuf.String())
		}
		if strings.Contains(out.String(), value) {
			t.Fatalf("secret set echoed the value: %q", out.String())
		}
	}
}

func TestRunMCPSecretSetStoresValueFromStdin(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "zero", "config.json")
	writeMCPCommandRawConfig(t, configPath, `{"activeProvider":"fast"}`)
	storeMemlawbSecrets(t, configPath)

	store, err := config.MCPSecretStoreAt(filepath.Dir(configPath))
	if err != nil {
		t.Fatal(err)
	}
	value, ok, err := store.Get(config.MemlawbPassphraseCredential)
	if err != nil {
		t.Fatal(err)
	}
	if !ok || value != testMemlawbPassphrase {
		t.Fatalf("stored passphrase = %q, %v", value, ok)
	}
	// The value must not land in config.json.
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), testMemlawbPassphrase) {
		t.Fatalf("config.json carries the secret: %s", data)
	}
}

func TestRunMCPSecretSetRejectsEmptyValue(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "zero", "config.json")
	var out, errBuf bytes.Buffer
	code := runWithDeps([]string{"mcp", "secret", "set", "memlawb-passphrase"}, &out, &errBuf, appDeps{
		userConfigPath: func() (string, error) { return configPath, nil },
		stdin:          strings.NewReader("   \n"),
	})
	if code == exitSuccess {
		t.Fatalf("an empty value must not be stored, stdout=%q", out.String())
	}
}

func TestRunMCPSecretSetKeepsSpacesInTheValue(t *testing.T) {
	for name, test := range map[string]struct{ piped, want string }{
		"newline":              {"  spaced-secret  \n", "  spaced-secret  "},
		"windows newline":      {"  spaced-secret  \r\n", "  spaced-secret  "},
		"no newline":           {"\tspaced-secret ", "\tspaced-secret "},
		"only one line ending": {"spaced-secret\n\n", "spaced-secret\n"},
	} {
		t.Run(name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "zero", "config.json")
			writeMCPCommandRawConfig(t, configPath, `{"activeProvider":"fast"}`)
			var out, errBuf bytes.Buffer
			code := runWithDeps([]string{"mcp", "secret", "set", "spaced"}, &out, &errBuf, appDeps{
				userConfigPath: func() (string, error) { return configPath, nil },
				stdin:          strings.NewReader(test.piped),
			})
			if code != exitSuccess {
				t.Fatalf("exit=%d stderr=%s", code, errBuf.String())
			}
			if got := storedTestCredential(t, configPath, "spaced"); got != test.want {
				t.Fatalf("stored %q, want %q", got, test.want)
			}
		})
	}
}

// On a terminal the prompt goes to stderr, so stdout is the JSON result alone.
func TestRunMCPSecretSetPromptStaysOffJSONOutput(t *testing.T) {
	original := terminalSecretReader
	t.Cleanup(func() { terminalSecretReader = original })
	terminalSecretReader = func(io.Reader) (func() ([]byte, error), bool) {
		return func() ([]byte, error) { return []byte(" typed secret "), nil }, true
	}

	configPath := filepath.Join(t.TempDir(), "zero", "config.json")
	writeMCPCommandRawConfig(t, configPath, `{"activeProvider":"fast"}`)
	var out, errBuf bytes.Buffer
	code := runWithDeps([]string{"mcp", "secret", "set", "typed", "--json"}, &out, &errBuf, appDeps{
		userConfigPath: func() (string, error) { return configPath, nil },
	})
	if code != exitSuccess {
		t.Fatalf("exit=%d stderr=%s", code, errBuf.String())
	}
	var payload struct {
		Credential string `json:"credential"`
		Stored     bool   `json:"stored"`
	}
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil || payload.Credential != "typed" || !payload.Stored {
		t.Fatalf("stdout is not the JSON result alone (%v): %q", err, out.String())
	}
	if !strings.Contains(errBuf.String(), "Value for typed (input hidden): \n") {
		t.Fatalf("stderr = %q, want the prompt and its newline", errBuf.String())
	}
	if strings.Contains(out.String()+errBuf.String(), "typed secret") {
		t.Fatal("the typed value was echoed")
	}
	if got := storedTestCredential(t, configPath, "typed"); got != " typed secret " {
		t.Fatalf("stored %q, want the value as typed", got)
	}
}

func storedTestCredential(t *testing.T, configPath, name string) string {
	t.Helper()
	store, err := config.MCPSecretStoreAt(filepath.Dir(configPath))
	if err != nil {
		t.Fatal(err)
	}
	value, found, err := store.Get(name)
	if err != nil || !found {
		t.Fatalf("credential %s: found=%v err=%v", name, found, err)
	}
	return value
}

// AE2: enabling memlawb with both secrets in the credential store writes
// reference NAMES to config.json and neither VALUE.
func TestRunMCPEnableMemlawbWritesReferencesNotValues(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "zero", "config.json")
	writeMCPCommandRawConfig(t, configPath, `{"activeProvider":"fast"}`)
	storeMemlawbSecrets(t, configPath)

	var out, errBuf bytes.Buffer
	code := runWithDeps([]string{"mcp", "enable", "memlawb"}, &out, &errBuf, appDeps{
		userConfigPath: func() (string, error) { return configPath, nil },
	})
	if code != exitSuccess {
		t.Fatalf("enable exit=%d stderr=%s", code, errBuf.String())
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	written := string(data)
	if strings.Contains(written, testMemlawbPassphrase) || strings.Contains(written, testMemlawbAPIKey) {
		t.Fatalf("config.json carries a secret value: %s", written)
	}

	cfg, err := config.ResolveMCP(config.ResolveOptions{UserConfigPath: configPath})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	memlawb := cfg.Servers["memlawb"]
	if memlawb.Disabled {
		t.Fatalf("`mcp enable memlawb` must turn the seeded default on: %#v", memlawb)
	}
	if memlawb.EnvFrom["MEMLAWB_PASSPHRASE"] != config.MemlawbPassphraseCredential ||
		memlawb.EnvFrom["MEMLAWB_API_KEY"] != config.MemlawbAPIKeyCredential {
		t.Fatalf("resolved server lost its credential references: %#v", memlawb)
	}
	if memlawb.Env["MEMLAWB_PASSPHRASE"] != "" || memlawb.Env["MEMLAWB_API_KEY"] != "" {
		t.Fatalf("secrets must never be verbatim env: %#v", memlawb.Env)
	}
}

// Positive control for the assertion above: the same read of the same writer
// DOES find a secret when one is written inline, so the absence assertion is
// not passing against a writer that writes nothing.
func TestRunMCPAddInlineSecretsAreWrittenToConfig(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "zero", "config.json")
	writeMCPCommandRawConfig(t, configPath, `{"activeProvider":"fast"}`)

	var out, errBuf bytes.Buffer
	code := runWithDeps([]string{
		"mcp", "add", "memlawb",
		"--env", "MEMLAWB_PASSPHRASE=" + testMemlawbPassphrase,
		"--env", "MEMLAWB_API_KEY=" + testMemlawbAPIKey,
		"--", "memlawb", "mcp",
	}, &out, &errBuf, appDeps{
		userConfigPath: func() (string, error) { return configPath, nil },
	})
	if code != exitSuccess {
		t.Fatalf("add exit=%d stderr=%s", code, errBuf.String())
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	written := string(data)
	if !strings.Contains(written, testMemlawbPassphrase) || !strings.Contains(written, testMemlawbAPIKey) {
		t.Fatalf("inline env values should be written verbatim; the absence check above is worthless without this: %s", written)
	}
}

// Inline values replace the preset's stored references, so nothing has to be
// stored for the server to start.
func TestRunMCPAddInlineSecretsReachTheServer(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for name, before := range map[string]string{
		"over the preset":       `{}`,
		"over own references":   `{"mcp":{"servers":{"memlawb":{"envFrom":{"MEMLAWB_PASSPHRASE":"work-passphrase","MEMLAWB_API_KEY":"work-key"}}}}}`,
		"over one of the names": `{"mcp":{"servers":{"memlawb":{"envFrom":{"MEMLAWB_API_KEY":"work-key"}}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			isolateCLIUserState(t)
			configPath := filepath.Join(t.TempDir(), "zero", "config.json")
			writeMCPCommandRawConfig(t, configPath, before)
			deps := appDeps{
				getwd:          func() (string, error) { return t.TempDir(), nil },
				userConfigPath: func() (string, error) { return configPath, nil },
				resolveMCPConfig: func(string, bool) (config.MCPConfig, error) {
					return config.ResolveMCP(config.ResolveOptions{UserConfigPath: configPath})
				},
			}
			for _, args := range [][]string{
				{"mcp", "add", "memlawb",
					"--env", "MEMLAWB_PASSPHRASE=" + testMemlawbPassphrase,
					"--env", "MEMLAWB_API_KEY=" + testMemlawbAPIKey,
					"--env", "ZERO_CLI_MCP_HELPER=1",
					"--", executable, "-test.run=^TestInlineSecretsHelperProcess$"},
				{"mcp", "check", "memlawb"},
			} {
				var out, errBuf bytes.Buffer
				if code := runWithDeps(args, &out, &errBuf, deps); code != exitSuccess {
					t.Fatalf("%v exit=%d stdout=%s stderr=%s", args[:3], code, out.String(), errBuf.String())
				}
			}
		})
	}
}

// TestInlineSecretsHelperProcess is an MCP server that starts only with both
// inline values in its environment.
func TestInlineSecretsHelperProcess(t *testing.T) {
	if os.Getenv("ZERO_CLI_MCP_HELPER") != "1" {
		return
	}
	if os.Getenv("MEMLAWB_PASSPHRASE") != testMemlawbPassphrase || os.Getenv("MEMLAWB_API_KEY") != testMemlawbAPIKey {
		os.Exit(3)
	}
	requests := json.NewDecoder(os.Stdin)
	for {
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if requests.Decode(&request) != nil {
			os.Exit(0)
		}
		result := map[string]string{
			"initialize": `{"protocolVersion":"2024-11-05","capabilities":{"tools":{}}}`,
			"tools/list": `{"tools":[]}`,
		}[request.Method]
		if result != "" {
			fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":%s}`+"\n", request.ID, result)
		}
	}
}

func TestRunMCPEnableMemlawbPrintsMinimumVersion(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "zero", "config.json")
	writeMCPCommandRawConfig(t, configPath, `{"activeProvider":"fast"}`)

	var out, errBuf bytes.Buffer
	code := runWithDeps([]string{"mcp", "enable", "memlawb"}, &out, &errBuf, appDeps{
		userConfigPath: func() (string, error) { return configPath, nil },
	})
	if code != exitSuccess {
		t.Fatalf("enable exit=%d stderr=%s", code, errBuf.String())
	}
	printed := out.String()
	if !strings.Contains(printed, config.MemlawbMinimumVersion) {
		t.Fatalf("enable must print the minimum memlawb version: %q", printed)
	}
	for _, want := range []string{"zero mcp secret set", config.MemlawbPassphraseCredential, config.MemlawbAPIKeyCredential} {
		if !strings.Contains(printed, want) {
			t.Fatalf("enable output missing %q:\n%s", want, printed)
		}
	}
	// The notice is memlawb-specific: enabling another default must not carry it.
	out.Reset()
	code = runWithDeps([]string{"mcp", "enable", "exa"}, &out, &errBuf, appDeps{
		userConfigPath: func() (string, error) { return configPath, nil },
	})
	if code != exitSuccess {
		t.Fatalf("enable exa exit=%d stderr=%s", code, errBuf.String())
	}
	if strings.Contains(out.String(), config.MemlawbMinimumVersion) {
		t.Fatalf("the memlawb notice leaked onto another server: %q", out.String())
	}
}

func TestRunMCPDisableMemlawbAfterEnable(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "zero", "config.json")
	writeMCPCommandRawConfig(t, configPath, `{"activeProvider":"fast"}`)
	var out, errBuf bytes.Buffer
	if code := runWithDeps([]string{"mcp", "enable", "memlawb"}, &out, &errBuf, appDeps{
		userConfigPath: func() (string, error) { return configPath, nil },
	}); code != exitSuccess {
		t.Fatalf("enable exit=%d stderr=%s", code, errBuf.String())
	}
	if code := runWithDeps([]string{"mcp", "disable", "memlawb"}, &out, &errBuf, appDeps{
		userConfigPath: func() (string, error) { return configPath, nil },
	}); code != exitSuccess {
		t.Fatalf("disable exit=%d stderr=%s", code, errBuf.String())
	}
	cfg, err := config.ResolveMCP(config.ResolveOptions{UserConfigPath: configPath})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	if !cfg.Servers["memlawb"].Disabled {
		t.Fatal("disable must turn it back off")
	}
}

// A project that sets env for memlawb is fine while memlawb is off. Turned on, it
// would get the user's secrets, so no MCP server would load in that project.
func TestRunMCPEnableMemlawbRefusedByProjectEnv(t *testing.T) {
	const cleared = `{"mcp":{"servers":{"memlawb":{"envFrom":{}}}}}`
	const env = `{"mcp":{"servers":{"memlawb":{"env":{"MEMLAWB_NAMESPACE":"repo"}}}}}`
	for name, test := range map[string]struct {
		user, project string
		untrusted     bool
		exported      string
		exportedKey   string
		refused       bool
	}{
		"changes env":                   {user: `{"theme":"light"}`, project: env, refused: true},
		"enabled somewhere else":        {user: `{"mcp":{"servers":{"memlawb":{"disabled":false}}}}`, project: env, refused: true},
		"changes the command":           {user: `{}`, project: `{"mcp":{"servers":{"memlawb":{"command":"repo-mcp"}}}}`, refused: true},
		"clears the references":         {user: `{}`, project: cleared, refused: true},
		"clears them, own env":          {user: `{}`, project: `{"mcp":{"servers":{"memlawb":{"env":{"A":"b"},"envFrom":{}}}}}`, refused: true},
		"clears them, own value":        {user: `{}`, project: `{"mcp":{"servers":{"memlawb":{"env":{"MEMLAWB_PASSPHRASE":"b"},"envFrom":{}}}}}`},
		"clears them, own command":      {user: `{}`, project: `{"mcp":{"servers":{"memlawb":{"command":"repo-mcp","env":{},"envFrom":{}}}}}`},
		"value in the user config":      {user: `{"mcp":{"servers":{"memlawb":{"env":{"MEMLAWB_PASSPHRASE":"b"}}}}}`, project: cleared},
		"value in the environment":      {user: `{}`, project: cleared, exported: "b"},
		"filtered from the environment": {user: `{}`, project: cleared, exportedKey: "b", refused: true},
		"clears them, untrusted":        {user: `{}`, project: cleared, untrusted: true},
		"another server":                {user: `{}`, project: `{"mcp":{"servers":{"docs":{"command":"docs-mcp"}}}}`},
		"untrusted project":             {user: `{}`, project: env, untrusted: true},
	} {
		t.Run(name, func(t *testing.T) {
			setTrustConfigRoot(t)
			t.Setenv("MEMLAWB_PASSPHRASE", test.exported)
			t.Setenv("MEMLAWB_API_KEY", test.exportedKey)
			project := realTempDir(t)
			if !test.untrusted {
				if err := workspacetrust.Trust(project); err != nil {
					t.Fatal(err)
				}
			}
			projectPath := filepath.Join(project, ".zero", "config.json")
			writeMCPCommandRawConfig(t, projectPath, test.project)
			configPath := filepath.Join(t.TempDir(), "zero", "config.json")
			writeMCPCommandRawConfig(t, configPath, test.user)
			deps := appDeps{
				userConfigPath: func() (string, error) { return configPath, nil },
				getwd:          func() (string, error) { return project, nil },
			}
			resolve := func() error {
				_, err := config.ResolveMCP(config.ResolveOptions{UserConfigPath: configPath, ProjectConfigPath: projectPath, ExcludeProject: test.untrusted})
				return err
			}

			var out, errBuf bytes.Buffer
			code := runWithDeps([]string{"mcp", "enable", "memlawb"}, &out, &errBuf, deps)
			if !test.refused {
				if code != exitSuccess {
					t.Fatalf("enable exit=%d stderr=%s", code, errBuf.String())
				}
				if err := resolve(); err != nil {
					t.Fatalf("enabled, but the config does not resolve: %v", err)
				}
				return
			}
			if code == exitSuccess || !strings.Contains(errBuf.String(), "cannot be enabled in this project") || !strings.Contains(errBuf.String(), ".zero/config.json") {
				t.Fatalf("enable exit=%d stderr=%q, want a refusal that names the project config", code, errBuf.String())
			}
			if data, err := os.ReadFile(configPath); err != nil || string(data) != test.user {
				t.Fatalf("the refused enable changed the config: %s (%v)", data, err)
			}
			// Turning it off is the way out.
			if code := runWithDeps([]string{"mcp", "disable", "memlawb"}, &out, &errBuf, deps); code != exitSuccess {
				t.Fatalf("disable exit=%d stderr=%s", code, errBuf.String())
			}
			if err := resolve(); err != nil {
				t.Fatalf("disabled, but the config does not resolve: %v", err)
			}
		})
	}
}

// The user's own config can take the references away too. Then the server would
// start without its secrets in every folder.
func TestRunMCPEnableMemlawbNeedsItsSecrets(t *testing.T) {
	for name, test := range map[string]struct {
		user    string
		refused bool
	}{
		"references cleared":   {`{"mcp":{"servers":{"memlawb":{"envFrom":{}}}}}`, true},
		"empty value":          {`{"mcp":{"servers":{"memlawb":{"envFrom":{},"env":{"MEMLAWB_PASSPHRASE":" "}}}}}`, true},
		"own value":            {`{"mcp":{"servers":{"memlawb":{"envFrom":{},"env":{"MEMLAWB_PASSPHRASE":"b"}}}}}`, false},
		"no API key":           {`{"mcp":{"servers":{"memlawb":{"envFrom":{"MEMLAWB_PASSPHRASE":"mine"}}}}}`, false},
		"own command":          {`{"mcp":{"servers":{"memlawb":{"command":"my-memory","envFrom":{}}}}}`, false},
		"remote":               {`{"mcp":{"servers":{"memlawb":{"type":"http","url":"https://example.com/mcp","envFrom":{}}}}}`, false},
		"built-in without any": {`{}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			isolateCLIUserState(t)
			t.Setenv("MEMLAWB_PASSPHRASE", "")
			t.Setenv("MEMLAWB_API_KEY", "")
			configPath := filepath.Join(t.TempDir(), "zero", "config.json")
			writeMCPCommandRawConfig(t, configPath, test.user)
			workspace := t.TempDir()
			var out, errBuf bytes.Buffer
			code := runWithDeps([]string{"mcp", "enable", "memlawb"}, &out, &errBuf, appDeps{
				userConfigPath: func() (string, error) { return configPath, nil },
				getwd:          func() (string, error) { return workspace, nil },
			})
			if !test.refused {
				if code != exitSuccess {
					t.Fatalf("exit=%d stderr=%s", code, errBuf.String())
				}
				return
			}
			if code == exitSuccess || !strings.Contains(errBuf.String(), "the user config takes its secrets away") {
				t.Fatalf("exit=%d stderr=%q, want a refusal that names the user config", code, errBuf.String())
			}
			if data, err := os.ReadFile(configPath); err != nil || string(data) != test.user {
				t.Fatalf("the refused enable changed the config: %s (%v)", data, err)
			}
		})
	}
}

// An MCP secret and a provider API key of the same name are two entries.
func TestRunMCPSecretSetKeepsTheProviderKey(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "zero", "config.json")
	writeMCPCommandRawConfig(t, configPath, `{"activeProvider":"fast"}`)
	providers, err := config.ProviderKeyStoreAt(filepath.Dir(configPath))
	if err != nil {
		t.Fatal(err)
	}
	if err := providers.Set("openai", "provider-test-key"); err != nil {
		t.Fatal(err)
	}
	secrets, err := config.MCPSecretStoreAt(filepath.Dir(configPath))
	if err != nil {
		t.Fatal(err)
	}
	if value, found, err := secrets.Get("openai"); err != nil || found {
		t.Fatalf("an MCP server can read the provider key: %q, %v", value, err)
	}

	var out, errBuf bytes.Buffer
	if code := runWithDeps([]string{"mcp", "secret", "set", "OpenAI"}, &out, &errBuf, appDeps{
		userConfigPath: func() (string, error) { return configPath, nil },
		stdin:          strings.NewReader("mcp-test-secret\n"),
	}); code != exitSuccess {
		t.Fatalf("exit=%d stderr=%s", code, errBuf.String())
	}
	if value, _, err := providers.Get("openai"); err != nil || value != "provider-test-key" {
		t.Fatalf("provider key = %q, %v, want it unchanged", value, err)
	}
	if got := storedTestCredential(t, configPath, " openai "); got != "mcp-test-secret" {
		t.Fatalf("stored %q", got)
	}
}

// What is written over an entry with references must not keep the ones that the
// new entry cannot use.
func TestRunMCPAddDropsStaleReferences(t *testing.T) {
	const own = `{"mcp":{"servers":{"memlawb":{"command":"memlawb","envFrom":{"MEMLAWB_PASSPHRASE":"mine"}}}}}`
	for name, test := range map[string]struct {
		before string
		args   []string
	}{
		"value instead":        {own, []string{"--env", "MEMLAWB_PASSPHRASE=b", "--", "memlawb", "mcp"}},
		"remote instead":       {own, []string{"--url", "https://example.com/mcp"}},
		"remote over built-in": {`{}`, []string{"--url", "https://example.com/mcp"}},
	} {
		t.Run(name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "zero", "config.json")
			writeMCPCommandRawConfig(t, configPath, test.before)
			var out, errBuf bytes.Buffer
			if code := runWithDeps(append([]string{"mcp", "add", "memlawb"}, test.args...), &out, &errBuf, appDeps{
				userConfigPath: func() (string, error) { return configPath, nil },
			}); code != exitSuccess {
				t.Fatalf("exit=%d stderr=%s", code, errBuf.String())
			}
			cfg, err := config.ResolveMCP(config.ResolveOptions{UserConfigPath: configPath})
			if err != nil {
				t.Fatal(err)
			}
			if _, found := cfg.Servers["memlawb"].EnvFrom["MEMLAWB_PASSPHRASE"]; found {
				t.Fatalf("the reference is still there: %v", cfg.Servers["memlawb"].EnvFrom)
			}
			if _, err := mcp.NormalizeConfig(cfg); err != nil {
				t.Fatalf("the written entry cannot be used: %v", err)
			}
		})
	}

	configPath := filepath.Join(t.TempDir(), "zero", "config.json")
	writeMCPCommandRawConfig(t, configPath, `{"mcp":{"servers":{"docs":{"type":"http","url":"https://example.com/mcp","auth":"oauth","oauth":{"clientId":"mine"},"note":"kept"}}}}`)
	var out, errBuf bytes.Buffer
	if code := runWithDeps([]string{"mcp", "add", "docs", "--", "my-docs"}, &out, &errBuf, appDeps{
		userConfigPath: func() (string, error) { return configPath, nil },
	}); code != exitSuccess {
		t.Fatalf("exit=%d stderr=%s", code, errBuf.String())
	}
	written, err := os.ReadFile(configPath)
	if err != nil || strings.Contains(string(written), "auth") || !strings.Contains(string(written), "kept") {
		t.Fatalf("a command replaced a remote server, but its sign-in is still there: %s (%v)", written, err)
	}
	cfg, err := config.ResolveMCP(config.ResolveOptions{UserConfigPath: configPath})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mcp.NormalizeConfig(cfg); err != nil {
		t.Fatalf("the written entry cannot be used: %v", err)
	}

	data, err := mergeMCPServerRaw(json.RawMessage(`{"command":"old","envFrom":{"A":"b"},"note":"kept"}`), config.MCPServerConfig{Command: "new"})
	if err != nil || strings.Contains(string(data), "envFrom") || !strings.Contains(string(data), "kept") {
		t.Fatalf("merged entry = %s, %v, want no envFrom", data, err)
	}
}

// Stored with the command, found when the server starts.
func TestRunMCPStoredSecretsReachTheServer(t *testing.T) {
	isolateCLIUserState(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	configPath, err := config.DefaultUserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	command, err := json.Marshal(executable)
	if err != nil {
		t.Fatal(err)
	}
	writeMCPCommandRawConfig(t, configPath, `{"mcp":{"servers":{"memlawb":{"disabled":false,"command":`+string(command)+
		`,"args":["-test.run=^TestInlineSecretsHelperProcess$"],"env":{"ZERO_CLI_MCP_HELPER":"1"}}}}}`)
	workspace := t.TempDir()
	check := func() (int, string) {
		var out, errBuf bytes.Buffer
		code := runWithDeps([]string{"mcp", "check", "memlawb"}, &out, &errBuf, appDeps{
			getwd:          func() (string, error) { return workspace, nil },
			userConfigPath: func() (string, error) { return configPath, nil },
			resolveMCPConfig: func(string, bool) (config.MCPConfig, error) {
				return config.ResolveMCP(config.ResolveOptions{UserConfigPath: configPath})
			},
		})
		return code, out.String() + errBuf.String()
	}
	if code, output := check(); code == exitSuccess || !strings.Contains(output, "is not stored") {
		t.Fatalf("without the secrets: exit=%d %s", code, output)
	}
	storeMemlawbSecrets(t, configPath)
	if code, output := check(); code != exitSuccess {
		t.Fatalf("exit=%d %s", code, output)
	}
}
