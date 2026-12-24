package modelregistry

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// serveModelsDev points the download at a server and the cache at cachePath.
func serveModelsDev(t *testing.T, cachePath string, handler http.HandlerFunc) *atomic.Int32 {
	t.Helper()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	t.Setenv("ZERO_MODELS_CACHE_PATH", cachePath)
	t.Setenv("ZERO_MODELS_URL", server.URL)
	t.Setenv("ZERO_DISABLE_MODELS_FETCH", "")
	return &requests
}

func writeAged(t *testing.T, path string, content string, age time.Duration) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	modified := time.Now().Add(-age)
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
}

func TestModelsDevListDownloadsOnlyWithoutAUsableCache(t *testing.T) {
	const saved = sampleModelsDev + "\n"
	const day = 24 * time.Hour
	for _, tt := range []struct {
		name     string
		age      time.Duration // of the saved list, 0 for none
		offline  bool
		disabled bool
		want     string // empty for an error
		requests int32
	}{
		{name: "a list of today", age: time.Hour, want: saved},
		{name: "a list the background refresh is about to replace", age: 3 * day, want: saved},
		{name: "an old list", age: 8 * day, want: sampleModelsDev, requests: 1},
		{name: "an old list and no network", age: 8 * day, offline: true, want: saved, requests: 1},
		{name: "no list", want: sampleModelsDev, requests: 1},
		{name: "no list and no network", offline: true, requests: 1},
		{name: "turned off", age: time.Hour, disabled: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cachePath := filepath.Join(t.TempDir(), "modelsdev.json")
			requests := serveModelsDev(t, cachePath, func(w http.ResponseWriter, r *http.Request) {
				if tt.offline {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				_, _ = w.Write([]byte(sampleModelsDev))
			})
			if tt.age > 0 {
				writeAged(t, cachePath, saved, tt.age)
			}
			if tt.disabled {
				t.Setenv("ZERO_DISABLE_MODELS_FETCH", "1")
			}

			data, err := ModelsDevList(t.Context())
			if string(data) != tt.want || (err != nil) != (tt.want == "") {
				t.Fatalf("got %d bytes and error %v, want %d bytes", len(data), err, len(tt.want))
			}
			if got := requests.Load(); got != tt.requests {
				t.Fatalf("%d requests, want %d", got, tt.requests)
			}
		})
	}
}

// A run starts the background refresh and may need the list itself while that
// download is still going.
func TestModelsDevListSharesADownloadInProgress(t *testing.T) {
	started, finish := make(chan struct{}, 10), make(chan struct{})
	requests := serveModelsDev(t, filepath.Join(t.TempDir(), "modelsdev.json"), func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-finish:
			_, _ = w.Write([]byte(sampleModelsDev))
		case <-r.Context().Done():
		}
	})
	refreshed := make(chan error, 1)
	go func() { refreshed <- RefreshModelsDevCache(context.Background()) }()
	<-started

	// The caller gives up waiting at its own deadline.
	impatient, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := ModelsDevList(impatient); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error %v, want the deadline of the caller", err)
	}
	close(finish)
	if err := <-refreshed; err != nil {
		t.Fatal(err)
	}
	if data, err := ModelsDevList(t.Context()); err != nil || string(data) != sampleModelsDev {
		t.Fatalf("got %d bytes and error %v, want the downloaded list", len(data), err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("the list was requested %d times, want once", got)
	}
}

// Without a place to save the list, as in a read-only container, the process
// still gets it and does not download it for every caller.
func TestModelsDevListKeepsAListItCannotSave(t *testing.T) {
	notAFolder := filepath.Join(t.TempDir(), "file")
	writeAged(t, notAFolder, "", 0)
	requests := serveModelsDev(t, filepath.Join(notAFolder, "modelsdev.json"), func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(sampleModelsDev))
	})
	if err := RefreshModelsDevCache(t.Context()); err == nil {
		t.Fatal("the list was saved below a file")
	}
	for range 2 {
		if data, err := ModelsDevList(t.Context()); err != nil || string(data) != sampleModelsDev {
			t.Fatalf("got %d bytes and error %v, want the downloaded list", len(data), err)
		}
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("the list was requested %d times, want once", got)
	}
}

