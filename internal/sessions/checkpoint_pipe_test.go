//go:build !windows

package sessions

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestCaptureSkipsAPipe(t *testing.T) {
	store, ws := newCkStore(t)
	if err := syscall.Mkfifo(filepath.Join(ws, "pipe"), 0o644); err != nil {
		t.Skipf("no named pipes here: %v", err)
	}
	done := make(chan CheckpointPayload, 1)
	go func() {
		payload, _ := store.SnapshotForCheckpoint("s", ws, "write_file", []string{"pipe"})
		done <- payload
	}()
	select {
	case payload := <-done:
		if len(payload.Files) != 1 || !payload.Files[0].Skipped || payload.Files[0].Absent {
			t.Errorf("got %+v, want the pipe to be skipped", payload)
		}
	case <-time.After(5 * time.Second):
		t.Error("the checkpoint still waits for the pipe")
	}
}
