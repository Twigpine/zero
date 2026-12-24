package agent

import (
	"context"
	"strings"
	"sync"

	"github.com/Twigpine/zero/internal/workspaceindex"
)

// WorkspaceScan builds the two parts of the system prompt that list the
// workspace, the seed and the repo map, in the background. Most of the time it
// takes goes to asking git what it ignores, so a caller with something else slow
// to do before Run starts the scan first and passes it in Options.WorkspaceScan.
type WorkspaceScan struct {
	cwd    string
	cancel context.CancelFunc
	done   chan struct{}

	seed    string
	repoMap string
}

// StartWorkspaceScan starts scanning cwd. The caller must Stop the scan.
func StartWorkspaceScan(cwd string) *WorkspaceScan {
	ctx, cancel := context.WithCancel(context.Background())
	scan := &WorkspaceScan{cwd: strings.TrimSpace(cwd), cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(scan.done)
		if scan.cwd == "" {
			return
		}
		ignored := workspaceindex.LookUpIgnored(ctx, scan.cwd)
		var walks sync.WaitGroup
		walks.Go(func() { scan.seed = workspaceSeedContext(scan.cwd, ignored) })
		walks.Go(func() { scan.repoMap = repoMapContext(scan.cwd, ignored) })
		walks.Wait()
	}()
	return scan
}

// Stop ends a scan nobody will use, git and the walks through the workspace
// alike, and waits until they are gone, so that the workspace can be removed. It
// does nothing to a finished scan.
func (scan *WorkspaceScan) Stop() {
	scan.cancel()
	<-scan.done
}

// covers reports whether the scan is one of cwd.
func (scan *WorkspaceScan) covers(cwd string) bool {
	return scan != nil && scan.cwd == strings.TrimSpace(cwd)
}

// Done is closed once the scan has ended.
func (scan *WorkspaceScan) Done() <-chan struct{} {
	return scan.done
}

func (scan *WorkspaceScan) sections() (seed, repoMap string) {
	<-scan.done
	return scan.seed, scan.repoMap
}
