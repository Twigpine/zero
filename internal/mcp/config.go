package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/Twigpine/zero/internal/config"
)

type ServerType string

const (
	ServerTypeStdio ServerType = "stdio"
	ServerTypeHTTP  ServerType = "http"
	ServerTypeSSE   ServerType = "sse"
)

type Server struct {
	Name    string
	Type    ServerType
	Command string
	Args    []string
	Env     map[string]string
	// EnvFrom maps a child environment variable to the NAME of a credential in
	// Zero's credential store. It carries no secret: the value is fetched at
	// spawn time (connectStdio) and never sits in config or in this struct.
	EnvFrom  map[string]string
	URL      string
	Headers  map[string]string
	Auth     string
	OAuth    *OAuthConfig
	Identity string
	// ToolTimeout bounds one tool call; 0 means defaultToolTimeout. It is not
	// part of Identity: changing how long Zero waits does not make it another
	// server, so saved permissions and logins stay valid.
	ToolTimeout time.Duration
	// ProjectConfigured is true when project config touched this server. Runtime
	// credential lookup uses it to avoid reusing legacy user tokens by name.
	ProjectConfigured bool
	// UnconfiguredDefault is true when this server is one of Zero's built-in
	// defaults (e.g. keyless Exa) that the user never touched in their
	// config — no credentials, no overrides. Callers use it to avoid warning
	// loudly when a server nobody configured fails to connect.
	UnconfiguredDefault bool
}

// maxToolTimeoutSeconds is one day.
const maxToolTimeoutSeconds = 24 * 60 * 60

func NormalizeConfig(cfg config.MCPConfig) ([]Server, error) {
	names := make([]string, 0, len(cfg.Servers))
	for name := range cfg.Servers {
		names = append(names, name)
	}
	sort.Strings(names)

	if err := ValidateUniqueNames(cfg); err != nil {
		return nil, err
	}

	servers := make([]Server, 0, len(names))
	for _, name := range names {
		raw := cfg.Servers[name]
		if raw.Disabled {
			continue
		}
		server, err := normalizeServer(name, raw)
		if err != nil {
			return nil, err
		}
		servers = append(servers, server)
	}
	return servers, nil
}

// ValidateUniqueNames reports two enabled configuration keys that resolve to
// one runtime identity.
//
// THE NORMALIZED NAME IS AN IDENTITY, so it has to be unique. Trimming means
// "docs" and " docs " are two configuration keys and one runtime server, and
// everything downstream keys on the runtime name: tool accounting, the
// skipped-server observations the panel renders, and invalidation. Two rows then
// share one failure, both report the same state, and Go map iteration decides
// which configuration survives.
//
// It is also a confidentiality problem rather than only a wrong status. Each row
// redacts that shared error with ITS OWN configuration, so if the server that
// actually failed echoed a credential, the other row does not have that value
// among its candidates and prints it.
//
// Rejecting is the honest answer: one of the two entries is unreachable whatever
// we do, and an error naming both spellings is something an operator can act on.
// A single padded name still works, because trimming is not the problem; two
// names trimming to one is. A disabled entry claims nothing, matching the rest
// of startup, which skips it before it reaches any of these paths.
//
// Exported because startup splits the configuration before registering it, so
// the two halves normalize separately and a collision that straddles them is
// invisible to either call. A user-configured "  exa" alongside the built-in
// default "exa" is exactly that shape.
func ValidateUniqueNames(cfg config.MCPConfig) error {
	names := make([]string, 0, len(cfg.Servers))
	for name := range cfg.Servers {
		names = append(names, name)
	}
	sort.Strings(names)

	claimed := make(map[string]string, len(names))
	for _, name := range names {
		if cfg.Servers[name].Disabled {
			continue
		}
		canonical := strings.TrimSpace(name)
		if previous, taken := claimed[canonical]; taken {
			return fmt.Errorf(
				"mcp: server names %q and %q both resolve to %q; rename one so each server has its own identity",
				previous, name, canonical)
		}
		claimed[canonical] = name
	}
	return nil
}

