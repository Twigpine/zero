package mcp

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/config"
)

func TestToolTimeoutSecondsReachesTheServer(t *testing.T) {
	normalize := func(raw string) (Server, error) {
		t.Helper()
		var server config.MCPServerConfig
		if err := json.Unmarshal([]byte(raw), &server); err != nil {
			t.Fatal(err)
		}
		// config.json is rewritten on every settings change; the value must
		// survive that.
		saved, err := json.Marshal(server)
		if err != nil {
			t.Fatal(err)
		}
		server = config.MCPServerConfig{}
		if err := json.Unmarshal(saved, &server); err != nil {
			t.Fatal(err)
		}
		servers, err := NormalizeConfig(config.MCPConfig{Servers: map[string]config.MCPServerConfig{"docs": server}})
		if err != nil {
			return Server{}, err
		}
		return servers[0], nil
	}

	plain, err := normalize(`{"command":"docs-mcp"}`)
	if err != nil {
		t.Fatal(err)
	}
	slow, err := normalize(`{"command":"docs-mcp","toolTimeoutSeconds":900}`)
	if err != nil {
		t.Fatal(err)
	}
	if plain.ToolTimeout != 0 || slow.ToolTimeout != 15*time.Minute {
		t.Fatalf("limits = %v and %v, want 0 and 15m", plain.ToolTimeout, slow.ToolTimeout)
	}
	if plain.Identity != slow.Identity {
		t.Fatal("changing the limit changed the server identity, which drops saved permissions and logins")
	}
	for _, bad := range []string{"-1", "86401"} {
		if _, err := normalize(`{"command":"docs-mcp","toolTimeoutSeconds":` + bad + `}`); err == nil || !strings.Contains(err.Error(), "toolTimeoutSeconds") {
			t.Errorf("toolTimeoutSeconds %s: err = %v, want a config error", bad, err)
		}
	}
}
