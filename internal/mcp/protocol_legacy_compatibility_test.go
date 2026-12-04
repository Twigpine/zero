package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// These fixtures use the public connection path and compile against main.
// Every successful row represents a server that already connects on main.
func TestHTTPProtocolLegacyCompatibility(t *testing.T) {
	for _, mode := range []string{
		"counteroffer", "spec_error", "spec_error_400", "no_list", "invalid_params",
		"must_be", "plain_400", "supported_message", "missing_version", "old_counteroffer", "echo",
		"validation_422", "spec_error_422", "plain_406", "plain_500",
	} {
		t.Run(mode, func(t *testing.T) {
			var mu sync.Mutex
			var proposals []string
			var initialized bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				message := readHTTPRPCMessage(t, r)
				if message.Method != "initialize" {
					if message.Method == "notifications/initialized" {
						initialized = true
						w.WriteHeader(http.StatusAccepted)
					} else {
						writeHTTPRPCResponse(t, w, message.ID, map[string]any{"tools": []any{}})
					}
					return
				}
				var params struct {
					Version string `json:"protocolVersion"`
				}
				if err := json.Unmarshal(message.Params, &params); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				proposals = append(proposals, params.Version)
				switch mode {
				case "counteroffer":
					writeHTTPRPCResponse(t, w, message.ID, map[string]any{"protocolVersion": "2024-11-05"})
					return
				case "missing_version":
					writeHTTPRPCResponse(t, w, message.ID, map[string]any{})
					return
				case "old_counteroffer":
					writeHTTPRPCResponse(t, w, message.ID, map[string]any{"protocolVersion": "2024-10-07"})
					return
				case "echo":
					writeHTTPRPCResponse(t, w, message.ID, map[string]any{"protocolVersion": params.Version})
					return
				}
				if params.Version == "2024-11-05" {
					writeHTTPRPCResponse(t, w, message.ID, map[string]any{"protocolVersion": params.Version})
					return
				}
				status := map[string]int{"plain_400": 400, "validation_422": 422, "plain_406": 406, "plain_500": 500}[mode]
				if status != 0 {
					body := "legacy server refused the proposal"
					if mode == "validation_422" {
						body = `{"detail":[{"loc":["body","params","protocolVersion"],"msg":"unsupported value"}]}`
					}
					http.Error(w, body, status)
					return
				}
				rejection := map[string]any{"code": -32602, "message": "Unsupported protocol version"}
				switch mode {
				case "spec_error", "spec_error_400", "spec_error_422":
					rejection["data"] = map[string]any{"supported": []string{"2024-11-05"}, "requested": params.Version}
				case "invalid_params":
					rejection["message"] = "Invalid params"
				case "must_be":
					rejection["message"] = "protocolVersion must be 2024-11-05"
				case "supported_message":
					rejection["message"] = "Unsupported protocol version. Supported versions: 2024-11-05"
				}
				w.Header().Set("Content-Type", "application/json")
				if mode == "spec_error_400" {
					w.WriteHeader(http.StatusBadRequest)
				} else if mode == "spec_error_422" {
					w.WriteHeader(http.StatusUnprocessableEntity)
				}
				if err := json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": message.ID, "error": rejection}); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			client, err := Connect(ctx, Server{Name: "legacy-compatibility", Type: ServerTypeHTTP, URL: server.URL})
			if client != nil {
				defer client.Close()
			}
			if mode == "old_counteroffer" {
				if err == nil || !strings.Contains(err.Error(), "2024-10-07") {
					t.Fatalf("unsupported counteroffer: %v", err)
				}
				mu.Lock()
				defer mu.Unlock()
				if initialized {
					t.Fatal("sent initialized after an unsupported counteroffer")
				}
				return
			}
			if err != nil {
				t.Fatalf("legacy server no longer connects: %v", err)
			}
			if _, err := client.ListTools(ctx); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !initialized || len(proposals) > 2 {
				t.Fatalf("initialized=%v proposals=%v; want a bounded successful connection", initialized, proposals)
			}
		})
	}
}

func TestHTTPProtocolAuthenticationFailureIsNotRetried(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		for _, structured := range []bool{false, true} {
			var mu sync.Mutex
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				calls++
				if structured {
					message := readHTTPRPCMessage(t, r)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(status)
					_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": message.ID,
						"error": map[string]any{"code": -32602, "message": "Unsupported protocol version",
							"data": map[string]any{"supported": []string{"2024-11-05"}}}})
				} else {
					http.Error(w, "authentication refused", status)
				}
			}))
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			client, err := Connect(ctx, Server{Name: "auth-refusal", Type: ServerTypeHTTP, URL: server.URL})
			if client != nil {
				_ = client.Close()
			}
			cancel()
			server.Close()
			mu.Lock()
			if err == nil || calls != 1 {
				t.Errorf("HTTP %d: calls=%d error=%v; want one failed request", status, calls, err)
			}
			mu.Unlock()
		}
	}
}
