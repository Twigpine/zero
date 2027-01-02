package config

import (
	"os"
	"reflect"
	"strings"

	"github.com/Twigpine/zero/internal/aimlapi"
	"github.com/Twigpine/zero/internal/sandbox"
)

// DefaultMCPServers returns the MCP servers Zero ships built in. Exa is ENABLED
// by default so web search and page fetching work out of the box with no setup
// and no API key. They are seeded before user/project config is merged (see
// ResolveMCP), so a user can override any field — for example add an API-key
// header to lift Exa's anonymous rate limit — or disable it entirely with
// `zero mcp disable <name>` (which writes `"disabled": true`).
//
// Exa's hosted MCP server works anonymously with rate limits. Users can add an
// Exa API key for higher limits.
//
// The AI/ML API server ships DISABLED: its tool runs and generations are billed
// to the user's AI/ML API balance, so it only connects after
// `zero mcp enable aimlapi` (which writes `"disabled": false`). The disable is
// marked as explicitly set so the lower-trust project layer cannot lift it
// (see mergeMCPServer); only the user and CLI-override scopes can. The key is
// attached per request by the MCP client and is never part of this config.
//
// memlawb ships DISABLED too, because it cannot run without a
// passphrase and a service key, which only the user can supply. Its two secrets
// are credential references (EnvFrom), so `zero mcp secret set` puts the values
// in the credential store and config.json only ever names them:
//
//	zero mcp enable memlawb
//	zero mcp secret set memlawb-passphrase
//	zero mcp secret set memlawb-api-key
func DefaultMCPServers() map[string]MCPServerConfig {
	return map[string]MCPServerConfig{
		"exa": {
			Type: "http",
			URL:  "https://mcp.exa.ai/mcp",
		},
		"memlawb": {
			Type:    "stdio",
			Command: "memlawb",
			Args:    []string{"mcp"},
			Env: map[string]string{
				"MEMLAWB_URL":       "https://memory.gitlawb.com",
				"MEMLAWB_NAMESPACE": "user:me",
			},
			EnvFrom: map[string]string{
				"MEMLAWB_PASSPHRASE": MemlawbPassphraseCredential,
				"MEMLAWB_API_KEY":    MemlawbAPIKeyCredential,
			},
			Disabled:    true,
			disabledSet: true,
		},
		"aimlapi": {
			Type:        "http",
			URL:         aimlapi.MCPServerURL,
			Disabled:    true,
			disabledSet: true,
		},
	}
}

const (
	// MemlawbPassphraseCredential and MemlawbAPIKeyCredential are the credential
	// store names the seeded memlawb entry points at. They are names, never
	// values.
	MemlawbPassphraseCredential = "memlawb-passphrase"
	MemlawbAPIKeyCredential     = "memlawb-api-key"

	// MemlawbMinimumVersion is the oldest memlawb release whose `memlawb mcp`
	// reads MEMLAWB_PASSPHRASE from its environment. `zero mcp enable memlawb`
	// prints it because the failure mode is otherwise unreadable: an older zero
	// binary drops the unknown envFrom field when it reads config.json and
	// preserves it when it rewrites the file, so the child dies on its
	// missing-passphrase check with nothing pointing at the stale binary.
	MemlawbMinimumVersion = "0.1.0"
)

// IsDefaultMCPServerDisabled reports whether name is a built-in default that
// ships disabled, so enabling it has to be written out as `"disabled": false`
// rather than by dropping the flag.
func IsDefaultMCPServerDisabled(name string) bool {
	return DefaultMCPServers()[strings.TrimSpace(name)].Disabled
}

// IsDefaultMCPServer reports whether name is one of Zero's built-in default MCP
// servers. The config commands use it so a default can be disabled/enabled even
// though it is not written to the user's config file until overridden.
func IsDefaultMCPServer(name string) bool {
	_, ok := DefaultMCPServers()[strings.TrimSpace(name)]
	return ok
}

// IsUnconfiguredDefault reports whether server is one of Zero's built-in
// defaults that the user never wrote an entry for in their config — i.e. it is
// running with whatever Zero ships (e.g. keyless Exa, no credentials).
//
// Both conditions below must hold:
//   - !server.configured: the user's JSON never declared an object for this
//     server key at all (set by MCPServerConfig.UnmarshalJSON only when it
//     actually ran for this key). Any explicit action — including a
//     disable/enable toggle like `zero mcp enable exa` that leaves the
//     resolved value unchanged — sets configured, so it always counts as
//     user-configured, even though the value comparison below could not tell
//     the difference on its own.
//   - reflect.DeepEqual(def, server): the value still matches the default.
//     This is the fallback for callers that construct MCPServerConfig
//     directly rather than through the JSON/merge pipeline (server.configured
//     is then always false) — without it, any hand-built config with
//     different field values would be misreported as unconfigured.
//
// Callers use this to tell "server we turned on for the user" apart from
// "server the user configured themselves," e.g. to avoid warning loudly when
// an out-of-the-box default that was never given credentials fails to connect.
func IsUnconfiguredDefault(name string, server MCPServerConfig) bool {
	def, ok := DefaultMCPServers()[strings.TrimSpace(name)]
	return ok && !server.configured && reflect.DeepEqual(def, server)
}

