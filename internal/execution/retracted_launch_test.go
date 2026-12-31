package execution

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A LAUNCH THE HELPER TAKES BACK MUST NOT SURVIVE IN EITHER RESULT.
//
// The Windows helper publishes childLaunched before it resumes the suspended
// child, so the fact is readable while the child has still executed nothing. A
// poll landing in that window latched it, and the latch outlived the file: the
// terminal read finds the report cleaned away and restores what was observed, so
// a child that never became runnable was reported as launched, and the write-jail
// trade it never made was disclosed as if it had.
//
// The helper retracts with an explicit false, and this is the interleaving that
// pins it: publish, live read, retract, poll, then finish and read terminally.
func TestARetractedLaunchIsNotCommittedLiveOrTerminally(t *testing.T) {
	directory := t.TempDir()
	reportPath := filepath.Join(directory, "report.json")
	command := liveHelperCommand(t, reportPath, true)

	manager := NewProcessManager(ProcessManagerOptions{})
	result, err := manager.Start(context.Background(), ProcessStart{
		Prepared: PreparedCommand{
			Command:                   command,
			ChildLaunchOwnedByAdapter: true,
			Enforcement:               Enforcement{Notices: []string{liveLaunchNotice}},
			Report:                    liveReportReader(reportPath),
		},
		Request: liveRequest(t),
	}, 300*time.Millisecond)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { manager.StopAll() })

	// SETUP: the publication window. The live read has to have seen the positive,
	// or the revocation below would have nothing to revoke.
	if result.Exited {
		t.Fatal("SETUP INVALID: the stand-in helper exited, so the live lifecycle is not under test")
	}
	if !ResolveChildLaunched(true, result.ChildLaunchOwnedByAdapter, result.Report) {
		t.Fatal("SETUP INVALID: the published launch was not observed live, so this test cannot show it being taken back")
	}

	// The resume fails: the helper retracts the record it published.
	if err := os.WriteFile(reportPath, []byte(`{"childLaunched":false}`), 0o600); err != nil {
		t.Fatal(err)
	}

	polled, err := manager.Continue(context.Background(), ProcessContinue{ProcessID: result.ProcessID, Wait: 200 * time.Millisecond})
	if err != nil {
		t.Fatalf("Continue: %v", err)
	}
	if polled.Exited {
		t.Fatal("SETUP INVALID: the helper exited before the poll, so the live poll is not under test")
	}
	if ResolveChildLaunched(true, polled.ChildLaunchOwnedByAdapter, polled.Report) {
		t.Error("a live poll still reports a launch the helper retracted, so the disclosure stands for a child that never ran")
	}

	// Finish. The terminal read must not resurrect the retracted launch.
	if !manager.Stop(result.ProcessID) {
		t.Fatal("Stop: process not found")
	}
	final, err := manager.Continue(context.Background(), ProcessContinue{ProcessID: result.ProcessID, Wait: time.Second})
	if err != nil {
		t.Fatalf("Continue after stop: %v", err)
	}
	if !final.Exited {
		t.Fatal("SETUP INVALID: the helper never exited, so there is no terminal result under test")
	}
	if ResolveChildLaunched(true, final.ChildLaunchOwnedByAdapter, final.Report) {
		t.Error("the final result reports a launch the helper retracted")
	}
}

// A HELPER THAT CANNOT WRITE THE FALSE REMOVES THE REPORT INSTEAD, and that has
// to take the launch back as well. Nothing else removes the file before the last
// read, so a report that said launched and is gone was withdrawn.
//
// Both moments are covered, because the helper exits right after it gives up: a
// poll can land in between, and usually none does.
func TestADiscardedLaunchReportTakesTheLaunchBack(t *testing.T) {
	for _, testCase := range []struct {
		name string
		poll bool
	}{
		{name: "seen by a live poll", poll: true},
		{name: "seen only by the last read", poll: false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			reportPath := filepath.Join(t.TempDir(), "report.json")
			manager := NewProcessManager(ProcessManagerOptions{})
			result := startObservedLaunch(t, manager, reportPath, nil)

			if err := os.Remove(reportPath); err != nil {
				t.Fatal(err)
			}
			if testCase.poll {
				polled := pollLive(t, manager, result.ProcessID)
				if ResolveChildLaunched(true, polled.ChildLaunchOwnedByAdapter, polled.Report) {
					t.Error("a live poll still reports a launch whose report the helper discarded")
				}
			}

			final := stopAndFinish(t, manager, result.ProcessID)
			if ResolveChildLaunched(true, final.ChildLaunchOwnedByAdapter, final.Report) {
				t.Error("the final result reports a launch whose report the helper discarded")
			}
		})
	}
}

