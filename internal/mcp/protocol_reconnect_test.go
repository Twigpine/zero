package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestHTTPRenegotiatesProtocolAfterServerRestart(t *testing.T) {
	var generation, inits, calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var message rpcMessage
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		version := "2025-03-26"
		if generation.Load() != 0 {
			version = "2025-11-25"
		}
		session := fmt.Sprintf("session-%d", generation.Load())
		reply := func(result string) {
			w.Header().Set("Content-Type", "application/json")
			id, _ := json.Marshal(message.ID)
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, id, result)
		}
		if message.Method == "initialize" {
			inits.Add(1)
			if r.Header.Get("Mcp-Session-Id") != "" || r.Header.Get("MCP-Protocol-Version") != "" {
				t.Error("initialize reused a session or protocol header")
				http.Error(w, "stale initialize headers", http.StatusBadRequest)
				return
			}
			w.Header().Set("Mcp-Session-Id", session)
			reply(fmt.Sprintf(`{"protocolVersion":%q,"capabilities":{},"serverInfo":{"name":"fixture","version":"1"}}`, version))
			return
		}
		if r.Header.Get("Mcp-Session-Id") != session {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		if r.Header.Get("MCP-Protocol-Version") != version {
			t.Error("request did not use the newly negotiated protocol")
			http.Error(w, "wrong protocol header", http.StatusBadRequest)
			return
		}
		if message.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		calls.Add(1)
		reply(`{"content":[{"type":"text","text":"pong"}]}`)
	}))
	defer server.Close()
	client, err := Connect(context.Background(), Server{Name: "fixture", Type: ServerTypeHTTP, URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	if _, err := client.CallTool(context.Background(), "ping", nil); err != nil {
		t.Fatalf("initial call: %v", err)
	}
	generation.Store(1)
	result, err := client.CallTool(context.Background(), "ping", nil)
	if err != nil {
		t.Fatalf("call after restart: %v", err)
	}
	if TextContent(result.Content) != "pong" || inits.Load() != 2 || calls.Load() != 2 {
		t.Fatalf("result=%q initializes=%d calls=%d; want pong, two initializes and two calls", TextContent(result.Content), inits.Load(), calls.Load())
	}
}