// A process can run for weeks, so a list that is only in memory gets old too.
func TestModelsDevListReplacesAnOldListItCouldNotSave(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "cache")
	writeAged(t, folder, "", 0) // a file where the folder should be
	cachePath := filepath.Join(folder, "modelsdev.json")
	const newer = sampleModelsDev + "\n"
	answer := sampleModelsDev
	requests := serveModelsDev(t, cachePath, func(w http.ResponseWriter, r *http.Request) {
		if answer == "" {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(answer))
	})
	list := func(step string, want string, wantRequests int32) {
		t.Helper()
		if data, err := ModelsDevList(t.Context()); err != nil || string(data) != want {
			t.Errorf("%s: got %d bytes and error %v, want %d bytes", step, len(data), err, len(want))
		}
		if got := requests.Load(); got != wantRequests {
			t.Errorf("%s: %d requests so far, want %d", step, got, wantRequests)
		}
	}
	list("first use", sampleModelsDev, 1)

	kept := modelsDevUnsaved[cachePath]
	kept.downloaded = kept.downloaded.Add(-8 * 24 * time.Hour)
	modelsDevUnsaved[cachePath] = kept
	answer = ""
	list("a week later without a network", sampleModelsDev, 2)

	answer = newer
	if err := os.Remove(folder); err != nil {
		t.Fatal(err)
	}
	list("a week later", newer, 3)
	if data, err := os.ReadFile(cachePath); err != nil || string(data) != newer {
		t.Errorf("%d bytes on disk and error %v, want the new list", len(data), err)
	}
	if _, still := modelsDevUnsaved[cachePath]; still {
		t.Error("the old list is still in memory after the new one was saved")
	}
}

func TestSavingTheListRemovesOldLeftovers(t *testing.T) {
	for _, override := range []bool{false, true} {
		t.Run("chosen folder "+strconv.FormatBool(override), func(t *testing.T) {
			root := t.TempDir()
			for _, name := range []string{"HOME", "LOCALAPPDATA", "XDG_CACHE_HOME"} {
				t.Setenv(name, root)
			}
			t.Setenv("ZERO_MODELS_CACHE_PATH", "")
			cachePath, err := modelsDevCachePath()
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Dir(cachePath)
			const day = 24 * time.Hour
			folder, old := filepath.Join(dir, "modelsdev-55.json"), time.Now().Add(-2*day)
			if err := errors.Join(os.MkdirAll(folder, 0o755), os.Chtimes(folder, old, old)); err != nil {
				t.Fatal(err)
			}
			writeAged(t, filepath.Join(dir, "modelsdev-110806486.json"), "{", 2*day)
			kept := []string{"modelsdev-55.json"}
			for name, age := range map[string]time.Duration{
				"modelsdev-3141592653.json": time.Hour, // another process may still write it
				"modelsdev-.json":           2 * day,
				"modelsdev-12a.json":        2 * day,
				"modelsdev-12.json.bak":     2 * day,
				"my-modelsdev-12.json":      2 * day,
				"models-12.json":            2 * day,
			} {
				writeAged(t, filepath.Join(dir, name), "{", age)
				kept = append(kept, name)
			}
			if override {
				kept = append(kept, "modelsdev-110806486.json")
			} else {
				cachePath = ""
			}
			serveModelsDev(t, cachePath, func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(sampleModelsDev))
			})

			if err := RefreshModelsDevCache(t.Context()); err != nil {
				t.Fatal(err)
			}
			for _, name := range append(kept, "modelsdev.json") {
				if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
					t.Errorf("%s has to stay: %v", name, err)
				}
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != len(kept)+1 {
				t.Errorf("%d entries in the cache folder and error %v, want %d", len(entries), err, len(kept)+1)
			}
		})
	}
}
