package installtest

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/release"
	"gopkg.in/yaml.v3"
)

// Exercise the actual shell step with throwaway keys and native asset names.
// The signing job runs on Ubuntu with OpenSSL 3.
func TestReleaseSigningWorkflow(t *testing.T) {
	var workflow struct {
		Jobs map[string]struct {
			Environment yaml.Node
			Steps       []struct{ Name, Run, Uses string }
		}
	}
	if err := yaml.Unmarshal([]byte(readRepoText(t, ".github/workflows/release-artifacts.yml")), &workflow); err != nil {
		t.Fatal(err)
	}
	job := workflow.Jobs["sign-release"]
	var script string
	for _, step := range job.Steps {
		if strings.HasPrefix(step.Uses, "actions/checkout") {
			t.Fatal("signing job must not check out project code")
		}
		if step.Name == "Sign versioned checksums" {
			script = step.Run
		}
	}
	if job.Environment.Value != "release-signing" || script == "" {
		t.Fatal("missing protected signing step")
	}
	if runtime.GOOS != "linux" {
		t.Skip("signing job runs on Linux")
	}
	version, err := exec.Command("openssl", "version").Output()
	if err != nil || !strings.HasPrefix(string(version), "OpenSSL 3.") {
		t.Skip("release signing test requires OpenSSL 3")
	}
	bash := requireCommand(t, "bash")
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pubText := base64.StdEncoding.EncodeToString(der)
	pinned, err := release.ParseUpdatePublicKey(pubText)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	dir := filepath.Join(root, "dist", "release")
	mustMkdirAll(t, dir)
	var names []string
	for _, target := range []string{"linux-x64.tar.gz", "linux-arm64.tar.gz", "macos-x64.tar.gz", "macos-arm64.tar.gz", "windows-x64.zip"} {
		name := "zero-v0.2.0-" + target
		names = append(names, name)
		path := filepath.Join(dir, name)
		writeFile(t, path, []byte("fixture"), 0o600)
		if _, err := release.WriteSHA256Checksum(path); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(bash, "-c", script)
	cmd.Dir = root
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + root, "GITHUB_REF_NAME=v0.2.0",
		"ZERO_RELEASE_PUBLIC_KEY=" + pubText,
		"ZERO_RELEASE_SIGNING_KEY=" + string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})),
	}
	if err := cmd.Run(); err != nil {
		t.Fatalf("signing job failed: %v", err)
	}
	for _, name := range names {
		message := readFile(t, filepath.Join(dir, name+".sha256"))
		sig := readFile(t, filepath.Join(root, "signed", name+".sha256.sig"))
		if !ed25519.Verify(pinned, message, sig) {
			t.Fatalf("invalid signature for %s", name)
		}
	}
}
