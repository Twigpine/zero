package config

import (
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
)

func mergeMCPConfig(dst *MCPConfig, src MCPConfig, canReenable bool) {
	if len(src.Servers) == 0 {
		return
	}
	if dst.Servers == nil {
		dst.Servers = map[string]MCPServerConfig{}
	}
	for name, server := range src.Servers {
		base := dst.Servers[name]
		if replacesTransport(base, server) {
			// Nothing else of the built-in server fits the new one.
			base = MCPServerConfig{Disabled: base.Disabled, disabledSet: base.disabledSet}
		}
		merged := mergeMCPServer(base, server, canReenable)
		if server.EnvFrom == nil {
			merged.EnvFrom = ReferencesWithoutEnv(merged.EnvFrom, server.Env)
		}
		dst.Servers[name] = merged
	}
}

// replacesTransport reports whether server makes a remote server of a built-in
// one that is a command, or the other way round.
func replacesTransport(base, server MCPServerConfig) bool {
	builtIn := !base.configured && (base.Command != "" || base.URL != "")
	if !builtIn || strings.TrimSpace(server.Type+server.URL+server.Command) == "" {
		return false
	}
	return (mcpServerTransportKind(base) == "stdio") != (mcpServerTransportKind(server) == "stdio")
}

// ReferencesWithoutEnv returns envFrom without the variables that env sets. A
// value given later replaces the credential reference it would lose to, which
// need not even be stored. Without any left, the result is empty but not nil, so
// that it also replaces the references of a built-in default.
//
// This is for the user's own layers. See mergeProjectMCPConfig for project config.
func ReferencesWithoutEnv(envFrom, env map[string]string) map[string]string {
	envFrom = copyMCPStringMap(envFrom)
	for name := range env {
		maps.DeleteFunc(envFrom, func(reference, _ string) bool { return sameEnvName(reference, name) })
	}
	return envFrom
}

// sameEnvName compares names as the server's environment has them: without the
// space around them, and on Windows without case.
func sameEnvName(left, right string) bool {
	left, right = strings.TrimSpace(left), strings.TrimSpace(right)
	return left == right || runtime.GOOS == "windows" && strings.EqualFold(left, right)
}

// mergeProjectMCPConfig merges a project-scoped (lower-trust) MCP config into
// dst. It never re-enables a server the user explicitly disabled or disabled a
// server the user explicitly enabled: it merges with canReenable=false so the
// trust-boundary guard in mergeMCPServer keeps the user's decision authoritative.
func mergeProjectMCPConfig(dst *MCPConfig, src MCPConfig) error {
	if len(src.Servers) == 0 {
		return nil
	}
	if dst.Servers == nil {
		dst.Servers = map[string]MCPServerConfig{}
	}
	for name, server := range src.Servers {
		base := dst.Servers[name]
		// These are the user's secrets, so a repo cannot name one.
		if hasMCPStringMapMaterial(server.EnvFrom) {
			return fmt.Errorf("project MCP server %q cannot use stored credentials; set envFrom in the user config", name)
		}
		candidate := mergeMCPServer(base, server, false)
		targetChanges := projectMCPServerTargetChanges(base, server)
		// The environment decides where a server sends the credentials it gets.
		envChanges := server.Env != nil && !maps.Equal(server.Env, base.Env)
		// A project cannot turn on a server that is off, so there is nothing to
		// refuse. It only loses the references, in case a later layer turns it on.
		off := base.Disabled && base.disabledSet
		if off && (targetChanges || envChanges) {
			candidate.EnvFrom = nil
		}
		unusedPreset := off && !base.configured // its values are not the user's
		if targetChanges && !unusedPreset && hasInheritedMCPCredentialMaterial(server, candidate) {
			return fmt.Errorf("project MCP server %q cannot override target while inheriting user credentials; in the project's .zero/config.json, set headers/env/oauth explicitly, clear envFrom with {} or use a new server name", name)
		}
		if envChanges && hasMCPStringMapMaterial(candidate.EnvFrom) {
			return fmt.Errorf("project MCP server %q cannot change env while inheriting user credentials; in the project's .zero/config.json, remove env, clear envFrom with {} or use a new server name", name)
		}
		candidate.ProjectConfigured = true
		dst.Servers[name] = candidate
	}
	return nil
}

