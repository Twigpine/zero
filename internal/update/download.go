package update

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"

	"github.com/Twigpine/zero/internal/release"
)

// Set by zero-release at build time. Neither a mirror nor runtime environment
// variables can supply a verification key for an installed binary.
var releasePublicKey string

const (
	maxArchiveSize  = 512 << 20
	maxChecksumSize = 4 << 10
)

// The signature covers the exact checksum bytes, including the versioned,
// platform-specific archive name. Authenticate and bind those bytes before
// downloading the large archive, then hash the archive before extraction.
func downloadSignedArchive(ctx context.Context, asset AssetCheck, path string) error {
	if asset.SignatureURL == "" {
		return fmt.Errorf("missing release signature %s.sig", asset.ChecksumName)
	}
	key, err := release.ParseUpdatePublicKey(releasePublicKey)
	if err != nil {
		return err
	}
	var checksum, signature bytes.Buffer
	if err := download(ctx, asset.ChecksumURL, &checksum, maxChecksumSize); err != nil {
		return fmt.Errorf("download release checksum: %w", err)
	}
	if err := download(ctx, asset.SignatureURL, &signature, ed25519.SignatureSize); err != nil {
		return fmt.Errorf("download release signature: %w", err)
	}
	if !ed25519.Verify(key, checksum.Bytes(), signature.Bytes()) {
		return errors.New("invalid release checksum signature")
	}
	parsed, err := release.ParseSHA256Checksum(checksum.String())
	if err != nil {
		return fmt.Errorf("parse signed release checksum: %w", err)
	}
	if parsed.FileName != filepath.Base(path) {
		return fmt.Errorf("checksum file references %s, expected %s", parsed.FileName, filepath.Base(path))
	}
	if err := downloadFile(ctx, asset.ArchiveURL, path); err != nil {
		return fmt.Errorf("download release archive: %w", err)
	}
	actual, err := release.SHA256File(path)
	if err != nil {
		return fmt.Errorf("hash release archive: %w", err)
	}
	if actual != parsed.Checksum {
		return fmt.Errorf("checksum mismatch for %s", parsed.FileName)
	}
	return nil
}

func downloadFile(ctx context.Context, rawURL, destPath string) error {
	out, err := os.OpenFile(destPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	downloadErr := download(ctx, rawURL, out, maxArchiveSize)
	return errors.Join(downloadErr, out.Close())
}

func download(ctx context.Context, rawURL string, dst io.Writer, limit int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil || req.URL.Scheme != "https" || req.URL.Hostname() == "" || req.URL.User != nil {
		return errors.New("release download requires an HTTPS URL without credentials")
	}
	req.Header.Set("User-Agent", "zero/update")
	resp, err := releaseClient().Do(req)
	if err != nil {
		// Do not echo a signed CDN URL and its query string.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			return urlErr.Err
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed (HTTP %d)", resp.StatusCode)
	}
	if resp.ContentLength > limit {
		return fmt.Errorf("release download exceeds %d bytes", limit)
	}
	n, err := io.Copy(dst, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if n > limit {
		return fmt.Errorf("release download exceeds %d bytes", limit)
	}
	return nil
}
