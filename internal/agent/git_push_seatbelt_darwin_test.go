//go:build darwin

package agent

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/sandbox"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// TestApprovedGitPushReachesRemoteUnderSeatbelt runs a real `git push` to a
// gitlawb:// remote under sandbox-exec. Git starts the remote helper itself, so
// the approval has to reach a grandchild of the shell. The same helper started
// without a network approval must be stopped by seatbelt, which shows that the
// grant is what lets the push through.
func TestApprovedGitPushReachesRemoteUnderSeatbelt(t *testing.T) {
	for _, program := range []string{"sandbox-exec", "git", "nc"} {
		if _, err := exec.LookPath(program); err != nil {
			t.Skipf("%s unavailable: %v", program, err)
		}
	}
	backend := sandbox.SelectBackend(sandbox.BackendOptions{})
	if !backend.Available || backend.Name != sandbox.BackendMacOSSeatbelt {
		t.Skipf("host sandbox backend is not sandbox-exec: %s", backend.Message)
	}

	tests := []struct {
		name        string
		command     string
		wantNetwork bool
	}{
		{"approved push", `PATH="$PWD:$PATH" git push gitlawb://example.com/repo.git main`, true},
		{"helper without network approval", `./git-remote-gitlawb`, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			if output, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
				t.Fatalf("git init: %v\n%s", err, output)
			}
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			reached := make(chan struct{}, 1)
			go func() {
				for {
					conn, err := listener.Accept()
					if err != nil {
						return
					}
					_ = conn.Close()
					select {
					case reached <- struct{}{}:
					default:
					}
				}
			}()
			// The helper reports the result of its connection and then stops, so
			// git itself ends with an error in both cases.
			helper := fmt.Sprintf("#!/bin/sh\nif nc -z -w 5 127.0.0.1 %d; then echo remote-reached >&2; else echo remote-blocked >&2; fi\nexit 1\n",
				listener.Addr().(*net.TCPAddr).Port)
			if err := os.WriteFile(filepath.Join(root, "git-remote-gitlawb"), []byte(helper), 0o755); err != nil {
				t.Fatal(err)
			}

			engine := sandbox.NewEngine(sandbox.EngineOptions{
				WorkspaceRoot: root,
				Policy:        sandbox.DefaultPolicy(),
				Backend:       backend,
			})
			registry := tools.NewRegistry()
			registry.Register(tools.NewScopedBashTool(root, nil))
			provider := &mockProvider{
				turns: [][]zeroruntime.StreamEvent{
					{
						{Type: zeroruntime.StreamEventToolCallStart, ToolCallID: "call-1", ToolName: "bash"},
						{Type: zeroruntime.StreamEventToolCallDelta, ToolCallID: "call-1", ArgumentsFragment: `{"command":` + quoteJSONString(test.command) + `}`},
						{Type: zeroruntime.StreamEventToolCallEnd, ToolCallID: "call-1"},
						{Type: zeroruntime.StreamEventDone},
					},
					{
						{Type: zeroruntime.StreamEventText, Content: "done"},
						{Type: zeroruntime.StreamEventDone},
					},
				},
			}
			networkRequests := 0
			_, err = Run(context.Background(), "push changes", provider, Options{
				Registry:       registry,
				PermissionMode: PermissionModeAsk,
				Autonomy:       "medium",
				Sandbox:        engine,
				OnPermissionRequest: func(_ context.Context, request PermissionRequest) (PermissionDecision, error) {
					if sandbox.HasRiskCategory(request.Risk, "network") {
						networkRequests++
					}
					return PermissionDecision{Action: PermissionDecisionAllow, Reason: "approve once"}, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(provider.requests) < 2 {
				t.Fatalf("tool result did not reach the provider: %d requests", len(provider.requests))
			}
			messages := provider.requests[1].Messages
			output := messages[len(messages)-1].Content

			wantRequests, wantOutput := 0, "remote-blocked"
			if test.wantNetwork {
				wantRequests, wantOutput = 1, "remote-reached"
			}
			if networkRequests != wantRequests {
				t.Errorf("network permission requests = %d, want %d", networkRequests, wantRequests)
			}
			if !strings.Contains(output, wantOutput) {
				t.Errorf("tool output does not contain %q:\n%s", wantOutput, output)
			}
			connected := false
			select {
			case <-reached:
				connected = true
			default:
			}
			if connected && !test.wantNetwork {
				t.Error("the helper reached the listener without a network approval")
			}
		})
	}
}
