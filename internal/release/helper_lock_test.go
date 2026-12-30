package release

import (
	"encoding/json"
	"os"
	"testing"
)

// npm ci works from the lockfile alone only while every peer dependency in it
// is met. An override nested under one package does not reach the peers of its
// neighbors: npm then asks the registry again, and the release build fails when
// the registry is slow. Such an override belongs at the top level.
func TestOverridesCoverPeerDependencies(t *testing.T) {
	var manifest struct {
		Overrides map[string]json.RawMessage `json:"overrides"`
	}
	var lock struct {
		Packages map[string]struct {
			PeerDependencies map[string]string `json:"peerDependencies"`
		} `json:"packages"`
	}
	for file, into := range map[string]any{"package.json": &manifest, "package-lock.json": &lock} {
		data, err := os.ReadFile("../../" + file)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, into); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
	}
	if len(manifest.Overrides) == 0 || len(lock.Packages) == 0 {
		t.Fatal("no overrides or no locked packages were read")
	}
	for parent, raw := range manifest.Overrides {
		var nested map[string]json.RawMessage
		if json.Unmarshal(raw, &nested) != nil {
			continue // a version: already at the top level
		}
		for name := range nested {
			if _, ok := manifest.Overrides[name]; ok {
				continue
			}
			for path, locked := range lock.Packages {
				if want, ok := locked.PeerDependencies[name]; ok {
					t.Errorf("%s needs %s %s as a peer, but it is overridden only under %s", path, name, want, parent)
				}
			}
		}
	}
}