// retiredDefaultMCPServer describes a built-in default Zero no longer ships.
type retiredDefaultMCPServer struct {
	// successor is the default that replaced it.
	successor string
	// shipped is the value Zero used to seed for this name. A user entry
	// written while the default was still shipped may name only an override
	// (a header, say) and rely on these fields for the rest, so they have to
	// outlive the default itself.
	shipped MCPServerConfig
}

// retiredDefaultMCPServers maps a retired built-in default to what replaced it
// and to the value Zero used to ship for it.
var retiredDefaultMCPServers = map[string]retiredDefaultMCPServer{
	"firecrawl": {
		successor: "exa",
		shipped: MCPServerConfig{
			Type: "http",
			URL:  "https://mcp.firecrawl.dev/v2/mcp",
		},
	},
}

// migrateRetiredDefaultMCPServers keeps an upgrade across a default-provider
// swap from changing what the user's config means. It handles the two ways a
// rename can break a config written against the old default:
//
//   - A user who ran `zero mcp disable <old default>` made an explicit choice
//     not to open that outbound connection. Without carrying that decision to
//     the successor, the upgrade re-opens it under the new name — and because
//     the replacement looks like an untouched default, even the startup
//     warning stays quiet (see IsUnconfiguredDefault and issue #552).
//   - A user who customized the old default could name only the field they
//     were changing, because the seeded default supplied the transport. Once
//     the default stops being seeded that entry resolves to a server with no
//     type, url, or command, which fails NormalizeConfig and takes the whole
//     startup down rather than just that one server.
//
// It runs immediately after the user layer merges (see ResolveMCP), which
// scopes it to user-level decisions — the only scope whose disable is sticky.
// The carried-over disable applies only when the user never declared the
// successor themselves: an explicit `exa` entry wins whether it enables or
// disables. Because the disable is recorded as a user-level decision, the
// lower-trust project layer cannot lift it, while `zero mcp enable exa` still
// can (the CLI override scope merges with canReenable=true).
func migrateRetiredDefaultMCPServers(cfg *MCPConfig) {
	for name, retired := range retiredDefaultMCPServers {
		entry, ok := cfg.Servers[name]
		if !ok {
			continue
		}
		if inheritsRetiredTransport(entry) {
			// Re-seed what Zero used to ship underneath the user's fields, so a
			// partial entry still resolves to the complete server it named when
			// it was written. Their own values still win — this only fills the
			// gap the retired default used to cover.
			entry = mergeMCPServer(retired.shipped, entry, true)
			cfg.Servers[name] = entry
		}
		if !entry.disabledSet || !entry.Disabled {
			continue
		}
		replacement, ok := cfg.Servers[retired.successor]
		if !ok || replacement.configured {
			continue
		}
		replacement.Disabled = true
		replacement.disabledSet = true
		cfg.Servers[retired.successor] = replacement
	}
}

// inheritsRetiredTransport reports whether entry named no transport of its own
// — no type, url, command, or args — and so relied entirely on the retired
// default to supply one.
//
// Anything else is a complete definition the user owns (a self-hosted url, a
// stdio command) and must be left alone: grafting the retired default's http
// type onto an entry that names a command produces a server that is rejected
// outright, turning a working config into a startup failure.
func inheritsRetiredTransport(entry MCPServerConfig) bool {
	return strings.TrimSpace(entry.Type) == "" &&
		strings.TrimSpace(entry.URL) == "" &&
		strings.TrimSpace(entry.Command) == "" &&
		len(entry.Args) == 0
}

// lacksDefaultSecrets reports whether server still runs the command of the
// built-in server called name, but gets none of the secrets that one refers to.
// They may also come from Zero's own environment. Some of them are enough,
// because a memlawb of one's own needs no API key.
func lacksDefaultSecrets(name string, server MCPServerConfig) bool {
	preset := DefaultMCPServers()[name]
	if len(preset.EnvFrom) == 0 || strings.TrimSpace(server.Command) != preset.Command {
		return false
	}
	for variable := range preset.EnvFrom {
		// A server only inherits what is left after the filter.
		if value := os.Getenv(variable); value != "" && len(sandbox.ScrubSensitiveEnv([]string{variable + "=" + value})) > 0 {
			return false
		}
		for _, given := range []map[string]string{server.EnvFrom, server.Env} {
			for key, value := range given {
				if sameEnvName(key, variable) && strings.TrimSpace(value) != "" {
					return false
				}
			}
		}
	}
	return true
}
