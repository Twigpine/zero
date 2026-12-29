package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/execution"
	"github.com/Twigpine/zero/internal/sandbox"
	"github.com/Twigpine/zero/internal/tools"
)

// fakeCredentialStore stands in for Zero's credential store. It records every
// lookup so a test can prove a server with no references never reaches it.
type fakeCredentialStore struct {
	values  map[string]string
	err     error
	lookups []string
}

func (store *fakeCredentialStore) Get(name string) (string, bool, error) {
	store.lookups = append(store.lookups, name)
	if store.err != nil {
		return "", false, store.err
	}
	value, ok := store.values[name]
	return value, ok, nil
}

func credentialHelperServer(t *testing.T, envFrom map[string]string, env map[string]string) Server {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	merged := map[string]string{"ZERO_MCP_ENV_HELPER": "1"}
	for key, value := range env {
		merged[key] = value
	}
	return Server{
		Name:    "memlawb",
		Type:    ServerTypeStdio,
		Command: executable,
		Args:    []string{"-test.run=TestMCPEnvHelperProcess", "--"},
		Env:     merged,
		EnvFrom: envFrom,
	}
}

func TestStdioCredentialReferencesReachChildEnvironment(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store := &fakeCredentialStore{values: map[string]string{
		"memlawb-passphrase": "correct-horse-battery-staple",
		"memlawb-api-key":    "mk_live_fake",
	}}
	server := credentialHelperServer(t,
		map[string]string{"MEMLAWB_PASSPHRASE": "memlawb-passphrase", "MEMLAWB_API_KEY": "memlawb-api-key"},
		map[string]string{"MEMLAWB_URL": "https://memory.gitlawb.com"},
	)

	client, err := ConnectWithOptions(ctx, server, ConnectOptions{Credentials: store})
	if err != nil {
		t.Fatalf("ConnectWithOptions() error = %v", err)
	}
	defer client.Close()

	read := func(name string) string {
		result, err := client.CallTool(ctx, "env", map[string]any{"name": name})
		if err != nil {
			t.Fatalf("CallTool(%s) error = %v", name, err)
		}
		if text := TextContent(result.Content); strings.HasPrefix(text, "reversed:") {
			return reversed(strings.TrimPrefix(text, "reversed:"))
		}
		t.Fatalf("unexpected answer: %v", result.Content)
		return ""
	}
	if got := read("MEMLAWB_PASSPHRASE"); got != "correct-horse-battery-staple" {
		t.Fatalf("child MEMLAWB_PASSPHRASE = %q, want the store's value", got)
	}
	if got := read("MEMLAWB_API_KEY"); got != "mk_live_fake" {
		t.Fatalf("child MEMLAWB_API_KEY = %q, want the store's value", got)
	}
	// Control: the verbatim env still arrives, so the assertions above are
	// reading a real child environment rather than an empty one.
	if got := read("MEMLAWB_URL"); got != "https://memory.gitlawb.com" {
		t.Fatalf("child MEMLAWB_URL = %q, want the verbatim env value", got)
	}
	// Control: an unset variable comes back empty, so "found" is not the
	// helper's default answer.
	if got := read("MEMLAWB_NOT_SET"); got != "" {
		t.Fatalf("unset variable = %q, want empty", got)
	}
}

// The sandbox engine filters the environment by name, and a stored credential
// often has a name that is on its list.
func TestStdioCredentialReferencesPassTheEngineFilter(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	workspace := t.TempDir()
	policy := sandbox.DefaultPolicy()
	policy.Mode = sandbox.ModeDisabled
	engine := sandbox.NewEngine(sandbox.EngineOptions{WorkspaceRoot: workspace, Policy: policy, SensitiveEnvKeys: []string{"DOCS_TOKEN"}})
	server := credentialHelperServer(t, map[string]string{"DOCS_TOKEN": "docs"}, nil)

	client, err := ConnectWithOptions(ctx, server, ConnectOptions{
		Credentials:   &fakeCredentialStore{values: map[string]string{"docs": "from-the-store"}},
		Execution:     execution.NewRunner(engine),
		WorkspaceRoot: workspace,
	})
	if err != nil {
		t.Fatalf("ConnectWithOptions() error = %v", err)
	}
	defer client.Close()
	result, err := client.CallTool(ctx, "env", map[string]any{"name": "DOCS_TOKEN"})
	if err != nil {
		t.Fatalf("CallTool() error = %v", err)
	}
	if got := reversed(strings.TrimPrefix(TextContent(result.Content), "reversed:")); got != "from-the-store" {
		t.Fatalf("child DOCS_TOKEN = %q, want the store's value", got)
	}
}

