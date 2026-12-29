package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/mcp"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/tui"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// The interactive runs of one session can overlap: a cancelled run is still
// winding down while the next one starts. Each has to compare with the files
// that were there when it started itself.
func TestInteractiveRunsCompareScratchFilesWithTheirOwnStart(t *testing.T) {
	root := t.TempDir()
	runGitForScratchTest(t, root, "init")
	setCLIUserConfigRoot(t)
	userConfigPath := filepath.Join(t.TempDir(), "zero", "config.json")

	var options tui.Options
	var stdout, stderr bytes.Buffer
	exitCode := runWithDeps([]string{}, &stdout, &stderr, appDeps{
		getwd: func() (string, error) { return root, nil },
		resolveConfig: func(string, config.Overrides) (config.ResolvedConfig, error) {
			return config.ResolvedConfig{MaxTurns: 12}, nil
		},
		newProvider: func(config.ProviderProfile) (zeroruntime.Provider, error) {
			t.Fatal("newProvider should not be called without a resolved provider")
			return nil, nil
		},
		userConfigPath: func() (string, error) { return userConfigPath, nil },
		registerMCPTools: func(context.Context, *tools.Registry, config.MCPConfig, mcp.RegisterOptions) (mcpToolRuntime, error) {
			return noopMCPRuntime{}, nil
		},
		runTUI: func(_ context.Context, launched tui.Options) int {
			options = launched
			return 0
		},
	})
	if exitCode != 0 || options.PrepareRunCompletionWarning == nil {
		t.Fatalf("exit code = %d, PrepareRunCompletionWarning set = %v, stderr = %q", exitCode, options.PrepareRunCompletionWarning != nil, stderr.String())
	}

	cancelledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	cancelledRun := options.PrepareRunCompletionWarning(cancelledCtx)
	firstRun := options.PrepareRunCompletionWarning(t.Context())
	if err := os.WriteFile(filepath.Join(root, "debug_first.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	secondRun := options.PrepareRunCompletionWarning(t.Context())

	if got := secondRun(); got != "" {
		t.Errorf("the second run reports a file that was there when it started: %q", got)
	}
	if got := firstRun(); !strings.Contains(got, "debug_first.txt") {
		t.Errorf("the first run does not report the file it left behind: %q", got)
	}
	if got := cancelledRun(); got != "" {
		t.Errorf("a cancelled run still ran git: %q", got)
	}
}
