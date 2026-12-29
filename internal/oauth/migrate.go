package oauth

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
)

// migrateFile runs under the store write lock after validating the old schema.
// The presence of a key normally rules out plaintext. A failed migration can
// leave the key beside the original JSON, so record the exact pending input
// before creating a key. The empty directory holds no tokens and lives in the
// same protected publication directory that Reset cleans.
func (s *Store) migrateFile(data []byte) error {
	path := s.blob.location()
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	name := filepath.Base(path)
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("legacy token store must be a regular file")
	}
	dir := PublicationDir(name)
	pending := filepath.Join(dir, "publish-migrate-"+hexDigest(data))
	_, keyErr := root.Lstat(name + ".secret")
	switch {
	case errors.Is(keyErr, os.ErrNotExist):
		if err := root.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := root.Mkdir(pending, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	case keyErr != nil:
		return keyErr
	}
	marker, err := root.Lstat(pending)
	if err != nil || !marker.IsDir() {
		return errors.New("refusing plaintext replacement of an encrypted store")
	}

	// Preserve the original bytes, including any fields unknown to this build.
	sealed, err := s.crypter.Seal(data)
	if err != nil {
		return err
	}
	if err := s.blob.write(sealed); err != nil {
		// Directory sync can fail after the atomic rename. Preserve the
		// original error but revoke the retry once ciphertext is visible.
		if current, readErr := root.ReadFile(name); readErr == nil && bytes.Equal(current, sealed) {
			return errors.Join(err, root.Remove(pending))
		}
		return err
	}
	return root.Remove(pending)
}