// A READ THAT FAILS IS NOT A WITHDRAWAL. The helper may be halfway through
// writing, so a launch that was seen stays until a readable report says otherwise.
func TestAnUnreadableReportLeavesAnObservedLaunch(t *testing.T) {
	reportPath := filepath.Join(t.TempDir(), "report.json")
	manager := NewProcessManager(ProcessManagerOptions{})
	result := startObservedLaunch(t, manager, reportPath, nil)

	if err := os.WriteFile(reportPath, []byte(`{"childLaun`), 0o600); err != nil {
		t.Fatal(err)
	}
	polled := pollLive(t, manager, result.ProcessID)
	if !ResolveChildLaunched(true, polled.ChildLaunchOwnedByAdapter, polled.Report) {
		t.Error("a half-written report took back a launch that was seen")
	}
	final := stopAndFinish(t, manager, result.ProcessID)
	if final.ReportErr == nil {
		t.Fatal("SETUP INVALID: the last read succeeded, so a failed one is not under test")
	}
	if !ResolveChildLaunched(true, final.ChildLaunchOwnedByAdapter, final.Report) {
		t.Error("the final result lost a launch that was seen, because its last read failed")
	}
}

// AND A GENUINE LAUNCH STILL SURVIVES ITS OWN CLEANUP, which removes the report
// too. A poll that arrives after the cleanup and before the result is recorded
// finds no file, and must not read that as a withdrawal.
func TestAConfirmedLaunchSurvivesTheReportCleanup(t *testing.T) {
	reportPath := filepath.Join(t.TempDir(), "report.json")
	manager := NewProcessManager(ProcessManagerOptions{})
	processID := make(chan int, 1)
	cleaned := make(chan ProcessResult, 1)
	result := startObservedLaunch(t, manager, reportPath, func() {
		_ = os.Remove(reportPath)
		polled, _ := manager.Continue(context.Background(), ProcessContinue{ProcessID: <-processID, Wait: 50 * time.Millisecond})
		cleaned <- polled
	})
	processID <- result.ProcessID

	final := stopAndFinish(t, manager, result.ProcessID)
	polled := <-cleaned
	if polled.ProcessID != result.ProcessID || polled.Exited {
		t.Fatalf("SETUP INVALID: the poll during the cleanup returned %+v, so it did not see a live command without a report", polled)
	}
	if !ResolveChildLaunched(true, polled.ChildLaunchOwnedByAdapter, polled.Report) {
		t.Error("a poll during the plan's cleanup lost a confirmed launch")
	}
	if !ResolveChildLaunched(true, final.ChildLaunchOwnedByAdapter, final.Report) {
		t.Error("a confirmed launch was lost when the plan's cleanup removed its report")
	}
}

// startObservedLaunch starts the stand-in helper and requires that its published
// launch was seen live, or there would be nothing to take back.
func startObservedLaunch(t *testing.T, manager *ProcessManager, reportPath string, cleanup func()) ProcessResult {
	t.Helper()
	result, err := manager.Start(context.Background(), ProcessStart{
		Prepared: PreparedCommand{
			Command:                   liveHelperCommand(t, reportPath, true),
			ChildLaunchOwnedByAdapter: true,
			Enforcement:               Enforcement{Notices: []string{liveLaunchNotice}},
			Report:                    liveReportReader(reportPath),
			Cleanup:                   cleanup,
		},
		Request: liveRequest(t),
	}, 300*time.Millisecond)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { manager.StopAll() })
	if result.Exited {
		t.Fatal("SETUP INVALID: the stand-in helper exited, so the live lifecycle is not under test")
	}
	if !ResolveChildLaunched(true, result.ChildLaunchOwnedByAdapter, result.Report) {
		t.Fatal("SETUP INVALID: the published launch was not observed live")
	}
	return result
}

func pollLive(t *testing.T, manager *ProcessManager, processID int) ProcessResult {
	t.Helper()
	polled, err := manager.Continue(context.Background(), ProcessContinue{ProcessID: processID, Wait: 200 * time.Millisecond})
	if err != nil {
		t.Fatalf("Continue: %v", err)
	}
	if polled.Exited {
		t.Fatal("SETUP INVALID: the helper exited before the poll, so the live poll is not under test")
	}
	return polled
}

func stopAndFinish(t *testing.T, manager *ProcessManager, processID int) ProcessResult {
	t.Helper()
	if !manager.Stop(processID) {
		t.Fatal("Stop: process not found")
	}
	final, err := manager.Continue(context.Background(), ProcessContinue{ProcessID: processID, Wait: 10 * time.Second})
	if err != nil {
		t.Fatalf("Continue after stop: %v", err)
	}
	if !final.Exited {
		t.Fatal("SETUP INVALID: the helper never exited, so there is no terminal result under test")
	}
	return final
}
