package sandbox

import (
	"os"
	"path/filepath"
	"sync"
)

// SessionGrants holds what the user approved "for this session". An engine keeps
// its own set, which is enough where one engine serves the whole session. A
// surface that builds an engine per turn keeps one SessionGrants per session and
// hands it to each engine with WithSessionGrants. Nothing here is saved to disk.
type SessionGrants struct {
	tools           *memoryGrantSet
	profiles        *permissionProfileGrantSet
	commandPrefixes *commandPrefixGrantSet
	roots           *sessionRootSet
}

func NewSessionGrants() *SessionGrants {
	return &SessionGrants{
		tools:           newMemoryGrantSet(),
		profiles:        newPermissionProfileGrantSet(),
		commandPrefixes: newCommandPrefixGrantSet(),
		roots:           &sessionRootSet{},
	}
}

// WithSessionGrants returns an engine that reads and records session approvals in
// grants and shares everything else, its Scope included, with the receiver. The
// directories approved earlier in the session are added to that Scope. An approved
// path that a link has since redirected is not what the user approved and is
// dropped, from the Scope and from the policy alike. Holders of the receiver itself, such as MCP servers and hooks, do not get the approvals of
// earlier turns.
func (engine *Engine) WithSessionGrants(grants *SessionGrants) *Engine {
	if engine == nil || grants == nil {
		return engine
	}
	shared := *engine
	shared.sessionGrants = grants.tools
	shared.sessionProfiles = grants.profiles
	shared.commandPrefixes = grants.commandPrefixes
	shared.sessionRoots = grants.roots
	grants.profiles.dropMovedPaths()
	grants.roots.restore(shared.scope)
	return &shared
}

// sessionRootSet remembers the resolved directories that session approvals added
// to a Scope, so that they can be added to the Scope of a later turn.
type sessionRootSet struct {
	mu    sync.Mutex
	read  []string
	write []string
}

func (set *sessionRootSet) addRead(root string) {
	if set == nil {
		return
	}
	set.mu.Lock()
	defer set.mu.Unlock()
	set.read = dedupeStrings(append(set.read, root))
}

func (set *sessionRootSet) addWrite(root string) {
	if set == nil {
		return
	}
	set.mu.Lock()
	defer set.mu.Unlock()
	set.write = dedupeStrings(append(set.write, root))
}

// restore adds the remembered directories to scope, without those that a link has
// redirected. One that is gone for now is skipped by the Scope.
func (set *sessionRootSet) restore(scope *Scope) {
	if set == nil {
		return
	}
	set.mu.Lock()
	defer set.mu.Unlock()
	set.read = unmovedPaths(set.read)
	set.write = unmovedPaths(set.write)
	if scope == nil {
		return
	}
	for _, root := range set.read {
		_, _ = scope.AddRead(root)
	}
	for _, root := range set.write {
		_, _ = scope.Add(root)
	}
}

// dropMovedPaths removes the read and write paths that a link has redirected since
// they were approved. Denied paths stay.
func (set *permissionProfileGrantSet) dropMovedPaths() {
	if set == nil {
		return
	}
	set.mu.Lock()
	defer set.mu.Unlock()
	for id, profile := range set.profiles {
		if profile.FileSystem == nil {
			continue
		}
		fs := *profile.FileSystem
		fs.Read = unmovedPaths(fs.Read)
		fs.Write = unmovedPaths(fs.Write)
		profile.FileSystem = &fs
		set.profiles[id] = profile
	}
}

// withResolvedPaths names the approved read and write paths by the place they lead
// to now, so that a later look can tell whether they still lead there.
func withResolvedPaths(profile RequestPermissionProfile) RequestPermissionProfile {
	if profile.FileSystem == nil {
		return profile
	}
	fs := *profile.FileSystem
	resolve := func(paths []string) []string {
		out := make([]string, 0, len(paths))
		for _, path := range paths {
			if resolved, ok := resolveApprovedPath(path); ok {
				out = append(out, resolved)
			}
		}
		return out
	}
	fs.Read = resolve(fs.Read)
	fs.Write = resolve(fs.Write)
	profile.FileSystem = &fs
	return profile
}

func unmovedPaths(paths []string) []string {
	kept := make([]string, 0, len(paths))
	for _, path := range paths {
		if resolved, ok := resolveApprovedPath(path); ok && resolved == path {
			kept = append(kept, path)
		}
	}
	return kept
}

// resolveApprovedPath resolves the links of path. The approved file may not exist
// yet, so the part that is missing is kept below the nearest folder that exists. A
// link that leads nowhere has no known place and is refused.
func resolveApprovedPath(path string) (string, bool) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	missing := ""
	for {
		if _, err := os.Lstat(absolute); err == nil {
			resolved, err := resolveLinks(absolute)
			return filepath.Join(resolved, missing), err == nil
		} else if !os.IsNotExist(err) {
			return "", false
		}
		parent := filepath.Dir(absolute)
		if parent == absolute {
			return "", false
		}
		missing = filepath.Join(filepath.Base(absolute), missing)
		absolute = parent
	}
}
