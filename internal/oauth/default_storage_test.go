package oauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func fileStoreForTest(t *testing.T, path, storage string) *Store {
	t.Helper()
	store, err := NewStore(StoreOptions{FilePath: path, Env: map[string]string{"ZERO_OAUTH_STORAGE": storage}})
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestDefaultOAuthStorageEncryptsProviderAndMCP(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	t.Setenv("ZERO_OAUTH_TOKENS_PATH", path)
	t.Setenv("ZERO_OAUTH_STORAGE", "")
	s, err := NewStore(StoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	token := Token{AccessToken: "fixture-access", RefreshToken: "fixture-refresh"}
	for _, key := range []string{ProviderKey("demo"), KeyPrefixMCP + "demo"} {
		if err := s.Save(key, token); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if json.Valid(data) || bytes.Contains(data, []byte(token.AccessToken)) || bytes.Contains(data, []byte(token.RefreshToken)) {
		t.Fatal("default store exposed plaintext OAuth credentials")
	}
	strict := fileStoreForTest(t, path, "encrypted-file")
	for _, key := range []string{ProviderKey("demo"), KeyPrefixMCP + "demo"} {
		got, ok, err := strict.Load(key)
		if err != nil || !ok || got.AccessToken != token.AccessToken || got.RefreshToken != token.RefreshToken {
			t.Fatalf("encrypted round trip failed for %s: %v", key, err)
		}
	}
	if err := os.Remove(path + ".secret"); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(ProviderKey("other"), token); err == nil {
		t.Fatal("missing key must prevent overwriting ciphertext")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(data, after) {
		t.Fatal("unreadable ciphertext changed")
	}
}

func TestDefaultOAuthStorageMigratesPlaintextOnce(t *testing.T) {
	for _, first := range []string{"load", "status", "save", "delete"} {
		t.Run(first, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "tokens.json")
			legacy := fileStoreForTest(t, path, "file")
			key := ProviderKey("demo")
			if err := legacy.Save(key, Token{AccessToken: "legacy-access", RefreshToken: "legacy-refresh"}); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(path)
			if err != nil || !json.Valid(raw) {
				t.Fatal("explicit file opt-out must write JSON")
			}
			strict := fileStoreForTest(t, path, "encrypted-file")
			if _, _, err := strict.Load(key); err == nil {
				t.Fatal("explicit encrypted-file accepted plaintext")
			}
			store := fileStoreForTest(t, path, "")
			switch first {
			case "load":
				_, _, err = store.Load(key)
			case "status":
				_, err = store.Status("")
			case "save":
				err = store.Save(KeyPrefixMCP+"other", Token{AccessToken: "new"})
			case "delete":
				_, err = store.Delete(KeyPrefixMCP + "absent")
			}
			if err != nil {
				t.Fatal(err)
			}
			sealed, err := os.ReadFile(path)
			if err != nil || json.Valid(sealed) {
				t.Fatal("first access left legacy tokens in plaintext")
			}
			got, ok, err := strict.Load(key)
			if err != nil || !ok || got.RefreshToken != "legacy-refresh" || got.AccessToken != "legacy-access" {
				t.Fatalf("lost existing login: %v", err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := fileStoreForTest(t, path, "").Load(key); err == nil {
				t.Fatal("accepted plaintext substitution after migration")
			}
		})
	}
}

func TestDefaultOAuthStorageRetriesInterruptedMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	key := ProviderKey("demo")
	if err := fileStoreForTest(t, path, "file").Save(key, Token{AccessToken: "original"}); err != nil {
		t.Fatal(err)
	}
	oldSync := syncOAuthFileFn
	defer func() { syncOAuthFileFn = oldSync }()
	failure := errors.New("test sync failure")
	syncOAuthFileFn = func(*os.File) error { return failure }
	if _, _, err := fileStoreForTest(t, path, "").Load(key); !errors.Is(err, failure) {
		t.Fatalf("expected migration sync error, got %v", err)
	}
	syncOAuthFileFn = oldSync
	if data, err := os.ReadFile(path); err != nil || !json.Valid(data) {
		t.Fatal("failed migration damaged the original file")
	}
	if _, _, err := fileStoreForTest(t, path, "").Load(key); err != nil {
		t.Fatal(err)
	}
	got, ok, err := fileStoreForTest(t, path, "encrypted-file").Load(key)
	if err != nil || !ok || got.AccessToken != "original" {
		t.Fatal("retry did not seal the original login")
	}
}

func TestDefaultOAuthStorageConcurrentMigrationAndSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	if err := fileStoreForTest(t, path, "file").Save(ProviderKey("old"), Token{AccessToken: "existing"}); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, key := range []string{"", "provider:new", "mcp:demo"} {
		s := fileStoreForTest(t, path, "")
		wg.Go(func() {
			<-start
			if key == "" {
				if _, err := s.Status(""); err != nil {
					t.Error(err)
				}
			} else if err := s.Save(key, Token{AccessToken: "new"}); err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	status, err := fileStoreForTest(t, path, "encrypted-file").Status("")
	if err != nil || len(status) != 3 {
		t.Fatalf("expected three encrypted logins, got %d: %v", len(status), err)
	}
}

func TestDefaultOAuthStoragePublishedMigrationClosesRetry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	key := ProviderKey("demo")
	if err := fileStoreForTest(t, path, "file").Save(key, Token{AccessToken: "original"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	oldSync := syncOAuthDirFn
	defer func() { syncOAuthDirFn = oldSync }()
	failure := errors.New("test directory sync failure")
	syncOAuthDirFn = func(string) error { return failure }
	if _, _, err := fileStoreForTest(t, path, "").Load(key); !errors.Is(err, failure) {
		t.Fatalf("expected migration directory sync error, got %v", err)
	}
	syncOAuthDirFn = oldSync
	if _, ok, err := fileStoreForTest(t, path, "encrypted-file").Load(key); err != nil || !ok {
		t.Fatalf("expected published ciphertext: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fileStoreForTest(t, path, "").Load(key); err == nil {
		t.Fatal("accepted plaintext after publishing ciphertext")
	}
}
