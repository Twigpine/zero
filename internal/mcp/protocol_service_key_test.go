package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/aimlapi"
)

func TestInjectedKeyHTTPRejectionRetainsOnlySupportedVersionHints(t *testing.T) {
	for _, transport := range []ServerType{ServerTypeHTTP, ServerTypeSSE} {
		for _, tc := range []struct {
			name     string
			status   int
			id       int
			oversize bool
			want     string
		}{
			{"rpc400", 400, 1, false, "2025-06-18"},
			{"rpc422", 422, 1, false, "2025-06-18"},
			{"wrong ID", 400, 2, false, legacyProtocolVersion},
			{"oversize", 400, 1, true, legacyProtocolVersion},
		} {
			t.Run(fmt.Sprintf("%s/%s", transport, tc.name), func(t *testing.T) {
				server := aimlapiTestServer("aimlapi", aimlapi.MCPServerURL)
				server.Type = transport
				httpRequest, err := http.NewRequest(http.MethodPost, server.URL, nil)
				if err != nil {
					t.Fatal(err)
				}
				httpRequest.Header.Set("Authorization", "Bearer "+scrubTestKey)
				if !sentAIMLAPIServiceKey(server, httpRequest) {
					t.Fatal("fixture did not reach the injected-key branch")
				}
				body := rpcReply(json.RawMessage(fmt.Sprint(tc.id)), "error", map[string]any{
					"code": -32602, "message": "Unsupported protocol version; echoed " + scrubTestKey,
					"data": map[string]any{"supported": []string{"2099-01-01", scrubTestKey + "2025-06-18", "2025-06-18"}, "echo": scrubTestKey[:8]},
				})
				if tc.oversize {
					body += strings.Repeat(" ", 64*1024)
				}
				var proposals []string
				version, err := negotiateProtocol(context.Background(), func(_ context.Context, method string, params any, _ any) error {
					proposal := params.(map[string]any)["protocolVersion"].(string)
					proposals = append(proposals, proposal)
					if proposal == tc.want {
						return nil
					}
					response := fakeHTTPResponse(httpRequest, tc.status, body)
					defer response.Body.Close()
					rejection := httpRPCStatusError(server, response, rpcMessage{ID: 1, Method: method}, scrubTestKey)
					var rpc *rpcError
					if errors.As(rejection, &rpc) {
						t.Fatal("injected-key response retained the server's RPC error")
					}
					for cause := rejection; cause != nil; cause = errors.Unwrap(cause) {
						if !strings.Contains(cause.Error(), "response body omitted") || strings.Contains(cause.Error(), scrubTestKey[:8]) {
							t.Fatalf("server body escaped omission policy: %s", cause.Error())
						}
					}
					return rejection
				})
				if err != nil || version != tc.want {
					t.Fatalf("negotiated %q: %v; want %s", version, err, tc.want)
				}
				if want := []string{clientProtocolVersions[0], tc.want}; !reflect.DeepEqual(proposals, want) {
					t.Fatalf("proposals=%v want=%v", proposals, want)
				}
			})
		}
	}
}

func TestHTTPRejectionStopsForExplicitUnrelatedRPCFailures(t *testing.T) {
	for _, transport := range []ServerType{ServerTypeHTTP, ServerTypeSSE} {
		for _, injected := range []bool{false, true} {
			for _, status := range []int{400, 422} {
				for _, hints := range []bool{false, true} {
					for _, kind := range []string{"authentication", "missing field", "generic invalid params"} {
						t.Run(fmt.Sprintf("%s/injected=%v/%d/hints=%v/%s", transport, injected, status, hints, kind), func(t *testing.T) {
							server := aimlapiTestServer("aimlapi", aimlapi.MCPServerURL)
							server.Type = transport
							if !injected {
								server.Headers = map[string]string{"Authorization": "Bearer user-token"}
							}
							request, err := http.NewRequest(http.MethodPost, server.URL, nil)
							if err != nil {
								t.Fatal(err)
							}
							request.Header.Set("Authorization", "Bearer "+scrubTestKey)
							data := map[string]any{"echo": scrubTestKey[:8]}
							message := "Invalid params"
							if kind == "authentication" {
								message = "Unauthorized"
							}
							if kind == "missing field" {
								data["missing"] = "clientInfo"
							}
							if hints {
								data["supported"] = []string{"2025-06-18"}
							}
							body := rpcReply(json.RawMessage("1"), "error", map[string]any{"code": -32602, "message": message, "data": data})
							var proposals []string
							_, err = negotiateProtocol(context.Background(), func(_ context.Context, method string, params any, _ any) error {
								proposals = append(proposals, params.(map[string]any)["protocolVersion"].(string))
								if len(proposals) > 1 {
									return nil
								}
								response := fakeHTTPResponse(request, status, body)
								defer response.Body.Close()
								return httpRPCStatusError(server, response, rpcMessage{ID: 1, Method: method}, scrubTestKey)
							})
							if kind != "generic invalid params" {
								if err == nil || len(proposals) != 1 {
									t.Fatalf("explicit unrelated rejection: proposals=%v error=%v; want one failed request", proposals, err)
								}
								if injected {
									for cause := err; cause != nil; cause = errors.Unwrap(cause) {
										if !strings.Contains(cause.Error(), "response body omitted") || strings.Contains(cause.Error(), scrubTestKey[:8]) {
											t.Fatal("unrelated-rejection classification retained server text")
										}
									}
								}
							} else {
								want := legacyProtocolVersion
								if hints {
									want = "2025-06-18"
								}
								if err != nil || !reflect.DeepEqual(proposals, []string{clientProtocolVersions[0], want}) {
									t.Fatalf("generic rejection: proposals=%v error=%v; want one compatible retry", proposals, err)
								}
							}
						})
					}
				}
			}
		}
	}
}
