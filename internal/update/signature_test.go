package update

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/release"
)

func testSigner(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	old := releasePublicKey
	releasePublicKey = base64.StdEncoding.EncodeToString(der)
	t.Cleanup(func() { releasePublicKey = old })
	return priv
}

func signedTestRelease(t *testing.T, path, checksum string) Result {
	t.Helper()
	name := filepath.Base(path)
	sig := ed25519.Sign(testSigner(t), []byte(checksum))
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/archive":
			http.ServeFile(w, r, path)
		case "/checksum":
			_, _ = io.WriteString(w, checksum)
		case "/signature":
			_, _ = w.Write(sig)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	old := httpClient
	httpClient = server.Client()
	t.Cleanup(func() { httpClient = old })
	asset, err := verifyReleaseAssets(Release{Assets: []Asset{
		{Name: name, BrowserDownloadURL: server.URL + "/archive"},
		{Name: name + ".sha256", BrowserDownloadURL: server.URL + "/checksum"},
		{Name: name + ".sha256.sig", BrowserDownloadURL: server.URL + "/signature"},
	}}, "0.2.0", Options{GOOS: "linux", GOARCH: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	return Result{LatestVersion: "0.2.0", ReleaseAsset: asset}
}

func TestSignedArchiveRejectsUntrustedMetadataBeforeArchiveDownload(t *testing.T) {
	const name = "zero-v0.2.0-linux-x64.tar.gz"
	for _, tc := range []struct{ name, want string }{
		{"wrong signer", "invalid release checksum signature"},
		{"tampered checksum", "invalid release checksum signature"},
		{"missing key", "no release verification key"},
		{"malformed key", "invalid base64"},
		{"oversized signature", "exceeds 64 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), name)
			result := signedTestRelease(t, path, strings.Repeat("0", 64)+"  "+name+"\n")
			switch tc.name {
			case "wrong signer":
				testSigner(t)
			case "tampered checksum":
				result.ReleaseAsset.ChecksumURL = result.ReleaseAsset.SignatureURL
			case "missing key":
				t.Setenv("ZERO_RELEASE_PUBLIC_KEY", releasePublicKey)
				releasePublicKey = ""
			case "malformed key":
				releasePublicKey = "not a public key"
			case "oversized signature":
				result.ReleaseAsset.SignatureURL = result.ReleaseAsset.ChecksumURL
			}
			err := downloadSignedArchive(context.Background(), result.ReleaseAsset, path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("archive download started before authentication")
			}
		})
	}
}

func TestReleaseDownloadBoundaries(t *testing.T) {
	old := httpClient
	t.Cleanup(func() { httpClient = old })
	t.Setenv(EnvUpdateToken, "fixture")
	for _, tc := range []struct {
		location   string
		size       int64
		body, want string
	}{
		{"http://cdn.example.test/object", 1, "a", "non-HTTPS"},
		{"https://user:pass@cdn.example.test/object", 1, "a", "credentials"},
		{"https://cdn.example.test/object", 4, "abcd", ""},
		{"https://cdn.example.test/object", 5, "abcde", "exceeds"},
		{"https://cdn.example.test/object", -1, "abcde", "exceeds"},
	} {
		httpClient = &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Authorization") != "" {
				t.Fatal("asset download carried authorization")
			}
			resp := &http.Response{Request: r, StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.body)), ContentLength: tc.size}
			if r.URL.Host == "api.github.com" {
				resp.StatusCode = http.StatusFound
				resp.Header.Set("Location", tc.location)
			} else if tc.want == "non-HTTPS" || tc.want == "credentials" {
				t.Fatal("followed unsafe redirect")
			}
			return resp, nil
		})}
		err := download(context.Background(), "https://api.github.com/file?token=fixture", io.Discard, 4)
		if (err == nil) != (tc.want == "") || err != nil && (!strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "fixture")) {
			t.Fatalf("expected %q, got %v", tc.want, err)
		}
	}
}

func TestStandaloneRejectsUnsignedRelease(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "zero")
	if err := os.WriteFile(target, []byte("original"), 0o700); err != nil {
		t.Fatal(err)
	}
	name := "zero-v0.2.0-linux-x64.tar.gz"
	path := filepath.Join(dir, name)
	writeTestTarGz(t, path, map[string]string{"zero": "fixture", "zero.exe": "fixture"})
	sum, err := release.SHA256File(path)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/checksum" {
			fmt.Fprintf(w, "%s  %s\n", sum, name)
			return
		}
		http.ServeFile(w, r, path)
	}))
	defer server.Close()
	result := Result{ReleaseAsset: AssetCheck{
		ArchiveName: name, ChecksumName: name + ".sha256", Verified: true,
		ArchiveURL: server.URL + "/archive", ChecksumURL: server.URL + "/checksum",
	}}
	_, err = applyStandaloneUpdate(context.Background(), result, target)
	if err == nil || !strings.Contains(err.Error(), "signature") {
		t.Errorf("unsigned archive with matching checksum: expected missing signature error, got %v", err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "original" {
		t.Fatal("unsigned update changed the installed binary")
	}
}

func TestDownloadFileRefusesInsecureURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("sent an insecure download request")
	}))
	defer server.Close()
	if err := downloadFile(context.Background(), server.URL, filepath.Join(t.TempDir(), "asset")); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("expected HTTPS requirement, got %v", err)
	}
}
