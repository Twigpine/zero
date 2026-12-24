package testutil

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// RunWithModelList runs the calling test again in a process of its own, with list
// as the models.dev list on disk, and reports whether this is that process. The
// caller returns when it is false. The list is read once per process, so it would
// also reach the tests that run later. Nothing is fetched.
func RunWithModelList(t *testing.T, list string) bool {
	t.Helper()
	const marker = "ZERO_TEST_WITH_MODEL_LIST"
	if os.Getenv(marker) == t.Name() {
		return true
	}
	path := filepath.Join(t.TempDir(), "modelsdev.json")
	if err := os.WriteFile(path, []byte(list), 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	command.Env = append(os.Environ(), marker+"="+t.Name(), "ZERO_MODELS_CACHE_PATH="+path, "ZERO_DISABLE_MODELS_FETCH=", "ZERO_MODELS_URL=http://127.0.0.1:0")
	output, err := command.CombinedOutput()
	if err != nil || !bytes.Contains(output, []byte("--- PASS: "+t.Name())) {
		t.Fatalf("the test failed in its own process: %v\n%s", err, output)
	}
	return false
}
