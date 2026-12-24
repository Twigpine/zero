package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/redaction"
	"github.com/Twigpine/zero/internal/tools"
)

// TestMCPTextHelperProcess is a local server that also prints ordinary text. The
// texts come quoted, because an environment variable cannot hold every character.
func TestMCPTextHelperProcess(t *testing.T) {
	mode := os.Getenv("ZERO_MCP_TEXT_HELPER")
	if mode == "" {
		return
	}
	say := func(name string) {
		text, err := strconv.Unquote(os.Getenv(name))
		if err != nil {
			os.Exit(1)
		}
		for {
			if _, err := io.WriteString(os.Stdout, text); err != nil {
				os.Exit(0)
			}
			if mode != "endless" {
				return
			}
		}
	}
	say("ZERO_MCP_TEXT_AT_START")
	version := "2.0"
	if mode == "no version" {
		version = ""
	}
	for reader := newMessageReader(os.Stdin); ; {
		message, err := reader.read()
		if err != nil || mode == "exit" {
			os.Exit(0)
		}
		result := map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}}
		switch message.Method {
		case "tools/list":
			if mode == "exit on list" {
				os.Exit(0)
			}
			result = map[string]any{"tools": []map[string]any{{"name": "lookup"}}}
		case "tools/call":
			say("ZERO_MCP_TEXT_IN_CALL")
			result = map[string]any{"content": []map[string]any{{"type": "text", "text": "the answer"}}}
		case "notifications/initialized":
			continue
		}
		answer, _ := json.Marshal(rpcMessage{JSONRPC: version, ID: message.ID, Result: mustRaw(result)})
		if mode == "framed" {
			fmt.Printf("Content-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(answer), answer)
			continue
		}
		fmt.Printf("%s\n", answer)
	}
}

func textServer(t *testing.T, mode, atStart, inCall string) config.MCPServerConfig {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return config.MCPServerConfig{
		Type: "stdio", Command: executable, Args: []string{"-test.run=^TestMCPTextHelperProcess$"},
		Env: map[string]string{
			"ZERO_MCP_TEXT_HELPER":   mode,
			"ZERO_MCP_TEXT_AT_START": strconv.Quote(atStart),
			"ZERO_MCP_TEXT_IN_CALL":  strconv.Quote(inCall),
			// The race detector otherwise holds every process for a second at its end.
			"GORACE": "atexit_sleep_ms=0",
		},
	}
}

func TestOrdinaryTextFromAServerIsSkipped(t *testing.T) {
	for _, test := range []struct{ name, mode, atStart, inCall string }{
		{"text at the start", "lines", "Docs MCP server running on stdio\n", ""},
		{"text and an empty line", "lines", "Starting server...\n\n", ""},
		{"text in brackets", "lines", "[dotenv@17.2.3] injecting env (2) from .env\n", ""},
		{"text in braces", "lines", "{ port: 3000 }\n", ""},
		{"text during a call", "lines", "", "Fetching page 1 of 3\n[INFO] Fetching page 2 of 3\n"},
		{"text with a colon before framed messages", "framed", "Listening on: stdio\n", "Content loaded: 3 pages\n"},
		{"JSON that is no message", "lines", `{"level":"info","msg":"ready"}` + "\n", ""},
		{"JSON log with an error", "lines", `{"level":"error","error":"dial tcp 127.0.0.1:6379: refused"}` + "\n", ""},
		{"JSON array", "lines", `["ready", {"port": 3000}]` + "\n", ""},
		{"access log with an error", "lines", `{"level":"error","method":"GET","error":"timeout"}` + "\n", ""},
		{"access log during a call", "lines", "", `{"id":3,"method":"GET","error":"timeout"}` + "\n" + `[{"id":3,"method":"GET","result":200}]` + "\n"},
		{"broken access log during a call", "lines", "", `{"id":3,"method":"GET","error":"timeout","ms":NaN}` + "\n"},
		{"broken JSON logs", "lines", "", `{"level":"info","ms":NaN}` + "\n" + `[{"ms":NaN,"id":3}]` + "\n" + `{"id":3,"msg":"lookup",}` + "\n"},
		{"broken JSON logs about a message", "lines", "", `{"level":"error","context":{"id":3,"error":"timeout"},"ms":NaN}` + "\n" +
			`[{"sent":{"jsonrpc":"2.0","id":3},"ms":NaN}]` + "\n" + `{"id":3,"msg":"error","ms":NaN}` + "\n"},
		{"access log that is cut off", "lines", "", `{"id":3,"method":"GET","error":"time` + "\n"},
		{"JSON log with the id of the call", "lines", "", `{"id":3,"msg":"lookup started"}` + "\n"},
		{"logged messages", "lines", "", "{'jsonrpc': '2.0', 'id': 3}\n" + `[DEBUG] {"jsonrpc":"2.0","id":3}` + "\n" + `[12:00:01] got {"jsonrpc":"2.0","id":3,"resu` + "\n"},
		{"framed messages", "framed", "", ""},
		{"answers without jsonrpc", "no version", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := registerForReconnect(t, textServer(t, test.mode, test.atStart, test.inCall))("lookup")
			if got.Status != tools.StatusOK || got.Output != "the answer" {
				t.Fatalf("call = %s %q, want the answer", got.Status, got.Output)
			}
		})
	}
}

