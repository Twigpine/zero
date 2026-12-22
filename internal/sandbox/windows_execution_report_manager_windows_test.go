//go:build windows

package sandbox

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/execution"
)

// THE HELPER AND THE PROCESS MANAGER HAVE TO AGREE ON WHAT A WITHDRAWN LAUNCH
// LOOKS LIKE. The helper publishes the launch before it resumes the child, so a
// poll can see it, and then the resume fails. Whether the helper manages to write
// the explicit false or only to remove the report, the session must stop showing
// a launch, or its enforcement notices describe a child that never ran.
//
// Each side has its own tests against a stand-in for the other. This one runs the
// real report writer against the real manager.
func TestAFailedResumeTakesTheLaunchBackFromTheProcessManager(t *testing.T) {
	const notice = "denyRead is configured, so the write jail is not confining writes"
	for _, testCase := range []struct {
		name         string
		breakRetract bool
		wantKeep     bool
	}{
		{name: "retracted with an explicit false", wantKeep: true},
		{name: "report discarded because the false could not be written", breakRetract: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "report.json")
			report, err := openWindowsExecutionReport(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { report.close(false) })

			workspace := t.TempDir()
			manager := execution.NewProcessManager(execution.ProcessManagerOptions{})
			t.Cleanup(func() { manager.StopAll() })
			started, err := manager.Start(context.Background(), execution.ProcessStart{
				Prepared: execution.PreparedCommand{
					// Stands in for the helper process, which outlives the window.
					// It must not read its input, which is empty.
					Command:                   exec.Command("ping", "-n", "31", "127.0.0.1"),
					ChildLaunchOwnedByAdapter: true,
					Enforcement:               execution.Enforcement{Notices: []string{notice}},
					Report:                    CommandPlan{executionReportPath: path}.ExecutionReport,
				},
				Request: execution.Request{
					Origin:           execution.OriginInteractiveCommand,
					Mode:             execution.ModeInteractive,
					Command:          execution.Command{Name: "helper"},
					WorkingDirectory: workspace,
					WorkspaceRoots:   []string{workspace},
					Approval:         execution.ApprovalContext{PolicyVersion: execution.PolicyVersion},
				},
			}, 100*time.Millisecond)
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			poll := func(wait time.Duration) execution.ProcessResult {
				t.Helper()
				result, err := manager.Continue(context.Background(), execution.ProcessContinue{ProcessID: started.ProcessID, Wait: wait})
				if err != nil {
					t.Fatalf("Continue: %v", err)
				}
				return result
			}
			launched := func(result execution.ProcessResult) bool {
				return execution.ResolveChildLaunched(true, result.ChildLaunchOwnedByAdapter, result.Report)
			}

			keep, err := publishThenResume(report, func() error {
				if seen := poll(100 * time.Millisecond); seen.Exited || !launched(seen) {
					t.Fatalf("SETUP INVALID: the poll before the resume saw exited=%v launched=%v, so there is no launch to take back", seen.Exited, launched(seen))
				}
				if testCase.breakRetract {
					// Makes the write of the explicit false fail.
					_ = report.file.Close()
				}
				return errors.New("STATUS_ACCESS_DENIED")
			})
			if err == nil || keep != testCase.wantKeep {
				t.Fatalf("SETUP INVALID: publishThenResume = (%v, %v), want keep %v and an error", keep, err, testCase.wantKeep)
			}
			report.close(keep)

			live := poll(100 * time.Millisecond)
			if live.Exited {
				t.Fatal("SETUP INVALID: the stand-in helper exited, so no live poll is under test")
			}
			if launched(live) {
				t.Error("a live poll still reports a launch after the resume failed")
			}
			if !manager.Stop(started.ProcessID) {
				t.Fatal("Stop: process not found")
			}
			final := poll(10 * time.Second)
			if !final.Exited {
				t.Fatal("SETUP INVALID: the stand-in helper never exited")
			}
			if launched(final) {
				t.Error("the final result reports a launch after the resume failed")
			}
		})
	}
}