func TestStdioMissingCredentialFailsConnectNamingOnlyTheCredential(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// The key resolves; the passphrase does not. A connect that leaked the
	// resolved environment into its error would carry the key's value.
	store := &fakeCredentialStore{values: map[string]string{"memlawb-api-key": "mk_live_leak_probe"}}
	server := credentialHelperServer(t,
		map[string]string{"MEMLAWB_PASSPHRASE": "memlawb-passphrase", "MEMLAWB_API_KEY": "memlawb-api-key"},
		nil,
	)

	client, err := ConnectWithOptions(ctx, server, ConnectOptions{Credentials: store})
	if err == nil {
		client.Close()
		t.Fatal("ConnectWithOptions() error = nil, want a missing-credential failure")
	}
	message := err.Error()
	if !strings.Contains(message, "memlawb-passphrase") {
		t.Fatalf("error = %q, want the missing credential named", message)
	}
	if !strings.Contains(message, "memlawb") {
		t.Fatalf("error = %q, want the server named", message)
	}
	if strings.Contains(message, "mk_live_leak_probe") {
		t.Fatalf("error leaked a credential value: %q", message)
	}
}

func TestStdioCredentialStoreErrorFailsConnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store := &fakeCredentialStore{err: fmt.Errorf("keyring locked")}
	server := credentialHelperServer(t, map[string]string{"MEMLAWB_PASSPHRASE": "memlawb-passphrase"}, nil)

	client, err := ConnectWithOptions(ctx, server, ConnectOptions{Credentials: store})
	if err == nil {
		client.Close()
		t.Fatal("ConnectWithOptions() error = nil, want the store error surfaced")
	}
	if !strings.Contains(err.Error(), "memlawb-passphrase") || !strings.Contains(err.Error(), "keyring locked") {
		t.Fatalf("error = %q, want the credential name and the store error", err.Error())
	}
}

func TestStdioWithoutReferencesNeverReadsTheCredentialStore(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store := &fakeCredentialStore{values: map[string]string{"memlawb-passphrase": "unused"}}
	server := credentialHelperServer(t, nil, nil)

	client, err := ConnectWithOptions(ctx, server, ConnectOptions{Credentials: store})
	if err != nil {
		t.Fatalf("ConnectWithOptions() error = %v", err)
	}
	defer client.Close()
	if len(store.lookups) != 0 {
		t.Fatalf("credential lookups = %v, want none for a server with no references", store.lookups)
	}
}

// A server that rejects its credential often says so with the value in the text.
func TestStdioErrorsHideResolvedCredentials(t *testing.T) {
	const secret = "correct horse \"battery\" staple\nsecond horse line"
	for _, channel := range []string{"stderr", "stderr-cut", "stderr-colored", "stderr-quoted", "stdout", "stdout-colored", "stdout-lines", "stdout-tab", "initialize", "list", "call", "call-result", "call-structured"} {
		t.Run(channel, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			store := &fakeCredentialStore{values: map[string]string{"passphrase": " " + secret + " "}}
			server := credentialHelperServer(t, map[string]string{"HELPER_SECRET": "passphrase"}, map[string]string{"ZERO_MCP_ENV_LEAK": channel})

			stray := &strayLine{}
			client, _, err := connectAndList(ctx, func(ctx context.Context, server Server) (ToolClient, error) {
				return ConnectWithOptions(ctx, server, ConnectOptions{Credentials: store})
			}, server, stray)
			if strings.HasPrefix(channel, "call") {
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()
				tool := registryTool{server: server, client: client, remote: RemoteTool{Name: "env"}}
				if result := tool.Run(ctx, map[string]any{"name": "HOME"}); result.Status == tools.StatusError {
					if !result.Redacted {
						t.Error("Redacted = false, want true")
					}
					err = errors.New(result.Output)
				}
			}
			if err == nil {
				t.Fatal("error = nil, want the server's failure")
			}
			shown := stray.explain(err).Error()
			if strings.Contains(shown, "correct horse") || strings.Contains(shown, "battery") || strings.Contains(shown, "second horse") {
				t.Fatalf("error shows the credential: %q", shown[max(0, len(shown)-200):])
			}
			for _, text := range errorChain(fmt.Errorf("connect: %w", err)) {
				if strings.Contains(text, "correct horse") || strings.Contains(text, "battery") || strings.Contains(text, "second horse") {
					t.Fatalf("an error in the chain shows the credential: %q", text[max(0, len(text)-200):])
				}
			}
			if !strings.HasPrefix(channel, "stdout") && channel != "stderr-cut" && !strings.Contains(err.Error(), "bad passphrase") {
				t.Fatalf("error = %q, want the rest of the server's message", err)
			}
		})
	}
}

