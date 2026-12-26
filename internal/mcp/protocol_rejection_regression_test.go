package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/aimlapi"
)

func TestNegotiationStopsForAuthenticationInErrorData(t *testing.T) {
	for _, data := range []string{
		`"Unauthenticated"`,
		`{"reason":"unauthorized"}`,
		`{"details":[{"reason":"Invalid API key"}]}`,
		`{"reason":"Forbidden","supported":["2025-06-18"]}`,
	} {
		t.Run(data, func(t *testing.T) {
			for _, injected := range []bool{false, true} {
				for _, transport := range []string{"stdio", "http", "sse"} {
					t.Run(fmt.Sprintf("%s/injected=%v", transport, injected), func(t *testing.T) {
						server := aimlapiTestServer("aimlapi", aimlapi.MCPServerURL)
						server.Type = ServerType(transport)
						request, err := http.NewRequest(http.MethodPost, server.URL, nil)
						if err != nil {
							t.Fatal(err)
						}
						request.Header.Set("Authorization", "Bearer "+scrubTestKey)
						if !injected {
							server.Headers = map[string]string{"Authorization": "Bearer user-token"}
						}
						calls := 0
						_, err = negotiateProtocol(context.Background(), func(_ context.Context, method string, _, _ any) error {
							calls++
							rejection := &rpcError{Code: -32602, Message: "Invalid params", Data: json.RawMessage(data)}
							if transport == "stdio" {
								return rejection
							}
							response := fakeHTTPResponse(request, 400, rpcReply(json.RawMessage("1"), "error", rejection))
							defer response.Body.Close()
							return httpRPCStatusError(server, response, rpcMessage{ID: 1, Method: method}, scrubTestKey)
						})
						if err == nil || calls != 1 {
							t.Fatalf("authentication rejection sent %d initialize requests: %v", calls, err)
						}
					})
				}
			}
		})
	}
}

type incompleteRejectionBody struct {
	io.Reader
	err error
}

func (body incompleteRejectionBody) Read(p []byte) (int, error) {
	n, err := body.Reader.Read(p)
	if err == io.EOF {
		return n, body.err
	}
	return n, err
}

func TestNegotiationStopsForIncompleteHTTPRejection(t *testing.T) {
	for _, injected := range []bool{false, true} {
		for _, transport := range []ServerType{ServerTypeHTTP, ServerTypeSSE} {
			for _, readErr := range []error{io.ErrUnexpectedEOF, fmt.Errorf("connection reset; %s", scrubTestKey)} {
				t.Run(fmt.Sprintf("%s/injected=%v/%v", transport, injected, readErr), func(t *testing.T) {
					server := aimlapiTestServer("aimlapi", aimlapi.MCPServerURL)
					server.Type = transport
					request, err := http.NewRequest(http.MethodPost, server.URL, nil)
					if err != nil {
						t.Fatal(err)
					}
					request.Header.Set("Authorization", "Bearer "+scrubTestKey)
					if !injected {
						server.Headers = map[string]string{"Authorization": "Bearer user-token"}
					}
					calls := 0
					_, err = negotiateProtocol(context.Background(), func(_ context.Context, method string, _, _ any) error {
						calls++
						response := fakeHTTPResponse(request, 400, "")
						response.Body = io.NopCloser(incompleteRejectionBody{
							Reader: strings.NewReader("partial response " + scrubTestKey), err: readErr,
						})
						defer response.Body.Close()
						return httpRPCStatusError(server, response, rpcMessage{ID: 1, Method: method}, scrubTestKey)
					})
					if err == nil || calls != 1 || !strings.Contains(err.Error(), "response body read failed") {
						t.Fatalf("incomplete HTTP rejection sent %d initialize requests: %v", calls, err)
					}
					if strings.Contains(err.Error(), scrubTestKey) {
						t.Fatal("read failure exposed the service key")
					}
					if injected && !strings.Contains(err.Error(), "response body omitted") {
						t.Fatal("read failure lost the body omission diagnostic")
					}
				})
			}
		}
	}
}

func TestVersionHintParsingAllocationBudget(t *testing.T) {
	for name, message := range map[string]string{
		"dates":  "Unsupported protocol version. Supported: " + strings.Repeat("2025-06-18, ", 2048),
		"labels": "Unsupported protocol version. " + strings.Repeat("Supported: 2025-06-18. ", 2048),
	} {
		t.Run(name, func(t *testing.T) {
			// TotalAlloc counts every goroutine. Keep other MCP fixtures' work
			// out of this measurement by running only this case in a child.
			if os.Getenv("ZERO_TEST_MCP_HINT_ALLOCATION_CHILD") != "1" {
				executable, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				command := exec.CommandContext(t.Context(), executable, "-test.run=^"+t.Name()+"$", "-test.v=true")
				command.Env = append(os.Environ(), "ZERO_TEST_MCP_HINT_ALLOCATION_CHILD=1")
				output, err := command.CombinedOutput()
				t.Log(string(output))
				if err != nil {
					t.Fatalf("isolated version hint allocation test: %v", err)
				}
				return
			}
			// Warm regexp pools before measuring. The allowance is deliberately
			// loose; the old suffix/prefix copies allocate tens of megabytes.
			advertisedProtocolVersions(&rpcError{Message: "Unsupported protocol version. Supported: 2025-06-18"})
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			versions, recognized := advertisedProtocolVersions(&rpcError{Message: message})
			runtime.ReadMemStats(&after)
			allocated := after.TotalAlloc - before.TotalAlloc
			budget := uint64(256*len(message) + 2*1024*1024)
			t.Logf("%d input bytes allocated %d bytes (budget %d)", len(message), allocated, budget)
			if !recognized || !versions["2025-06-18"] {
				t.Fatal("long supported list lost its version")
			}
			if allocated > budget {
				t.Fatalf("version hint parsing allocated %d bytes for %d input bytes; budget %d", allocated, len(message), budget)
			}
		})
	}
}

func TestVersionHintNegationRemainsCaseInsensitive(t *testing.T) {
	versions, _ := advertisedProtocolVersions(&rpcError{
		Message: "Unsupported protocol version. NOT Supported: 2025-06-18. Supported: 2024-11-05",
	})
	if versions["2025-06-18"] || !versions["2024-11-05"] {
		t.Fatalf("negated supported list was accepted: %v", versions)
	}
}

func TestVersionHintListBoundaries(t *testing.T) {
	for _, message := range []string{
		"Unsupported protocol version. Supported: 2025-06-18x and 2025-03-26",
		"Unsupported protocol version. Supported: 2025-06-18_ and 2025-03-26",
	} {
		versions, _ := advertisedProtocolVersions(&rpcError{Message: message})
		if len(versions) != 0 {
			t.Fatalf("invalid date prefix was accepted: %v", versions)
		}
	}
	versions, _ := advertisedProtocolVersions(&rpcError{
		Message: "Unsupported protocol version. Supported: 2024-11-05 AND\t\n 2025-06-18 or\r\n2025-03-26",
	})
	if len(versions) != 3 || !versions["2024-11-05"] || !versions["2025-06-18"] || !versions["2025-03-26"] {
		t.Fatalf("whitespace-separated conjunctions lost versions: %v", versions)
	}
}
