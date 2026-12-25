// Package workspacetrust records which workspace roots the user has explicitly
// trusted, so Zero can gate project-scoped executable config (hooks, plugins)
// behind an opt-in per workspace and fail closed on any error.
//
// Trust is keyed on the folder that the workspace root opens (see normalize), and
// membership is an EXACT match: a nested repo or subdirectory under a trusted root
// is NOT trusted, so trusting a monorepo root does not implicitly trust a vendored
// dependency or submodule that ships its
// own .zero/. The store is a plaintext JSON file at
// <UserConfigDir>/zero/trust.json; it holds workspace paths, not secrets, so it
// is not encrypted, but it is written atomically with restrictive permissions
// (dir 0o700, file 0o600).
//
// Trust is given to the settings that the user knows. Where a sandboxed command can make
// .zero because there is none, Suspend ends the trust before the command runs.
package workspacetrust

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/fsutil"
	"github.com/Twigpine/zero/internal/sandbox"
)

// store is the on-disk JSON shape: {"trusted": ["<abs path>", ...]}.
type store struct {
	Trusted []string `json:"trusted"`
	// Suspended are the roots whose settings are not trusted until the user trusts them
	// again, not even if they are used with the trust of another root.
	Suspended []string `json:"suspended,omitempty"`
}

// errDamaged is returned for a store that is not valid JSON.
var errDamaged = errors.New("the trust store is damaged")

// trusts reports whether settings may be used with the trust in root.
func (s store) trusts(root, settings string) bool {
	return slices.Contains(s.Trusted, root) && !slices.Contains(s.Suspended, settings)
}

// storeFilePath returns <UserConfigDir>/zero/trust.json, reusing the config
// package's XDG resolution rather than re-implementing it.
func storeFilePath() (string, error) {
	dir, err := config.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config directory: %w", err)
	}
	return filepath.Join(dir, "zero", "trust.json"), nil
}

// normalize resolves a workspace root to its canonical absolute form, the folder it
// opens, so that a folder has one entry no matter which link or junction leads to it. It
// falls back to filepath.EvalSymlinks where the file system cannot name the folder, and
// to the absolute path when that errors too (typically because the path does not exist).
// Each incoming path is normalized once, at the entry points below; stored entries are
// then compared as canonical literals and never re-resolved (so a retargeted symlink
// cannot drift or forge a stored match).
func normalize(workspaceRoot string) (string, error) {
	abs, err := filepath.Abs(workspaceRoot)
	if err != nil {
		return "", fmt.Errorf("resolve absolute path for %q: %w", workspaceRoot, err)
	}
	if resolved, err := sandbox.PhysicalPath(abs); err == nil {
		return resolved, nil
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	// The path may not exist yet; the absolute form is still a stable key.
	return abs, nil
}

// loadStore reads the trust store. A missing store is not an error: it returns
// an empty store and a nil error. A store that exists but cannot be read or
// parsed returns a non-nil error so callers can fail closed.
func loadStore() (store, error) {
	path, err := storeFilePath()
	if err != nil {
		return store{}, err
	}
	// Another session can be replacing the store.
	data, err := fsutil.ReadFileWithRetry(path, nil)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return store{}, nil
		}
		return store{}, fmt.Errorf("read trust store %s: %w", path, err)
	}
	var s store
	if err := json.Unmarshal(data, &s); err != nil {
		return store{}, fmt.Errorf("parse trust store %s: %w: %w", path, errDamaged, err)
	}
	return s, nil
}

// saveStore writes the trust store atomically: normalize and dedupe entries,
// marshal with indentation, then write to a temp file (mode 0o600) in the same
// directory and rename it into place. The parent directory is created with mode
// 0o700. This mirrors the atomic-write-with-perms convention in
// internal/securefile/securefile.go (a plaintext write, no encryption here).
//
// Entries are NOT re-normalized here: they are already canonical (each incoming
// path is normalized once at its Trust/Untrust entry point). Re-resolving stored
// entries through the filesystem would re-follow symlinks at write time and let a
// retargeted symlink drift the stored value.
func saveStore(s store) error {
	path, err := storeFilePath()
	if err != nil {
		return err
	}

	// Dedupe and sort so the on-disk form is stable. Entries are treated as
	// already-canonical literals, never re-resolved.
	slices.Sort(s.Trusted)
	slices.Sort(s.Suspended)
	s.Trusted, s.Suspended = slices.Compact(s.Trusted), slices.Compact(s.Suspended)
	if s.Trusted == nil {
		s.Trusted = []string{}
	}

	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal trust store: %w", err)
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create trust store directory %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("create trust store temp file: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod trust store temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write trust store: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write trust store: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write trust store: %w", err)
	}
	if err := fsutil.RenameWithRetry(tmpPath, path, nil); err != nil {
		return fmt.Errorf("publish trust store: %w", err)
	}
	return nil
}

