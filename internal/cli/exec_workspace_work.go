package cli

import (
	"context"

	"github.com/Twigpine/zero/internal/agent"
)

// execWorkspaceWork is what `zero exec` has to find out about the workspace
// before the first model request: the listing for the system prompt, and which
// scratch files are there already. Nearly all of that is waiting for git, so it
// runs in the background while the MCP servers connect.
type execWorkspaceWork struct {
	scan *agent.WorkspaceScan

	cancel       context.CancelFunc
	baselineDone chan struct{}
	baseline     scratchFileBaseline
}

func startExecWorkspaceWork(workspaceRoot string) *execWorkspaceWork {
	ctx, cancel := context.WithCancel(context.Background())
	work := &execWorkspaceWork{
		scan:         agent.StartWorkspaceScan(workspaceRoot),
		cancel:       cancel,
		baselineDone: make(chan struct{}),
	}
	go func() {
		defer close(work.baselineDone)
		work.baseline = scratchFileSnapshot(ctx, workspaceRoot)
	}()
	return work
}

// scratchBaseline waits for the scratch files that were there at the start.
func (work *execWorkspaceWork) scratchBaseline() scratchFileBaseline {
	<-work.baselineDone
	return work.baseline
}

// stop ends work a run that returned early will not use, and waits for its git
// processes: they run in the workspace, which the caller may be about to remove.
func (work *execWorkspaceWork) stop() {
	work.cancel()
	<-work.baselineDone
	work.scan.Stop()
}