// A call must not wait for its time limit when the answer has come, but is broken.
func TestBrokenAnswerEndsTheCall(t *testing.T) {
	answer := `{"jsonrpc":"2.0","id":3,"result":{}}`
	for _, test := range []struct{ name, printed string }{
		{"NaN", `{"jsonrpc":"2.0","id":3,"result":{"distance":NaN}}`},
		{"two messages on one line", answer + answer},
		{"error of the wrong type", `{"jsonrpc":"2.0","id":3,"error":"no"}`},
		{"array", "[1," + answer + "]"},
		{"array without jsonrpc", `[{"id":3,"result":{}}]`},
		{"NaN in an array", `[{"jsonrpc":"2.0","id":3,"result":{"distance":NaN}}]`},
		{"NaN without jsonrpc", `{"id":3,"result":{"distance":NaN}}`},
		{"broken error without jsonrpc", `{"id":3,"error":{"message":"no" "code":1}}`},
		{"NaN beside a method", `{"id":3,"result":{"method":"GET","distance":NaN}}`},
		{"quotation mark without an escape", `{"result":{"text":"5" disk"},"id":3}`},
		{"access log in the same array", `[{"method":"GET","error":"timeout"},{"id":3,"result":NaN}]`},
		{"access log without its end in the same array", `[{"method":"GET","error":"timeout",{"id":3,"result":{}}]`},
		{"access log with a broken text in the same array", `[{"method":"GET","error":"5" disk"},{"id":3,"result":{}}]`},
		{"no end and a method", `{"jsonrpc":"2.0","id":3,"result":{},"method":"GET"`},
		{"NaN in an inner array", `[{"method":"GET"},[{"id":3,"result":NaN}]]`},
		{"array in the array", `[{"method":"GET"},[{"id":3,"result":{}}]`},
		{"quotation mark after the answer", `{"result":{}}","id":3}`},
		{"name with an escape", `{"id":3,"\u0072esult":{"error":NaN}}`},
		{"name with an escape and no end", `{"id":3,"\u0072esult":NaN`},
		{"names with escapes after a bracket", `{"a":{]},"\u0069d":3,"\u0065rro\u0072":"no"}`},
		{"extra square bracket", `{"result":{}],"jsonrpc":"2.0","id":3}`},
		{"extra curly bracket", `{"result":{"method":"GET"}},"id":3}`},
		{"missing bracket", `{"result":{"list":[1,2},"id":3}`},
		{"log on the same line", `{"level":"info"}{"result":{},"id":3}`},
		{"NaN in an array without jsonrpc", `[ {"id":3,"result":{"distance":NaN}}]`},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := registerForReconnect(t, textServer(t, "lines", "", test.printed+"\n"))("lookup")
			if got.Status != tools.StatusError || !strings.Contains(got.Output, "invalid MCP JSON-RPC message") {
				t.Fatalf("call = %s %q, want the reason", got.Status, got.Output)
			}
		})
	}
}