// changeStore applies change to the store. Several sessions can do that at once, so the
// store stays locked from reading to writing. Nothing is written if change returns false.
// Nobody can use the trust in a damaged store, so it is set aside for an empty one.
func changeStore(change func(s *store) bool) (err error) {
	path, err := storeFilePath()
	if err != nil {
		return err
	}
	unlock, err := config.LockFile(path)
	if err != nil {
		return fmt.Errorf("lock trust store: %w", err)
	}
	defer func() { err = errors.Join(err, unlock()) }()
	s, err := loadStore()
	if errors.Is(err, errDamaged) {
		err = fsutil.RenameWithRetry(path, path+".damaged", nil)
	}
	if err != nil || !change(&s) {
		return err
	}
	return saveStore(s)
}

// remove returns list without entry.
func remove(list []string, entry string) []string {
	return slices.DeleteFunc(list, func(other string) bool { return other == entry })
}

// IsTrusted reports whether the settings in settingsRoot may be used with the trust in
// workspaceRoot. The two differ in a linked working tree, which has the trust of the
// repository it was made from. It is an EXACT membership check of the normalized roots:
// no ancestor or subtree walk, so a nested repo under a trusted root is not trusted. An
// empty root returns (false, nil). A missing store returns (false, nil). A store that
// exists but cannot be read returns (false, non-nil) so callers fail closed.
func IsTrusted(workspaceRoot, settingsRoot string) (bool, error) {
	if workspaceRoot == "" || settingsRoot == "" {
		return false, nil
	}
	query, err := normalize(workspaceRoot)
	if err != nil {
		return false, err
	}
	settings, err := normalize(settingsRoot)
	if err != nil {
		return false, err
	}
	s, err := loadStore()
	if err != nil {
		return false, err
	}
	// Compare stored entries literally: they are already canonical (normalized at
	// Trust time). Re-normalizing them here would re-run EvalSymlinks on every
	// check, so a trusted path later replaced by a symlink to attacker content
	// would re-resolve to the new target and match (a false positive). Only the
	// incoming query is normalized.
	return s.trusts(query, settings), nil
}

// Suspend ends the trust in the settings of settingsRoot, where there are none yet. It
// changes nothing if workspaceRoot, whose trust they would have, is not trusted.
func Suspend(workspaceRoot, settingsRoot string) error {
	// Read without the lock first, because this runs before every command.
	if trusted, err := IsTrusted(workspaceRoot, settingsRoot); !trusted && !errors.Is(err, errDamaged) {
		return err
	}
	root, err := normalize(workspaceRoot)
	if err != nil {
		return err
	}
	settings, err := normalize(settingsRoot)
	if err != nil {
		return err
	}
	return changeStore(func(s *store) bool {
		if !s.trusts(root, settings) {
			return false
		}
		s.Trusted = remove(s.Trusted, settings)
		// Roots that are gone stay in the list. A command can move a tree away and back.
		s.Suspended = append(s.Suspended, settings)
		return true
	})
}

// Renew undoes Suspend for a linked working tree that Zero has just made again in the same
// place. What is in it comes from the repository.
func Renew(tree string) error {
	settings, err := normalize(tree)
	if err != nil {
		return err
	}
	if s, err := loadStore(); err == nil && !slices.Contains(s.Suspended, settings) {
		return nil
	}
	return changeStore(func(s *store) bool {
		before := len(s.Suspended)
		s.Suspended = remove(s.Suspended, settings)
		return len(s.Suspended) < before
	})
}

// Trust adds workspaceRoot's normalized root to the store. It is idempotent:
// trusting an already-trusted root is a no-op that returns nil.
func Trust(workspaceRoot string) error {
	norm, err := normalize(workspaceRoot)
	if err != nil {
		return err
	}
	return changeStore(func(s *store) bool {
		s.Trusted = append(s.Trusted, norm)
		s.Suspended = remove(s.Suspended, norm)
		return true
	})
}

// Untrust removes workspaceRoot's normalized root from the store and reports whether it
// was there. It is not found by the name of a junction or drive that is gone.
func Untrust(workspaceRoot string) (removed bool, err error) {
	target, err := normalize(workspaceRoot)
	if err != nil {
		return false, err
	}
	// Up to 0.15.1 a junction was stored by its own name. Such an entry has no effect
	// any more, but the list still shows it.
	name, err := filepath.Abs(workspaceRoot)
	if err != nil {
		return false, err
	}
	err = changeStore(func(s *store) bool {
		before := len(s.Trusted)
		s.Trusted = remove(remove(s.Trusted, target), name)
		removed = len(s.Trusted) < before
		return removed
	})
	return removed && err == nil, err
}

// List returns the sorted normalized trusted roots. A missing store returns an
// empty slice and a nil error.
func List() ([]string, error) {
	s, err := loadStore()
	if err != nil {
		return nil, err
	}
	return slices.Sorted(slices.Values(s.Trusted)), nil
}
