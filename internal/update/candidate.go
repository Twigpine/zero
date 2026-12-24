package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Twigpine/zero/internal/release"
)

// Run only the authenticated candidate in the private extraction directory.
// Never execute a staging pathname in the potentially writable install directory.
// Match the bytes copied through the promotion handle to the ones we probed.
func stageCandidate(ctx context.Context, source, target, version string) (*stagedBinary, error) {
	// A relative TMPDIR must not make the child resolve its own path again
	// relative to cmd.Dir.
	source, err := filepath.Abs(source)
	if err != nil {
		return nil, fmt.Errorf("resolve candidate: %w", err)
	}
	if err := os.Chmod(source, 0o700); err != nil {
		return nil, fmt.Errorf("prepare candidate for --version: %w", err)
	}
	digest, err := release.SHA256File(source)
	if err != nil {
		return nil, fmt.Errorf("hash candidate: %w", err)
	}
	if err := checkCandidateVersion(ctx, source, version); err != nil {
		return nil, err
	}
	staged, err := stageBinary(source, target)
	if err != nil {
		return nil, fmt.Errorf("stage %s: %w", filepath.Base(target), err)
	}
	if staged.digest != digest {
		staged.discard()
		return nil, errors.New("candidate changed after --version check")
	}
	return staged, nil
}

func checkCandidateVersion(ctx context.Context, path, version string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Dir = filepath.Dir(path)
	cmd.Env = []string{}
	cmd.WaitDelay = time.Second
	var stdout versionOutput
	cmd.Stdout = &stdout
	err := cmd.Run()
	if ctx.Err() != nil {
		return fmt.Errorf("candidate --version: %w", ctx.Err())
	}
	if err != nil {
		return fmt.Errorf("candidate --version: %w", err)
	}
	if strings.TrimSuffix(strings.TrimSuffix(string(stdout), "\n"), "\r") != "zero "+version {
		return fmt.Errorf("candidate --version did not report zero %s", version)
	}
	return nil
}

// A broken release can print arbitrary output. Bound the capture and never
// echo the child process's stdout or stderr in an update error.
type versionOutput []byte

func (out *versionOutput) Write(p []byte) (int, error) {
	if len(*out)+len(p) > 128 {
		return 0, errors.New("too much version output")
	}
	*out = append(*out, p...)
	return len(p), nil
}