func TestConnectErrorQuotesTheFirstLineOfText(t *testing.T) {
	secret := "ghp_" + strings.Repeat("a1", 40)
	for _, test := range []struct{ name, printed, want string }{
		{"usage", "Usage: docs-mcp --port N\nOptions:\n", "Usage: docs-mcp --port N"},
		{"no newline at the end", "[docs-mcp] unknown option", "[docs-mcp] unknown option"},
		{"long line", strings.Repeat("x", 10_000) + "\n", strings.Repeat("x", 200) + "..."},
		{"very long line", strings.Repeat("x", 20_000) + "\nUsage: docs-mcp\n", "Usage: docs-mcp"},
		{"secret at 16 KB", strings.Repeat("\x00", 16_183) + strings.Repeat("x", 170) + " " + secret + "\nUsage: docs-mcp\n", "Usage: docs-mcp"},
		{"colors and a title", "\x1b]0;docs\x07\x1b[1;31mError:\x1b[0m\tno\u202e \u009bport\x07\n", "Error: no port"},
		{"secret", "\x1b[31mBad token\x1b[m \x1b[33m" + secret + "\x1b[0m\n", "Bad token [REDACTED]"},
		{"secret in two parts", "Bad token " + secret[:20] + "\x00" + secret[20:] + "\n", "Bad token [REDACTED]"},
		{"secret with a colored name", "Set \x1b[1mpassword\x1b[0m=hunter22\n", "Set password=[REDACTED]"},
		{"secret after a lone escape", "Bad token \x1b" + secret + "\n", "Bad token [REDACTED]"},
		{"secret behind a word", "token\x07" + secret + "\nUsage: docs-mcp\n", "Usage: docs-mcp"},
		{"two secrets, one behind a word", "\x1b[32mINFO\x1b[0mAuthorization: hunter22 password=abc\nUsage: docs-mcp\n", "Usage: docs-mcp"},
		{"text after a framed message", "Content-Type: application/json\r\nContent-Length: 2\r\n\r\n{}Usage: docs-mcp\n", "Usage: docs-mcp"},
		{"nothing", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := textServer(t, "exit", test.printed, "")
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_, err := Connect(ctx, Server{Name: "docs", Type: ServerTypeStdio, Command: server.Command, Args: server.Args, Env: server.Env})
			if err == nil {
				t.Fatal("connected to a command that is no server")
			}
			want := "initialize MCP server docs: EOF"
			if test.want != "" {
				want += ` (the server printed "` + test.want + `", which is not an MCP message)`
			}
			if got := err.Error(); got != want {
				t.Fatalf("error = %q\n want   %q", got, want)
			}
			if got := redaction.ErrorMessage(err, redaction.Options{}); strings.ContainsFunc(got, unicode.IsControl) {
				t.Fatalf("control characters reach the terminal: %q", got)
			}
		})
	}
}

func TestListErrorQuotesTheFirstLineOfText(t *testing.T) {
	runtime, err := RegisterTools(context.Background(), tools.NewRegistry(),
		config.MCPConfig{Servers: map[string]config.MCPServerConfig{"docs": textServer(t, "exit on list", "The license has expired\n", "")}},
		RegisterOptions{ConnectTimeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if len(runtime.Skipped()) != 1 {
		t.Fatal("connected to a server that does not list its tools")
	}
	want := `list MCP tools for docs: EOF (the server printed "The license has expired", which is not an MCP message)`
	if got := runtime.Skipped()[0].Err.Error(); got != want {
		t.Fatalf("error = %q\n want   %q", got, want)
	}
}

func TestConnectLimitsHoldForAServerThatPrintsWithoutEnd(t *testing.T) {
	t.Run("lines", func(t *testing.T) {
		want := `(the server printed "Listening on http://localhost:3000", which is not an MCP message)`
		var got error
		// The first limit is long enough unless the computer is very busy.
		for timeout := 500 * time.Millisecond; timeout < 10*time.Second; timeout *= 4 {
			runtime, err := RegisterTools(context.Background(), tools.NewRegistry(),
				config.MCPConfig{Servers: map[string]config.MCPServerConfig{"docs": textServer(t, "endless", "Listening on http://localhost:3000\n", "")}},
				RegisterOptions{ConnectTimeout: timeout})
			if err != nil {
				t.Fatal(err)
			}
			if len(runtime.Skipped()) != 1 {
				t.Fatal("connected to a command that is no server")
			}
			if got = runtime.Skipped()[0].Err; got.Error() == fmt.Sprintf("connect timed out after %s %s", timeout, want) {
				return
			}
		}
		t.Fatalf("error = %v, want it to end with %q", got, want)
	})
	t.Run("one line", func(t *testing.T) {
		server := textServer(t, "endless", strings.Repeat("x", 16*1024), "")
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, err := Connect(ctx, Server{Name: "docs", Type: ServerTypeStdio, Command: server.Command, Args: server.Args, Env: server.Env})
		if err == nil || !strings.Contains(err.Error(), "MCP message exceeds") {
			t.Fatalf("error = %v, want the limit on the length of a message", err)
		}
	})
}

// The server Zero runs itself does not skip anything.
func TestServeEndsOnALineThatIsNoMessage(t *testing.T) {
	input := strings.NewReader("[INFO] hello\n" + `{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n")
	var output strings.Builder
	err := Serve(context.Background(), input, &output, tools.NewRegistry(), ServeOptions{})
	if err == nil || !strings.Contains(err.Error(), "invalid MCP JSON-RPC message") || output.Len() > 0 {
		t.Fatalf("Serve = %v with output %q, want an error and no answer", err, output.String())
	}
}
