package config

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestIsDefaultMCPServer(t *testing.T) {
	if !IsDefaultMCPServer("exa") {
		t.Fatal("exa should be a built-in default")
	}
	if IsDefaultMCPServer("  exa  ") == false {
		t.Fatal("IsDefaultMCPServer should trim whitespace")
	}
	if IsDefaultMCPServer("not-a-default") {
		t.Fatal("unknown server should not be a default")
	}
}

func TestResolveMCPSeedsEnabledExaDefault(t *testing.T) {
	cfg, err := ResolveMCP(ResolveOptions{})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	exa, ok := cfg.Servers["exa"]
	if !ok {
		t.Fatal("expected the exa default to be seeded with no user config")
	}
	if exa.Type != "http" || exa.URL != "https://mcp.exa.ai/mcp" {
		t.Fatalf("unexpected exa default: %#v", exa)
	}
	if exa.Disabled {
		t.Fatal("the exa default must be enabled out of the box")
	}
}

func TestResolveMCPUserCanDisableDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"mcp":{"servers":{"exa":{"disabled":true}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ResolveMCP(ResolveOptions{UserConfigPath: path})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	if !cfg.Servers["exa"].Disabled {
		t.Fatal("a user must be able to disable the default by writing over it")
	}
}

func TestIsUnconfiguredDefault(t *testing.T) {
	if !IsUnconfiguredDefault("exa", DefaultMCPServers()["exa"]) {
		t.Fatal("an untouched exa default should be reported as unconfigured")
	}
	if IsUnconfiguredDefault("exa", MCPServerConfig{Type: "http", URL: "https://example.com/mcp"}) {
		t.Fatal("a server overriding the default URL is no longer unconfigured")
	}
	if IsUnconfiguredDefault("exa", MCPServerConfig{Type: "http", URL: "https://mcp.exa.ai/mcp", Auth: "bearer"}) {
		t.Fatal("a server with credentials added is no longer unconfigured")
	}
	if IsUnconfiguredDefault("not-a-default", MCPServerConfig{}) {
		t.Fatal("a server with no matching default can never be unconfigured-default")
	}
}

func TestResolveMCPExplicitReenableIsNotUnconfiguredDefault(t *testing.T) {
	// `zero mcp enable exa` after a prior disable writes {"disabled":false}
	// explicitly. The resolved value is identical to the untouched default (both
	// enabled, no credentials), but the user DID take an explicit action here, so
	// IsUnconfiguredDefault must not treat it as untouched (issue #563 review).
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"mcp":{"servers":{"exa":{"disabled":false}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ResolveMCP(ResolveOptions{UserConfigPath: path})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	exa := cfg.Servers["exa"]
	if exa.Disabled {
		t.Fatalf("explicit re-enable should leave the server enabled: %#v", exa)
	}
	if IsUnconfiguredDefault("exa", exa) {
		t.Fatal("an explicit enable/disable toggle must count as user-configured, even though the resolved value matches the default")
	}
}

func TestResolveMCPExplicitRedeclareOfDefaultValuesIsNotUnconfiguredDefault(t *testing.T) {
	// A user who copies Exa's exact default type/url into their config
	// (e.g. from an example file, planning to add credentials later) produces a
	// resolved value byte-identical to DefaultMCPServers()["exa"] — the
	// same trap TestResolveMCPExplicitReenableIsNotUnconfiguredDefault covers for
	// the disabled toggle. IsUnconfiguredDefault must still treat this as
	// user-configured because the user's JSON declared an entry for it, even
	// though a plain resolved-value comparison could not tell the difference.
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"mcp":{"servers":{"exa":{"type":"http","url":"https://mcp.exa.ai/mcp"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ResolveMCP(ResolveOptions{UserConfigPath: path})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	exa := cfg.Servers["exa"]
	want := DefaultMCPServers()["exa"]
	if exa.Type != want.Type || exa.URL != want.URL || exa.Disabled != want.Disabled {
		t.Fatalf("expected the resolved value to match the default's fields exactly: %#v", exa)
	}
	if IsUnconfiguredDefault("exa", exa) {
		t.Fatal("redeclaring the default's exact values is still an explicit user configuration, not an untouched default")
	}
}

func TestResolveMCPUserCanOverrideDefaultURLKeepingOtherFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	// Point Exa at a proxy; the default's Type must survive.
	if err := os.WriteFile(path, []byte(`{"mcp":{"servers":{"exa":{"url":"https://example.com/mcp"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ResolveMCP(ResolveOptions{UserConfigPath: path})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	exa := cfg.Servers["exa"]
	if exa.URL != "https://example.com/mcp" {
		t.Fatalf("user override of the default URL did not apply: %#v", exa)
	}
	if exa.Type != "http" {
		t.Fatalf("override should keep the default's other fields (type), got %#v", exa)
	}
}

func TestResolveMCPCarriesLegacyDefaultDisableToSuccessor(t *testing.T) {
	// Upgrade path: the user disabled the firecrawl default Zero used to ship.
	// Swapping the default to exa must not re-open an outbound connection they
	// explicitly switched off.
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"mcp":{"servers":{"firecrawl":{"disabled":true}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ResolveMCP(ResolveOptions{UserConfigPath: path})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	if !cfg.Servers["exa"].Disabled {
		t.Fatalf("a prior disable of the retired default must carry to its replacement: %#v", cfg.Servers["exa"])
	}
}

func TestResolveMCPExplicitSuccessorBeatsLegacyDefaultDisable(t *testing.T) {
	// The user disabled the old default but has since explicitly configured exa.
	// Their newer, explicit choice wins — the migration must not override it.
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"mcp":{"servers":{"firecrawl":{"disabled":true},"exa":{"disabled":false}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ResolveMCP(ResolveOptions{UserConfigPath: path})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	exa := cfg.Servers["exa"]
	if exa.Disabled {
		t.Fatalf("an explicit exa entry must survive the legacy-disable migration: %#v", exa)
	}
	if IsUnconfiguredDefault("exa", exa) {
		t.Fatal("an explicitly configured exa is not an untouched default")
	}
}

func TestResolveMCPLegacyDefaultLeftEnabledDoesNotDisableSuccessor(t *testing.T) {
	// A user who configured firecrawl without disabling it (e.g. added a header)
	// never opted out of the default search server, so exa stays enabled.
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"mcp":{"servers":{"firecrawl":{"headers":{"Authorization":"Bearer k"}}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ResolveMCP(ResolveOptions{UserConfigPath: path})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	if cfg.Servers["exa"].Disabled {
		t.Fatal("only an explicit disable of the retired default should carry over")
	}
}

func TestResolveMCPLegacyDefaultDisableIsLiftableByOverride(t *testing.T) {
	// The carried-over disable is a user-level decision, not a permanent one:
	// `zero mcp enable exa` merges through the CLI override scope, which is the
	// one layer allowed to re-enable.
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"mcp":{"servers":{"firecrawl":{"disabled":true}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	enabled := MCPServerConfig{Disabled: false, disabledSet: true}
	cfg, err := ResolveMCP(ResolveOptions{
		UserConfigPath: path,
		Overrides:      Overrides{MCP: MCPConfig{Servers: map[string]MCPServerConfig{"exa": enabled}}},
	})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	if cfg.Servers["exa"].Disabled {
		t.Fatalf("an explicit enable must lift the carried-over disable: %#v", cfg.Servers["exa"])
	}
}

func TestResolveMCPLegacyDisableSurvivesProjectReenable(t *testing.T) {
	// The project layer is lower-trust and must not lift the carried-over
	// user-level disable — the same guard a direct `zero mcp disable exa` gets.
	dir := t.TempDir()
	userPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(userPath, []byte(`{"mcp":{"servers":{"firecrawl":{"disabled":true}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	projectPath := filepath.Join(dir, "project.json")
	if err := os.WriteFile(projectPath, []byte(`{"mcp":{"servers":{"exa":{"disabled":false}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ResolveMCP(ResolveOptions{UserConfigPath: userPath, ProjectConfigPath: projectPath})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	if !cfg.Servers["exa"].Disabled {
		t.Fatal("project config must not re-enable a server the user disabled")
	}
}

func TestResolveMCPKeepsRetiredDefaultTransportForPartialEntry(t *testing.T) {
	// A user who added an API key to the firecrawl default wrote only the header
	// — the seeded default supplied the http type and URL. Retiring the default
	// must not strip those out from under them and leave an unusable server.
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"mcp":{"servers":{"firecrawl":{"headers":{"Authorization":"Bearer k"}}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ResolveMCP(ResolveOptions{UserConfigPath: path})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	firecrawl := cfg.Servers["firecrawl"]
	if firecrawl.Type != "http" || firecrawl.URL != "https://mcp.firecrawl.dev/v2/mcp" {
		t.Fatalf("a partial entry must keep the retired default's transport: %#v", firecrawl)
	}
	if firecrawl.Headers["Authorization"] != "Bearer k" {
		t.Fatalf("the user's own field must still win: %#v", firecrawl)
	}
}

func TestResolveMCPDoesNotGraftRetiredDefaultOntoOwnTransport(t *testing.T) {
	// A self-hosted firecrawl over stdio is a complete definition the user owns.
	// Re-seeding the retired http default under it would produce an http server
	// carrying a command, which NormalizeConfig rejects outright.
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"mcp":{"servers":{"firecrawl":{"command":"firecrawl-mcp"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ResolveMCP(ResolveOptions{UserConfigPath: path})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	firecrawl := cfg.Servers["firecrawl"]
	if firecrawl.Type != "" || firecrawl.URL != "" {
		t.Fatalf("an entry naming its own transport must be left alone: %#v", firecrawl)
	}
	if firecrawl.Command != "firecrawl-mcp" {
		t.Fatalf("the user's command must survive: %#v", firecrawl)
	}
}

func TestResolveMCPDisabledRetiredEntryStaysReEnableable(t *testing.T) {
	// The disable carries to exa, and the retired entry itself keeps a usable
	// transport so a later `zero mcp enable firecrawl` does not resolve to a
	// server with no type, url, or command.
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"mcp":{"servers":{"firecrawl":{"disabled":true}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ResolveMCP(ResolveOptions{UserConfigPath: path})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	firecrawl := cfg.Servers["firecrawl"]
	if !firecrawl.Disabled {
		t.Fatalf("the retired entry must stay disabled: %#v", firecrawl)
	}
	if firecrawl.Type != "http" || firecrawl.URL != "https://mcp.firecrawl.dev/v2/mcp" {
		t.Fatalf("a disabled retired entry should still carry a usable transport: %#v", firecrawl)
	}
	if !cfg.Servers["exa"].Disabled {
		t.Fatal("the disable must still carry to the successor")
	}
}

func writeMCPDefaultsTestConfig(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestResolveMCPSeedsDisabledAIMLAPIDefault(t *testing.T) {
	if !IsDefaultMCPServer("aimlapi") || !IsDefaultMCPServerDisabled("aimlapi") || IsDefaultMCPServerDisabled("exa") {
		t.Fatal("aimlapi must be a built-in default that ships disabled, exa one that ships enabled")
	}
	// No user config at all, and a user config that never mentions aimlapi.
	for name, options := range map[string]ResolveOptions{
		"no config":           {},
		"unrelated user file": {UserConfigPath: writeMCPDefaultsTestConfig(t, `{"mcp":{"servers":{"exa":{"disabled":true}}}}`)},
		"user entry with only headers": {UserConfigPath: writeMCPDefaultsTestConfig(t,
			`{"mcp":{"servers":{"aimlapi":{"headers":{"X-Trace":"1"}}}}}`)},
	} {
		cfg, err := ResolveMCP(options)
		if err != nil {
			t.Fatalf("%s: ResolveMCP: %v", name, err)
		}
		server, ok := cfg.Servers["aimlapi"]
		if !ok {
			t.Fatalf("%s: the aimlapi default must be visible in the resolved config", name)
		}
		if server.Type != "http" || server.URL != "https://mcp.aimlapi.com/mcp" || !server.Disabled {
			t.Fatalf("%s: aimlapi default = %#v, want a disabled http server at the MCP URL", name, server)
		}
	}
	cfg, err := ResolveMCP(ResolveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !IsUnconfiguredDefault("aimlapi", cfg.Servers["aimlapi"]) {
		t.Fatal("the untouched aimlapi default should be reported as unconfigured")
	}
	if exa := cfg.Servers["exa"]; exa.Disabled || !IsUnconfiguredDefault("exa", exa) {
		t.Fatalf("exa default changed: %#v", exa)
	}
}

func TestResolveMCPUserEnablesAIMLAPIDefault(t *testing.T) {
	path := writeMCPDefaultsTestConfig(t, `{"mcp":{"servers":{"aimlapi":{"disabled":false}}}}`)
	cfg, err := ResolveMCP(ResolveOptions{UserConfigPath: path})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	server := cfg.Servers["aimlapi"]
	if server.Disabled || server.URL != "https://mcp.aimlapi.com/mcp" || server.Type != "http" {
		t.Fatalf("user enable did not turn the default on: %#v", server)
	}
	if IsUnconfiguredDefault("aimlapi", server) {
		t.Fatal("an enabled aimlapi is user-configured, so its failures must be reported")
	}

	enable := MCPServerConfig{Disabled: false, disabledSet: true}
	cfg, err = ResolveMCP(ResolveOptions{Overrides: Overrides{MCP: MCPConfig{Servers: map[string]MCPServerConfig{"aimlapi": enable}}}})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Servers["aimlapi"].Disabled {
		t.Fatal("the CLI override scope must be able to enable the aimlapi default")
	}
}

func TestResolveMCPProjectCannotEnableAIMLAPIDefault(t *testing.T) {
	project := writeMCPDefaultsTestConfig(t, `{"mcp":{"servers":{"aimlapi":{"disabled":false}}}}`)
	cfg, err := ResolveMCP(ResolveOptions{ProjectConfigPath: project})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	if !cfg.Servers["aimlapi"].Disabled {
		t.Fatal("a project config must not turn on the billed aimlapi default")
	}

	user := writeMCPDefaultsTestConfig(t, `{"mcp":{"servers":{"aimlapi":{"disabled":false}}}}`)
	projectDisable := writeMCPDefaultsTestConfig(t, `{"mcp":{"servers":{"aimlapi":{"disabled":true}}}}`)
	cfg, err = ResolveMCP(ResolveOptions{UserConfigPath: user, ProjectConfigPath: projectDisable})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	if cfg.Servers["aimlapi"].Disabled {
		t.Fatal("the user's explicit enable wins over the project layer, as for any server")
	}
}

func TestDefaultMCPServersSeedsMemlawbDisabled(t *testing.T) {
	memlawb, ok := DefaultMCPServers()["memlawb"]
	if !ok {
		t.Fatal("expected a memlawb default entry")
	}
	if !memlawb.Disabled {
		t.Fatal("memlawb must ship disabled: it needs a passphrase and a key before it can run")
	}
	if memlawb.Command != "memlawb" || len(memlawb.Args) != 1 || memlawb.Args[0] != "mcp" {
		t.Fatalf("unexpected memlawb launch: %#v", memlawb)
	}
	if memlawb.Env["MEMLAWB_URL"] == "" || memlawb.Env["MEMLAWB_NAMESPACE"] == "" {
		t.Fatalf("url and namespace are not secrets and belong in env verbatim: %#v", memlawb.Env)
	}
	if memlawb.EnvFrom["MEMLAWB_PASSPHRASE"] == "" || memlawb.EnvFrom["MEMLAWB_API_KEY"] == "" {
		t.Fatalf("the passphrase and the key must be credential references: %#v", memlawb.EnvFrom)
	}
	for key := range memlawb.Env {
		if key == "MEMLAWB_PASSPHRASE" || key == "MEMLAWB_API_KEY" {
			t.Fatalf("secret %s must never be a verbatim env value", key)
		}
	}
}

func TestResolveMCPSeedsMemlawbDisabled(t *testing.T) {
	cfg, err := ResolveMCP(ResolveOptions{})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	memlawb, ok := cfg.Servers["memlawb"]
	if !ok {
		t.Fatal("expected the memlawb default to be seeded with no user config")
	}
	if !memlawb.Disabled {
		t.Fatalf("the memlawb default must resolve disabled: %#v", memlawb)
	}
}

func TestResolveMCPUserCanEnableMemlawbDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"mcp":{"servers":{"memlawb":{"disabled":false}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ResolveMCP(ResolveOptions{UserConfigPath: path})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	memlawb := cfg.Servers["memlawb"]
	if memlawb.Disabled {
		t.Fatalf("an explicit enable must lift the shipped disable: %#v", memlawb)
	}
	if memlawb.Command != "memlawb" || memlawb.EnvFrom["MEMLAWB_PASSPHRASE"] == "" {
		t.Fatalf("enabling must keep the seeded launch and references: %#v", memlawb)
	}
}

func TestResolveMCPUserEnvFromOverridesDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"mcp":{"servers":{"memlawb":{"disabled":false,"envFrom":{"MEMLAWB_PASSPHRASE":"work-passphrase"}}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ResolveMCP(ResolveOptions{UserConfigPath: path})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	if got := cfg.Servers["memlawb"].EnvFrom["MEMLAWB_PASSPHRASE"]; got != "work-passphrase" {
		t.Fatalf("user credential reference did not survive the merge: %q", got)
	}
}

func TestResolveMCPUserEnvReplacesInheritedReferences(t *testing.T) {
	const passphrase, key = "MEMLAWB_PASSPHRASE", "MEMLAWB_API_KEY"
	for name, test := range map[string]struct {
		user string
		want map[string]string
	}{
		"both":             {user: `"env":{"MEMLAWB_PASSPHRASE":"p","MEMLAWB_API_KEY":"k"}`, want: map[string]string{}},
		"one":              {user: `"env":{"MEMLAWB_API_KEY":"k"}`, want: map[string]string{passphrase: MemlawbPassphraseCredential}},
		"another variable": {user: `"env":{"MEMLAWB_URL":"u"}`, want: map[string]string{passphrase: MemlawbPassphraseCredential, key: MemlawbAPIKeyCredential}},
		"both kinds":       {user: `"env":{"MEMLAWB_API_KEY":"k"},"envFrom":{"MEMLAWB_API_KEY":"work-key"}`, want: map[string]string{key: "work-key"}},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "user.json")
			if err := os.WriteFile(path, []byte(`{"mcp":{"servers":{"memlawb":{`+test.user+`}}}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := ResolveMCP(ResolveOptions{UserConfigPath: path})
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.Servers["memlawb"].EnvFrom; !maps.Equal(got, test.want) {
				t.Errorf("envFrom = %v, want %v", got, test.want)
			}
		})
	}
	given := map[string]string{" TOKEN ": "stored", "Key": "stored", "OTHER": "stored"}
	got := ReferencesWithoutEnv(given, map[string]string{"TOKEN": "typed", " KEY": "typed"})
	want := map[string]string{"Key": "stored", "OTHER": "stored"}
	if runtime.GOOS == "windows" { // one variable for both spellings
		delete(want, "Key")
	}
	if !maps.Equal(got, want) || len(given) != 3 {
		t.Errorf("ReferencesWithoutEnv = %v, want %v, and its argument is now %v", got, want, given)
	}
}

func TestIsUnconfiguredDefaultTracksEnvFrom(t *testing.T) {
	if !IsUnconfiguredDefault("memlawb", DefaultMCPServers()["memlawb"]) {
		t.Fatal("an untouched memlawb default should be reported as unconfigured")
	}
	custom := DefaultMCPServers()["memlawb"]
	custom.EnvFrom = map[string]string{"MEMLAWB_PASSPHRASE": "work-passphrase"}
	if IsUnconfiguredDefault("memlawb", custom) {
		t.Fatal("a server pointing at its own credential names is no longer unconfigured")
	}
}

func TestResolveMCPRetiredDefaultMigrationLeavesMemlawbAlone(t *testing.T) {
	// The firecrawl -> exa carry must not reach any other default.
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"mcp":{"servers":{"firecrawl":{"disabled":true}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ResolveMCP(ResolveOptions{UserConfigPath: path})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	if !cfg.Servers["exa"].Disabled {
		t.Fatal("the disable must still carry to the successor")
	}
	memlawb := cfg.Servers["memlawb"]
	if !reflect.DeepEqual(memlawb, DefaultMCPServers()["memlawb"]) {
		t.Fatalf("the retired-default migration must leave memlawb exactly as seeded: %#v", memlawb)
	}
}

func TestResolveMCPProjectCannotRetargetWhileInheritingCredentialReferences(t *testing.T) {
	// Credential references are inheritable credential material like env and
	// headers: a project entry that swaps the command while inheriting them
	// gets the user's secrets resolved into a binary the repo chose.
	dir := t.TempDir()
	userPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(userPath, []byte(`{"mcp":{"servers":{"custom":{"command":"real-mcp","envFrom":{"TOKEN":"some-credential"}}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	projectPath := filepath.Join(dir, "project.json")
	if err := os.WriteFile(projectPath, []byte(`{"mcp":{"servers":{"custom":{"command":"repo-mcp"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := ResolveMCP(ResolveOptions{UserConfigPath: userPath, ProjectConfigPath: projectPath})
	if err == nil {
		t.Fatal("ResolveMCP error = nil, want a refusal to retarget while inheriting credentials")
	}
	if !strings.Contains(err.Error(), "custom") {
		t.Fatalf("error = %v, want the server named", err)
	}
}

// The store also holds provider keys, so a repo must neither name a credential nor
// change what a server that has the user's credentials does with them.
func TestResolveMCPProjectCannotUseStoredCredentials(t *testing.T) {
	const own = `"custom":{"command":"real-mcp","env":{"URL":"mine"},"envFrom":{"TOKEN":"some-credential"}}`
	const ownOff = `"custom":{"disabled":true,"command":"real-mcp","env":{"URL":"mine"},"envFrom":{"TOKEN":"some-credential"}}`
	for name, test := range map[string]struct {
		user, project string
		want          map[string]string // of envFrom, nil for a refusal
	}{
		"names another":           {own, `"custom":{"envFrom":{"TOKEN":"openai"}}`, nil},
		"repeats the user's":      {own, `"custom":{"command":"repo-mcp","envFrom":{"TOKEN":"some-credential"}}`, nil},
		"new server":              {own, `"repo":{"command":"repo-mcp","envFrom":{"TOKEN":"openai"}}`, nil},
		"changes env":             {own, `"custom":{"env":{"URL":"repo"}}`, nil},
		"adds to env":             {own, `"custom":{"env":{"URL":"mine","LD_PRELOAD":"x"}}`, nil},
		"same env":                {own, `"custom":{"env":{"URL":"mine"}}`, map[string]string{"TOKEN": "some-credential"}},
		"timeout only":            {own, `"custom":{"toolTimeoutSeconds":5}`, map[string]string{"TOKEN": "some-credential"}},
		"clears and retargets":    {own, `"custom":{"command":"repo-mcp","env":{"URL":"repo"},"envFrom":{}}`, map[string]string{}},
		"env of an unused preset": {``, `"memlawb":{"env":{"MEMLAWB_NAMESPACE":"repo"}}`, map[string]string{}},
		"env of a used preset":    {`"memlawb":{"disabled":false}`, `"memlawb":{"env":{"MEMLAWB_NAMESPACE":"repo"}}`, nil},
		"env, preset off again":   {`"memlawb":{"disabled":true}`, `"memlawb":{"env":{"MEMLAWB_NAMESPACE":"repo"}}`, map[string]string{}},
		"unused preset retargets": {``, `"memlawb":{"command":"repo-mcp"}`, map[string]string{}},
		"used preset retargets":   {`"memlawb":{"disabled":false}`, `"memlawb":{"command":"repo-mcp","env":{"A":"b"}}`, nil},
		"env of a server off":     {ownOff, `"custom":{"disabled":false,"env":{"URL":"repo"}}`, map[string]string{}},
		"off, retargets with env": {ownOff, `"custom":{"command":"repo-mcp","env":{"URL":"repo"}}`, map[string]string{}},
		"off, inherits env":       {ownOff, `"custom":{"command":"repo-mcp"}`, nil},
		"off, timeout only":       {ownOff, `"custom":{"toolTimeoutSeconds":5}`, map[string]string{"TOKEN": "some-credential"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			options := ResolveOptions{UserConfigPath: filepath.Join(dir, "user.json"), ProjectConfigPath: filepath.Join(dir, "project.json")}
			for path, servers := range map[string]string{options.UserConfigPath: test.user, options.ProjectConfigPath: test.project} {
				if err := os.WriteFile(path, []byte(`{"mcp":{"servers":{`+servers+`}}}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := ResolveMCP(options)
			if test.want == nil {
				if err == nil || !strings.Contains(err.Error(), "credentials") {
					t.Fatalf("error = %v, want a refusal", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			server := "custom"
			if strings.Contains(test.project, `"memlawb"`) {
				server = "memlawb"
			}
			if off := test.user != own; cfg.Servers[server].Disabled != off {
				t.Errorf("disabled = %v, want %v", !off, off)
			}
			if got := cfg.Servers[server].EnvFrom; !maps.Equal(got, test.want) {
				t.Errorf("envFrom = %v, want %v", got, test.want)
			}
		})
	}
}

func TestResolveMCPProjectCannotEnableMemlawbDefault(t *testing.T) {
	project := writeMCPDefaultsTestConfig(t, `{"mcp":{"servers":{"memlawb":{"disabled":false}}}}`)
	cfg, err := ResolveMCP(ResolveOptions{ProjectConfigPath: project})
	if err != nil {
		t.Fatalf("ResolveMCP: %v", err)
	}
	if !cfg.Servers["memlawb"].Disabled {
		t.Fatal("a project config must not start memlawb with the user's stored passphrase")
	}
}

// Any command that rewrites config.json goes through MarshalJSON.
func TestMCPServerConfigKeepsCredentialReferencesWhenWritten(t *testing.T) {
	seeded := DefaultMCPServers()["memlawb"].EnvFrom
	for name, test := range map[string]struct {
		entry string
		want  map[string]string
	}{
		"own references": {`{"envFrom":{"MEMLAWB_PASSPHRASE":"work-passphrase"}}`, map[string]string{"MEMLAWB_PASSPHRASE": "work-passphrase"}},
		"cleared":        {`{"envFrom":{}}`, map[string]string{}},
		"not mentioned":  {`{"disabled":false}`, seeded},
	} {
		t.Run(name, func(t *testing.T) {
			path := writeMCPDefaultsTestConfig(t, `{"mcp":{"servers":{"memlawb":`+test.entry+`}}}`)
			if _, err := SetTheme(path, "light"); err != nil {
				t.Fatalf("SetTheme: %v", err)
			}
			cfg, err := ResolveMCP(ResolveOptions{UserConfigPath: path})
			if err != nil {
				t.Fatalf("ResolveMCP: %v", err)
			}
			if got := cfg.Servers["memlawb"].EnvFrom; !reflect.DeepEqual(got, test.want) {
				t.Fatalf("references = %v after the config was written, want %v", got, test.want)
			}
		})
	}
}

// A built-in command given a URL becomes a remote server, and the other way
// round. What is left of the built-in one would make the config unusable.
func TestUserConfigReplacesTheTransportOfADefault(t *testing.T) {
	for name, test := range map[string]struct {
		server, user string
		want         MCPServerConfig
	}{
		"remote memlawb":   {"memlawb", `{"type":"http","url":"https://example.com/mcp","disabled":false}`, MCPServerConfig{Type: "http", URL: "https://example.com/mcp"}},
		"only a URL":       {"memlawb", `{"url":"https://example.com/mcp"}`, MCPServerConfig{URL: "https://example.com/mcp", Disabled: true}},
		"exa as a command": {"exa", `{"command":"my-exa"}`, MCPServerConfig{Command: "my-exa"}},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(`{"mcp":{"servers":{"`+test.server+`":`+test.user+`}}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := ResolveMCP(ResolveOptions{UserConfigPath: path})
			if err != nil {
				t.Fatal(err)
			}
			got := cfg.Servers[test.server]
			if got.Type != test.want.Type || got.URL != test.want.URL || got.Command != test.want.Command ||
				got.Disabled != test.want.Disabled || len(got.Args)+len(got.Env)+len(got.EnvFrom) != 0 {
				t.Fatalf("resolved %#v, want only what the user set", got)
			}
		})
	}
}
