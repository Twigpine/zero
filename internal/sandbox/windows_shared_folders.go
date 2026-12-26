package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Twigpine/zero/internal/fsutil"
)

const (
	windowsSharedFoldersSchemaVersion = 1
	// windowsSharedFoldersMaxAge is how long one look for shared folders counts.
	windowsSharedFoldersMaxAge = 24 * time.Hour
)

// WindowsSharedFolders is the result of the last look for folders that every
// account on the machine may write to. A sandboxed command could write there as
// well, so Zero denies it where it may change the permissions of the folder.
type WindowsSharedFolders struct {
	SchemaVersion int       `json:"schemaVersion"`
	CheckedAt     time.Time `json:"checkedAt"`
	// Identity is the one that the deny entries name. Another user has another, and a
	// folder that is closed for one is open for the other.
	Identity string `json:"identity,omitempty"`
	// Protected are the folders on which Zero put a deny entry.
	Protected []string `json:"protected,omitempty"`
	// Open are the folders that a sandboxed command can still write to.
	Open []string `json:"open,omitempty"`
	// Pending are the open folders that no command has begun to close. The one that
	// found them ended before that, and the next goes on with them.
	Pending []string `json:"pending,omitempty"`
	// Incomplete says that the look took too long and ended early or could not see the
	// permissions of a file, or that the result cannot be read.
	Incomplete bool `json:"incomplete,omitempty"`
}

func windowsSharedFoldersPath(sandboxHome string) string {
	return filepath.Join(filepath.Clean(sandboxHome), "windows-shared-folders.json")
}

// LoadWindowsSharedFolders returns the last result. It reports false when there
// is none, or none that this version can read, which is Incomplete then.
func LoadWindowsSharedFolders(sandboxHome string) (WindowsSharedFolders, bool, error) {
	if strings.TrimSpace(sandboxHome) == "" {
		return WindowsSharedFolders{}, false, errors.New("windows sandbox home is required")
	}
	content, err := fsutil.ReadFileWithRetry(windowsSharedFoldersPath(sandboxHome), nil)
	if errors.Is(err, os.ErrNotExist) {
		return WindowsSharedFolders{}, false, nil
	}
	if err != nil {
		return WindowsSharedFolders{}, false, fmt.Errorf("read windows shared folders: %w", err)
	}
	var folders WindowsSharedFolders
	if json.Unmarshal(content, &folders) != nil || folders.SchemaVersion != windowsSharedFoldersSchemaVersion {
		return WindowsSharedFolders{Incomplete: true}, false, nil
	}
	return folders, true, nil
}

func saveWindowsSharedFolders(sandboxHome string, folders WindowsSharedFolders) error {
	folders.SchemaVersion = windowsSharedFoldersSchemaVersion
	content, err := json.MarshalIndent(folders, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal windows shared folders: %w", err)
	}
	path := windowsSharedFoldersPath(sandboxHome)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create windows shared folders dir: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".windows-shared-folders-*.tmp")
	if err != nil {
		return fmt.Errorf("create windows shared folders temp file: %w", err)
	}
	_, err = tmp.Write(content)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = fsutil.RenameWithRetry(tmp.Name(), path, nil)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("write windows shared folders: %w", err)
	}
	return nil
}

// fresh reports whether the result is recent enough to go without a new look.
func (folders WindowsSharedFolders) fresh(now time.Time) bool {
	age := now.Sub(folders.CheckedAt)
	return age >= 0 && age < windowsSharedFoldersMaxAge
}

// windowsPathKeyWithin reports whether a path is the root or below it. Both are
// keys from windowsCapabilityPathKey.
func windowsPathKeyWithin(root, path string) bool {
	return root != "" && (path == root || strings.HasPrefix(path, strings.TrimSuffix(root, `\`)+`\`))
}