func normalizeServer(name string, raw config.MCPServerConfig) (Server, error) {
	name = strings.TrimSpace(name)
	if err := ValidateServerName(name); err != nil {
		return Server{}, err
	}

	serverType := ServerType(strings.ToLower(strings.TrimSpace(raw.Type)))
	if serverType == "" {
		// When type is omitted, a URL makes the server use HTTP validation; otherwise
		// command-based stdio remains the default.
		if strings.TrimSpace(raw.URL) != "" {
			serverType = ServerTypeHTTP
		} else {
			serverType = ServerTypeStdio
		}
	}

	auth := strings.ToLower(strings.TrimSpace(raw.Auth))
	server := Server{
		Name:                name,
		Type:                serverType,
		Command:             strings.TrimSpace(raw.Command),
		Args:                trimStringSlice(raw.Args),
		Env:                 copyStringMap(raw.Env),
		EnvFrom:             copyStringMap(raw.EnvFrom),
		URL:                 strings.TrimSpace(raw.URL),
		Headers:             copyStringMap(raw.Headers),
		Auth:                auth,
		OAuth:               normalizeOAuthConfig(raw.OAuth),
		ProjectConfigured:   raw.ProjectConfigured,
		UnconfiguredDefault: config.IsUnconfiguredDefault(name, raw),
	}

	if raw.ToolTimeoutSeconds < 0 || raw.ToolTimeoutSeconds > maxToolTimeoutSeconds {
		return Server{}, fmt.Errorf("MCP server %s toolTimeoutSeconds must be between 0 and %d", server.Name, maxToolTimeoutSeconds)
	}
	server.ToolTimeout = time.Duration(raw.ToolTimeoutSeconds) * time.Second

	switch server.Type {
	case ServerTypeStdio:
		if server.Command == "" {
			return Server{}, fmt.Errorf("MCP server %s requires command for stdio transport", server.Name)
		}
		if server.URL != "" {
			return Server{}, fmt.Errorf("MCP server %s url is only supported for http or sse transports", server.Name)
		}
		if len(server.Headers) > 0 {
			return Server{}, fmt.Errorf("MCP server %s headers are only supported for http or sse transports", server.Name)
		}
		if server.Auth != "" {
			return Server{}, fmt.Errorf("MCP server %s auth is only supported for http or sse transports", server.Name)
		}
	case ServerTypeHTTP, ServerTypeSSE:
		if server.URL == "" {
			return Server{}, fmt.Errorf("MCP server %s requires url for %s transport", server.Name, server.Type)
		}
		if server.Command != "" || len(server.Args) > 0 {
			return Server{}, fmt.Errorf("MCP server %s command and args are only supported for stdio transport", server.Name)
		}
		if len(server.Env) > 0 {
			return Server{}, fmt.Errorf("MCP server %s env is only supported for stdio transport", server.Name)
		}
		if len(server.EnvFrom) > 0 {
			return Server{}, fmt.Errorf("MCP server %s envFrom is only supported for stdio transport", server.Name)
		}
		if err := validateHTTPURL(server.Name, server.URL); err != nil {
			return Server{}, err
		}
	default:
		return Server{}, fmt.Errorf("MCP server %s has unsupported type %q", server.Name, raw.Type)
	}

	if server.Auth != "" && server.Auth != ServerAuthOAuth {
		return Server{}, fmt.Errorf("MCP server %s has unsupported auth %q", server.Name, raw.Auth)
	}

	server.Identity = computeServerIdentity(server)
	return server, nil
}

// normalizeOAuthConfig converts a raw config OAuth block into the mcp package's
// OAuthConfig, trimming endpoint and identifier fields. Credential values are
// preserved verbatim.
func normalizeOAuthConfig(raw *config.MCPOAuthConfig) *OAuthConfig {
	if raw == nil {
		return nil
	}
	return &OAuthConfig{
		ClientID:              strings.TrimSpace(raw.ClientID),
		ClientSecret:          raw.ClientSecret,
		Scopes:                trimStringSlice(raw.Scopes),
		AuthorizationEndpoint: strings.TrimSpace(raw.AuthorizationEndpoint),
		TokenEndpoint:         strings.TrimSpace(raw.TokenEndpoint),
		RegistrationEndpoint:  strings.TrimSpace(raw.RegistrationEndpoint),
		IssuerURL:             strings.TrimSpace(raw.IssuerURL),
	}
}

func validateHTTPURL(serverName string, value string) error {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" {
		return fmt.Errorf("MCP server %s url must be a valid http or https URL", serverName)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("MCP server %s url must use http or https", serverName)
	}
	return nil
}

func computeServerIdentity(server Server) string {
	canonical := struct {
		Type    ServerType        `json:"type"`
		Command string            `json:"command,omitempty"`
		Args    []string          `json:"args,omitempty"`
		Env     map[string]string `json:"env,omitempty"`
		EnvFrom map[string]string `json:"envFrom,omitempty"`
		URL     string            `json:"url,omitempty"`
		Headers map[string]string `json:"headers,omitempty"`
		Auth    string            `json:"auth,omitempty"`
		OAuth   *OAuthConfig      `json:"oauth,omitempty"`
	}{
		Type:    server.Type,
		Command: server.Command,
		Args:    append([]string{}, server.Args...),
		Env:     copyStringMap(server.Env),
		EnvFrom: copyStringMap(server.EnvFrom),
		URL:     server.URL,
		Headers: copyStringMap(server.Headers),
		Auth:    server.Auth,
		OAuth:   server.OAuth,
	}
	// Marshal cannot fail for this canonical shape because it only contains
	// JSON-serializable primitive, slice, and map fields.
	data, _ := json.Marshal(canonical)
	sum := sha256.Sum256(data)
	// The first 32 hex characters give a stable 128-bit identity while keeping
	// permission records compact.
	return hex.EncodeToString(sum[:])[:32]
}

func trimStringSlice(values []string) []string {
	if values == nil {
		return nil
	}
	trimmed := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		trimmed = append(trimmed, value)
	}
	return trimmed
}

// copyStringMap trims and filters keys while preserving values verbatim. Env
// and header values may intentionally contain surrounding whitespace, unlike
// scalar fields such as Command and URL.
func copyStringMap(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	copied := make(map[string]string, len(values))
	for key, value := range values {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		copied[key] = value
	}
	if len(copied) == 0 {
		return nil
	}
	return copied
}
