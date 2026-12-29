package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Twigpine/zero/internal/testutil"
)

const stopHelperEnv, stopHelperDir = "ZERO_DAEMON_STOP_HELPER", "ZERO_DAEMON_STOP_DIR"

// TestDaemonStopHelperProcess is a daemon that is stopped the way a signal stops
// it, or its worker, which writes a file again and again until it is killed.
func TestDaemonStopHelperProcess(t *testing.T) {
	dir := os.Getenv(stopHelperDir)
	alive := filepath.Join(dir, "alive")
	switch os.Getenv(stopHelperEnv) {
	case "worker":
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat(filepath.Join(dir, "end")); err == nil {
				break
			}
			_ = os.WriteFile(alive, nil, 0o600)
		}
		os.Exit(0)
	case "daemon":
		env := append(os.Environ(), stopHelperEnv+"=worker")
		launcher, err := NewExecLauncher(ExecLauncherConfig{BaseArgs: []string{"-test.run=^TestDaemonStopHelperProcess$"}, Env: env})
		if err != nil {
			t.Fatal(err)
		}
		srv := newTestServerWithPaths(t, launcher, Paths{Socket: filepath.Join(dir, "d.sock"), Lock: filepath.Join(dir, "d.lock"), Status: filepath.Join(dir, "d.status")})
		go func() {
			defer srv.Shutdown() // also when the worker does not start, or Serve never returns
			testutil.WaitFor(t, "the socket", func() bool { _, err := os.Stat(filepath.Join(dir, "d.status")); return err == nil })
			if _, err := srv.opts.Manager.Start(srv.ctx, WorkerSpec{Session: "a", Cwd: dir}); err != nil {
				t.Error(err)
				return
			}
			testutil.WaitFor(t, "the worker", func() bool { _, err := os.Stat(alive); return err == nil })
		}()
		if err := srv.Serve(); err != nil {
			t.Fatal(err)
		}
		if !t.Failed() {
			os.Exit(0) // at once, like the daemon
		}
	}
}

// The process of the daemon ends when Serve returns, so no worker may be left then.
func TestStopKillsWorker(t *testing.T) {
	dir := t.TempDir()
	secureStatusTestDir(t, dir)
	alive := filepath.Join(dir, "alive")
	cmd := exec.Command(os.Args[0], "-test.run=^TestDaemonStopHelperProcess$")
	cmd.Env = append(os.Environ(), stopHelperEnv+"=daemon", stopHelperDir+"="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("daemon: %v\n%s", err, out)
	}
	// A worker that is alive writes the file again.
	if err := os.Remove(alive); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(alive); err == nil {
		_ = os.WriteFile(filepath.Join(dir, "end"), nil, 0o600)
		time.Sleep(500 * time.Millisecond)
		t.Fatal("the worker still runs after the daemon has ended")
	}
}