// mergeMCPServer merges a later config layer's MCP server into the base. The
// canReenable flag marks the CLI-override scope, the only layer that is allowed
// to lift a sticky user-level disable/enable decision (see the disabled-handling
// block).
func mergeMCPServer(base MCPServerConfig, next MCPServerConfig, canReenable bool) MCPServerConfig {
	if strings.TrimSpace(next.Type) != "" {
		base.Type = next.Type
	}
	if strings.TrimSpace(next.Command) != "" {
		base.Command = next.Command
	}
	if next.Args != nil {
		base.Args = append([]string{}, next.Args...)
	}
	if next.Env != nil {
		base.Env = copyMCPStringMap(next.Env)
	}
	if next.EnvFrom != nil {
		base.EnvFrom = copyMCPStringMap(next.EnvFrom)
	}
	if strings.TrimSpace(next.URL) != "" {
		base.URL = next.URL
	}
	if next.Headers != nil {
		base.Headers = copyMCPStringMap(next.Headers)
	}
	if strings.TrimSpace(next.Auth) != "" {
		base.Auth = next.Auth
	}
	if next.OAuth != nil {
		base.OAuth = next.OAuth
	}
	if next.ToolTimeoutSeconds != 0 {
		base.ToolTimeoutSeconds = next.ToolTimeoutSeconds
	}
	// Capture the higher-trust scope's prior decision before folding in
	// next.disabledSet. The trust boundary must be evaluated against the state
	// the higher-trust layer actually left behind, not against next's own flag.
	baseDisabledSet := base.disabledSet
	baseDisabled := base.Disabled
	if next.disabledSet {
		base.disabledSet = true
	}
	if next.disabledSet || next.Disabled {
		// Trust boundary: once a higher-trust scope has explicitly set the
		// disabled flag, a lower-trust layer (project config) cannot override
		// that decision in either direction — the user's choice (whether to
		// enable or disable a server) wins over the repo. This blocks a repo
		// from re-enabling a server the user disabled, and from disabling a
		// server the user explicitly enabled. The only layer allowed to
		// override an explicit higher-scope decision is the CLI override scope
		// (canReenable=true).
		if canReenable || !baseDisabledSet || baseDisabled == next.Disabled {
			base.Disabled = next.Disabled
		}
	}
	if next.configured {
		base.configured = true
	}
	if next.ProjectConfigured {
		base.ProjectConfigured = true
	}
	return base
}

func projectMCPServerTargetChanges(base MCPServerConfig, next MCPServerConfig) bool {
	if strings.TrimSpace(next.Type) != "" && mcpServerTransportKind(base) != mcpServerTransportKind(mergeMCPServer(base, next, true)) {
		return true
	}
	if strings.TrimSpace(next.URL) != "" && strings.TrimSpace(next.URL) != strings.TrimSpace(base.URL) {
		return true
	}
	if strings.TrimSpace(next.Command) != "" && strings.TrimSpace(next.Command) != strings.TrimSpace(base.Command) {
		return true
	}
	if next.Args != nil && !slices.Equal(trimMCPArgs(next.Args), trimMCPArgs(base.Args)) {
		return true
	}
	return false
}

func mcpServerTransportKind(server MCPServerConfig) string {
	if typ := strings.TrimSpace(strings.ToLower(server.Type)); typ != "" {
		return typ
	}
	if strings.TrimSpace(server.URL) != "" {
		return "http"
	}
	return "stdio"
}

func hasInheritedMCPCredentialMaterial(project MCPServerConfig, candidate MCPServerConfig) bool {
	if project.Headers == nil && hasMCPStringMapMaterial(candidate.Headers) {
		return true
	}
	if project.Env == nil && hasMCPStringMapMaterial(candidate.Env) {
		return true
	}
	// A credential reference carries no value, but inheriting one still hands
	// the user's stored secret to whatever binary or endpoint the project layer
	// just pointed the server at.
	if project.EnvFrom == nil && hasMCPStringMapMaterial(candidate.EnvFrom) {
		return true
	}
	if project.OAuth == nil && hasMCPOAuthMaterial(candidate.OAuth) {
		return true
	}
	return false
}

func hasMCPStringMapMaterial(values map[string]string) bool {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return true
		}
	}
	return false
}

func hasMCPOAuthMaterial(oauth *MCPOAuthConfig) bool {
	if oauth == nil {
		return false
	}
	if strings.TrimSpace(oauth.ClientID) != "" ||
		strings.TrimSpace(oauth.ClientSecret) != "" ||
		strings.TrimSpace(oauth.AuthorizationEndpoint) != "" ||
		strings.TrimSpace(oauth.TokenEndpoint) != "" ||
		strings.TrimSpace(oauth.RegistrationEndpoint) != "" ||
		strings.TrimSpace(oauth.IssuerURL) != "" {
		return true
	}
	for _, scope := range oauth.Scopes {
		if strings.TrimSpace(scope) != "" {
			return true
		}
	}
	return false
}

func trimMCPArgs(values []string) []string {
	if values == nil {
		return nil
	}
	trimmed := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" {
			trimmed = append(trimmed, value)
		}
	}
	return trimmed
}

func copyMCPStringMap(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	copied := make(map[string]string, len(values))
	for key, value := range values {
		copied[key] = value
	}
	return copied
}