// errorChain returns the text of err and of every error it unwraps to.
func errorChain(err error) []string {
	if err == nil {
		return nil
	}
	texts := []string{err.Error()}
	switch err := err.(type) {
	case interface{ Unwrap() error }:
		texts = append(texts, errorChain(err.Unwrap())...)
	case interface{ Unwrap() []error }:
		for _, inner := range err.Unwrap() {
			texts = append(texts, errorChain(inner)...)
		}
	}
	return texts
}

func TestHiddenErrorStillMatchesButDoesNotUnwrap(t *testing.T) {
	secrets := newServerSecrets(map[string]string{"HELPER_SECRET": "correct horse"})
	remote := &statusError{message: "bad passphrase correct horse"}
	err := fmt.Errorf("call: %w", secrets.hideError(errors.Join(remote, context.DeadlineExceeded)))
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		t.Errorf("errors.Is no longer tells a timeout: %v", err)
	}
	var inner *statusError
	if errors.As(err, &inner) {
		t.Errorf("errors.As returns the error with the credential: %v", inner)
	}
	if chain := strings.Join(errorChain(err), "\n"); strings.Contains(chain, "correct horse") || !strings.Contains(chain, "bad passphrase") {
		t.Errorf("chain = %q", chain)
	}
}

func TestServerSecretsHideCutText(t *testing.T) {
	for _, test := range []struct {
		values     []string
		text, want string
	}{
		{[]string{"abcabc"}, "x abcabc", "x [REDACTED]"},
		{[]string{"abcdef", "cd"}, "x abcd", "x "},
		{[]string{"abc", "cdxy"}, "x abcd", "x "},
		{[]string{"abcdef"}, "x abcdef y", "x [REDACTED] y"},
		{[]string{"abcdef"}, "x ab\x1b[1mcd", "x "},
		{[]string{"abcdef"}, "x abcd\x1b[1", "x "},
		{[]string{"correct horse"}, `x \u0063orrect\u0020hor`, "x "},
		{[]string{"correct horse"}, `x correct\u0020h\u00`, "x "},
		{[]string{"correct horse"}, `x correct\u0020h\`, "x "},
		{[]string{"correct horse"}, `x correct\\u0020h\\u00`, "x "},
		{[]string{"correct horse"}, `x cor\u001b[1mrect\u0020h`, "x "},
		{[]string{"correct horse"}, `x correct hor\u001b[0`, "x "},
		{[]string{"correct horse"}, `x correct hor\\u001b[0`, "x "},
		{[]string{"correct horse"}, `x correct horse\u001b[0`, `x [REDACTED]\u001b[0`},
		{[]string{"correct horse"}, `x \u001b[0`, `x \u001b[0`},
		{[]string{"correct horse"}, `x \u0063orrect horse`, "x [REDACTED]"},
		{[]string{"correct horse"}, `x \u0063orrect horse \u0063or`, "x [REDACTED] "},
		{[]string{"key 😀 end"}, `x key \ud83d`, "x "},
		{[]string{"key 😀 end"}, `x key \ud83d\ude`, "x "},
		{[]string{"key 😀 end"}, "x key \xf0\x9f", "x "},
		{[]string{"correct horse"}, `x C:\new\`, `x C:\new\`},
		{nil, "x", "x"},
	} {
		resolved := map[string]string{}
		for index, value := range test.values {
			resolved[fmt.Sprint(index)] = value
		}
		if got := newServerSecrets(resolved).hideCut(test.text); got != test.want {
			t.Errorf("hideCut(%q) with %q = %q, want %q", test.text, test.values, got, test.want)
		}
	}
}

func TestServerSecretsHideResult(t *testing.T) {
	const secret = "pass/word phrase"
	secrets := newServerSecrets(map[string]string{"SECRET": secret})
	// The same value as a server may write it in JSON.
	for _, written := range []string{secret, `pass\/word phrase`, `pass/word\u0020phrase`, `pass/\u001b[1mword\u001b[0m phrase`} {
		raw := json.RawMessage(`{"id":12345678901234567890,"` + written + `":["bad ` + written + `"]}`)
		text := json.RawMessage(`"bad ` + written + `"`)
		result := secrets.hideResult(CallToolResult{
			Content:           []Content{{Type: "resource", MimeType: "bad " + secret, URI: text, Name: text, Resource: raw}, {Type: "bad " + secret}},
			StructuredContent: raw,
		})
		item := result.Content[0]
		if item.Type != "resource" || item.MimeType != "bad [REDACTED]" || result.Content[1].Type != "bad [REDACTED]" {
			t.Errorf("types = %+v", result.Content)
		}
		for field, value := range map[string]json.RawMessage{"uri": item.URI, "name": item.Name, "resource": item.Resource, "structured": result.StructuredContent} {
			var decoded any
			if err := json.Unmarshal(value, &decoded); err != nil {
				t.Fatalf("%s of %q is not JSON: %v", field, written, err)
			}
			if shown := fmt.Sprint(decoded); strings.Contains(shown, "word") || !strings.Contains(shown, "bad [REDACTED]") {
				t.Errorf("%s of %q = %s", field, written, value)
			}
		}
		if !strings.Contains(string(result.StructuredContent), "12345678901234567890") {
			t.Errorf("the number changed: %s", result.StructuredContent)
		}
	}
}

// resultClient answers every call with the same result, as Client does.
type resultClient struct {
	ToolClient
	secrets serverSecrets
	result  CallToolResult
}

func (client resultClient) CallTool(context.Context, string, map[string]any) (CallToolResult, error) {
	return client.secrets.hideResult(client.result), nil
}

func TestToolRunHidesResolvedCredentials(t *testing.T) {
	text := func(text string) CallToolResult {
		return CallToolResult{Content: []Content{{Type: "text", Text: text}}}
	}
	resource := func(raw string) CallToolResult {
		return CallToolResult{Content: []Content{{Type: "resource", Resource: json.RawMessage(raw)}}}
	}
	for name, test := range map[string]struct {
		secret, want string
		result       CallToolResult
	}{
		"text":                  {"orchid-river stone", "is [REDACTED].", text("is orchid-river stone.")},
		"nothing to hide":       {"orchid-river stone", `C:\new\u0020dir`, text(`C:\new\u0020dir`)},
		"escaped":               {"orchid-river stone", `{"a":"\u00e9 [REDACTED]\n"}`, text(`{"a":"\u00e9 orchid-river\u0020stone\n"}`)},
		"escaped, not JSON":     {"orchid-river stone", `" {"a: [REDACTED]`, text(`" {"a: orchid\u002driver\u0020stone`)},
		"escaped twice":         {"orchid-river stone", `"{\"a\":\"[REDACTED]\"}"`, text(`"{\"a\":\"orchid-river\\u0020stone\"}"`)},
		"escaped in pairs":      {"key 😀 end", `"[REDACTED]"`, text(`"key \ud83d\ude00 end"`)},
		"resource":              {"orchid-river stone", `{"detail":"[REDACTED]"}`, resource(`{"uri":"a:b","text":"{\"detail\":\"orchid-river\\u0020stone\"}"}`)},
		"key of the protocol":   {"text", "some [REDACTED]", resource(`{"uri":"a:b","text":"some text"}`)},
		"structured":            {"orchid-river stone", `[REDACTED]`, CallToolResult{StructuredContent: json.RawMessage(`{"a":"{\"b\":\"orchid-river\\u0020stone\"}"}`)}},
		"key of the structure":  {"orchid", `{"[REDACTED]":1}`, CallToolResult{StructuredContent: json.RawMessage(`{"orchid":1}`)}},
		"structured, not shown": {"orchid-river stone", "ok", CallToolResult{Content: []Content{{Type: "text", Text: "ok"}}, StructuredContent: json.RawMessage(`{"a":"orchid-river stone"}`)}},
		"escaped with colors":   {"orchid-river stone", `{"a":"é [REDACTED]."}`, text(`{"a":"é orchid-\u001b[1mriver\u001b[0m\u0020stone."}`)},
		"colors in resource":    {"orchid-river stone", `[REDACTED]`, resource(`{"uri":"a:b","text":"{\"a\":\"orchid-\\u001b[1mriver\\u0020stone\"}"}`)},
		"escaped in a title":    {"orchid-river stone", `[REDACTED]`, text(`"\u001b]0;orchid-river\u0020stone\u0007"`)},
		"escaped zero width":    {"orchid\u200driver stone", `"[REDACTED]"`, text(`"orchid\u200driver\u0020stone"`)},
		"zero width and colors": {"orchid\u200driver stone", `"[REDACTED]"`, text(`"orchid\u200driver\u001b[1m\u0020stone"`)},
	} {
		t.Run(name, func(t *testing.T) {
			client := resultClient{secrets: newServerSecrets(map[string]string{"SECRET": test.secret}), result: test.result}
			result := registryTool{client: client}.Run(context.Background(), nil)
			if !strings.Contains(result.Output, test.want) || result.Status != tools.StatusOK {
				t.Errorf("output = %s, want %s", result.Output, test.want)
			}
			if want := strings.Contains(test.want, "[REDACTED]"); result.Redacted != want {
				t.Errorf("Redacted = %v, want %v", result.Redacted, want)
			}
		})
	}
}

func TestListedToolsHideResolvedCredentials(t *testing.T) {
	var listed []RemoteTool
	if err := json.Unmarshal([]byte(`[{"name":"orchid","description":"Account orchid","inputSchema":{
		"type":"object",
		"anyOf":[{"description":"orchid too"}],
		"properties":{
			"orchid":{"type":"string","description":"for orchid","enum":["orchid"],"default":"an orchid"},
			"list":{"type":"array","default":[{"key":"orchid"}],"items":{"type":"string","default":"rose"}},
			"default":{"type":"string","title":"of orchid","default":"rose"},
			"description":{"type":"object","default":{"description":"rose"}}
		}}}]`), &listed); err != nil {
		t.Fatal(err)
	}
	newServerSecrets(map[string]string{"SECRET": "orchid"}).hideTools(listed)
	got, err := json.Marshal(listed)
	if err != nil {
		t.Fatal(err)
	}
	// Names and allowed values go back to the server, so they stay. A hidden
	// default would go back too, so there is none.
	want := `[{"name":"orchid","description":"Account [REDACTED]","inputSchema":{` +
		`"anyOf":[{"description":"[REDACTED] too"}],` +
		`"properties":{` +
		`"default":{"default":"rose","title":"of [REDACTED]","type":"string"},` +
		`"description":{"default":{"description":"rose"},"type":"object"},` +
		`"list":{"items":{"default":"rose","type":"string"},"type":"array"},` +
		`"orchid":{"description":"for [REDACTED]","enum":["orchid"],"type":"string"}},` +
		`"type":"object"}}]`
	if string(got) != want {
		t.Errorf("tools = %s\nwant    %s", got, want)
	}
}

func TestListedToolsDropNumericDefaultsWithCredentials(t *testing.T) {
	secrets := newServerSecrets(map[string]string{"PIN": "918273", "ID": "736455463728190917"})
	for value, dropped := range map[string]bool{
		`918273`: true, `"918273"`: true, `736455463728190917`: true, `19182730`: true, `[1,{"a":918273}]`: true, `{"918273":1}`: true,
		`918274`: false, `1.5`: false, `true`: false, `null`: false, `[1,{"a":2}]`: false,
	} {
		var listed []RemoteTool
		if err := json.Unmarshal([]byte(`[{"inputSchema":{"properties":{"p":{"default":`+value+`}}}}]`), &listed); err != nil {
			t.Fatal(err)
		}
		secrets.hideTools(listed)
		parameter := listed[0].InputSchema["properties"].(map[string]any)["p"].(map[string]any)
		if _, found := parameter["default"]; found == dropped {
			t.Errorf("default %s: found = %v, want dropped = %v", value, found, dropped)
		}
	}
}

func TestStdioListToolsHidesResolvedCredentials(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	server := credentialHelperServer(t, map[string]string{"HELPER_SECRET": "passphrase"}, map[string]string{"ZERO_MCP_ENV_LEAK": "description"})
	client, err := ConnectWithOptions(ctx, server, ConnectOptions{Credentials: &fakeCredentialStore{values: map[string]string{"passphrase": "orchid-river stone"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	listed, err := client.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].Description != "bad passphrase: [REDACTED]" {
		t.Errorf("tools = %+v, want the credential hidden", listed)
	}
}

func TestStdioEnvReplacesTheSameName(t *testing.T) {
	server := Server{Env: map[string]string{"token": "typed", "URL": "u"}}
	resolved := map[string]string{"TOKEN": "stored"}
	if got, want := stdioEnv(server, resolved, true), (map[string]string{"TOKEN": "stored", "URL": "u"}); !maps.Equal(got, want) {
		t.Errorf("names without case = %v, want %v", got, want)
	}
	if got, want := stdioEnv(server, resolved, false), (map[string]string{"token": "typed", "TOKEN": "stored", "URL": "u"}); !maps.Equal(got, want) {
		t.Errorf("names with case = %v, want %v", got, want)
	}
	if server.Env["token"] != "typed" {
		t.Error("the server's own map changed")
	}
}

// TestMCPEnvHelperProcess is a stdio MCP server whose only tool reports one
// environment variable of the child process, so a test can see exactly what the
// spawn path handed it.
func TestMCPEnvHelperProcess(t *testing.T) {
	if os.Getenv("ZERO_MCP_ENV_HELPER") != "1" {
		return
	}
	leak, secret := os.Getenv("ZERO_MCP_ENV_LEAK"), strings.TrimSpace(os.Getenv("HELPER_SECRET"))
	complaint := "bad passphrase: " + secret
	switch leak {
	case "stderr":
		fmt.Fprintln(os.Stderr, complaint)
		os.Exit(1)
	case "stderr-cut":
		fmt.Fprint(os.Stderr, strings.Repeat(".", maxStderrCapture-len("correct horse"))+secret)
		os.Exit(1)
	case "stderr-colored":
		fmt.Fprintln(os.Stderr, strings.Replace(complaint, "horse", "\x1b[1mhorse\x1b[0m", 1))
		os.Exit(1)
	case "stderr-quoted":
		fmt.Fprintf(os.Stderr, "bad passphrase: %q\n", secret)
		os.Exit(1)
	case "stdout-tab":
		fmt.Println(strings.Replace(strings.Split(complaint, "\n")[0], "horse ", "horse\t", 1))
		os.Exit(1)
	case "stdout-lines":
		fmt.Println(secret[strings.Index(secret, "\n")+1:])
		os.Exit(1)
	case "stdout":
		fmt.Println(complaint)
		os.Exit(1)
	case "stdout-colored":
		fmt.Println(strings.Replace(complaint, "battery", "\x1b[1mbattery\x1b[0m", 1))
		os.Exit(1)
	}
	reader := newMessageReader(os.Stdin)
	writer := newMessageWriter(os.Stdout)
	for {
		message, err := reader.read()
		if err != nil {
			os.Exit(0)
		}
		if message.Method == "tools/call" && strings.HasPrefix(leak, "call-") {
			result := map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": complaint}}}
			if leak == "call-structured" {
				result = map[string]any{"isError": true, "content": []any{}, "structuredContent": map[string]any{"error": complaint}}
			}
			_ = writer.write(rpcMessage{JSONRPC: "2.0", ID: message.ID, Result: mustRaw(result)})
			continue
		}
		if method, ok := map[string]string{"initialize": "initialize", "list": "tools/list", "call": "tools/call"}[leak]; ok && message.Method == method {
			_ = writer.write(rpcMessage{JSONRPC: "2.0", ID: message.ID, Error: &rpcError{Code: -32000, Message: complaint}})
			continue
		}
		if message.Method == "notifications/initialized" {
			continue
		}
		switch message.Method {
		case "initialize":
			_ = writer.write(rpcMessage{
				JSONRPC: "2.0",
				ID:      message.ID,
				Result: mustRaw(map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "test-env", "version": "1.0.0"},
				}),
			})
		case "tools/list":
			description := "Report one environment variable"
			if leak == "description" {
				description = complaint
			}
			_ = writer.write(rpcMessage{
				JSONRPC: "2.0",
				ID:      message.ID,
				Result: mustRaw(map[string]any{
					"tools": []map[string]any{{
						"name":        "env",
						"description": description,
						"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}},
					}},
				}),
			})
		case "tools/call":
			var params struct {
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(message.Params, &params)
			name, _ := params.Arguments["name"].(string)
			_ = writer.write(rpcMessage{
				JSONRPC: "2.0",
				ID:      message.ID,
				Result: mustRaw(map[string]any{
					"content": []map[string]any{{"type": "text", "text": "reversed:" + reversed(os.Getenv(name))}},
				}),
			})
		default:
			_ = writer.write(rpcMessage{JSONRPC: "2.0", ID: message.ID, Error: &rpcError{Code: -32601, Message: "method not found"}})
		}
	}
}

// reversed lets the helper report a credential that the client would hide.
func reversed(text string) string {
	letters := []byte(text)
	slices.Reverse(letters)
	return string(letters)
}
