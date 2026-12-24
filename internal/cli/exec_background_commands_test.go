package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/sessions"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/worktrees"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// holdConnectionArg makes this test binary the command a run leaves behind (see
// TestMain). It connects to the test and stays until the test hangs up, so the
// connection closes when the process ends, and a failed test leaves no process.
const holdConnectionArg = "--zero-test-hold-connection"

func holdConnection(address string) int {
	conn, err := net.Dial("tcp", address)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer conn.Close()
	_, _ = io.Copy(io.Discard, conn)
	return 0
}

// backgroundCommandProvider starts a command, and answers once it is running.
type backgroundCommandProvider struct {
	toolCallingExecProvider
	connected <-chan net.Conn
	conn      *net.Conn
}

func (provider backgroundCommandProvider) StreamCompletion(ctx context.Context, request zeroruntime.CompletionRequest) (<-chan zeroruntime.StreamEvent, error) {
	if request.Messages[len(request.Messages)-1].Role == zeroruntime.MessageRoleTool {
		select {
		case *provider.conn = <-provider.connected:
		case <-time.After(30 * time.Second):
			return nil, errors.New("the background command never started: " + request.Messages[len(request.Messages)-1].Content)
		}
	}
	return provider.toolCallingExecProvider.StreamCompletion(ctx, request)
}

// The ids that name a background command end with the run, so a command that
// outlives it can no longer be listed or stopped. It also has to be gone before
// the run gives its worktree back.
func TestRunExecStopsItsBackgroundCommandsBeforeItReleasesTheWorktree(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	connected := make(chan net.Conn, 1)
	go func() {
		if conn, err := listener.Accept(); err == nil {
			connected <- conn
		}
	}()
	// Found through PATH, because the folder's name can need quotes and every
	// shell has its own.
	t.Setenv("PATH", filepath.Dir(os.Args[0])+string(os.PathListSeparator)+os.Getenv("PATH"))
	name := filepath.Base(os.Args[0])
	if strings.ContainsAny(name, " \t&()\x27\"") {
		t.Skipf("the test binary was built as %q, a name that a shell would split", name)
	}
	command := name + " " + holdConnectionArg + " " + listener.Addr().String()
	arguments, err := json.Marshal(map[string]any{"cmd": command, "yield_time_ms": 10})
	if err != nil {
		t.Fatal(err)
	}

	cwd := t.TempDir()
	deps := providerErrorExecDeps(t, sessions.NewStore(sessions.StoreOptions{RootDir: t.TempDir()}), cwd)
	resolve, disabled := deps.resolveConfig, false
	deps.resolveConfig = func(root string, overrides config.Overrides) (config.ResolvedConfig, error) {
		resolved, err := resolve(root, overrides)
		resolved.Sandbox.Enabled = &disabled
		return resolved, err
	}
	var conn net.Conn
	t.Cleanup(func() {
		if conn != nil {
			conn.Close()
		}
	})
	deps.newProvider = func(config.ProviderProfile) (zeroruntime.Provider, error) {
		return backgroundCommandProvider{
			toolCallingExecProvider: toolCallingExecProvider{toolCallID: "c1", toolName: "exec_command", arguments: string(arguments), answer: "the server is running"},
			connected:               connected,
			conn:                    &conn,
		}, nil
	}
	deps.prepareWorktree = func(context.Context, worktrees.Options) (worktrees.Result, error) {
		return worktrees.Result{Path: cwd, LockAcquired: true}, nil
	}
	var stdout, stderr bytes.Buffer
	const notice = "zero: background commands still running at the end of the run, now stopped: 1\n"
	released, reported, stopped := false, false, false
	deps.releaseWorktree = func(context.Context, worktrees.Options, string) error {
		released = true
		// The notice is written once the command has ended, so it has to be there
		// already. The connection then shows that this is true.
		reported = strings.Contains(stderr.String(), notice)
		stopped = conn != nil && connectionEnded(conn)
		return nil
	}

	exitCode := runWithDeps([]string{"exec", "--worktree", "--permission-mode", "full-auto", "--no-completion-gate", "start the server"}, &stdout, &stderr, deps)
	if exitCode != exitSuccess || !strings.Contains(stdout.String(), "the server is running") {
		t.Fatalf("exit code = %d, stdout = %q, stderr = %q", exitCode, stdout.String(), stderr.String())
	}
	if !released {
		t.Fatal("the worktree was not released")
	}
	if !reported {
		t.Errorf("the checkout was released before the command was reported as stopped: stderr = %q, want %q", stderr.String(), notice)
	}
	if !stopped {
		t.Error("the background command was still running when the checkout was released")
	}
}

func connectionEnded(conn net.Conn) bool {
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err := io.ReadFull(conn, make([]byte, 1))
	return err != nil && !errors.Is(err, os.ErrDeadlineExceeded)
}

func TestRunExecSaysNothingAboutBackgroundCommandsWithoutOne(t *testing.T) {
	deps := providerErrorExecDeps(t, sessions.NewStore(sessions.StoreOptions{RootDir: t.TempDir()}), t.TempDir())
	deps.newProvider = func(config.ProviderProfile) (zeroruntime.Provider, error) {
		return toolCallingExecProvider{toolCallID: "c1", toolName: "list_directory", arguments: `{"path":"."}`, answer: "done"}, nil
	}
	var stdout, stderr bytes.Buffer
	if exitCode := runWithDeps([]string{"exec", "--no-completion-gate", "list the files"}, &stdout, &stderr, deps); exitCode != exitSuccess {
		t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
	}
	if strings.Contains(stderr.String(), "background command") {
		t.Fatalf("stderr = %q, want no word about background commands", stderr.String())
	}
}

// survivingCommands is an exec_command tool whose commands do not all end when
// they are told to.
type survivingCommands struct {
	tools.Tool
	tools.ExecSessionController
	asked, left []int
}

func (survivingCommands) Name() string { return tools.ExecCommandToolName }

func (tool survivingCommands) StopAllExecSessions() []int { return tool.asked }

func (tool survivingCommands) ExecSessions() []tools.ExecSessionSnapshot {
	return make([]tools.ExecSessionSnapshot, len(tool.left))
}

func TestStopExecBackgroundCommandsCountsOnlyCommandsThatEnded(t *testing.T) {
	const stopped, left = "still running at the end of the run, now stopped: ", "did not stop and may still be running: "
	for _, test := range []struct {
		name        string
		asked, left []int
		want        string
	}{
		{"all ended", []int{1, 2}, nil, "zero: background commands " + stopped + "2\n"},
		{"one is left", []int{1, 2, 3}, []int{2}, "zero: background commands " + stopped + "2\nzero: background commands that " + left + "1\n"},
		{"none ended", []int{1}, []int{1}, "zero: background commands that " + left + "1\n"},
		{"none were running", nil, nil, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			registry := tools.NewRegistry()
			registry.Register(survivingCommands{asked: test.asked, left: test.left})
			var stderr bytes.Buffer
			stopExecBackgroundCommands(&stderr, registry)
			if stderr.String() != test.want {
				t.Errorf("stderr = %q, want %q", stderr.String(), test.want)
			}
		})
	}
}
