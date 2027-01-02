package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

var errLeadsElsewhere = errors.New("it now leads to another place")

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
// dropped, from the Scope and from the policy alike. Holders of the receiver itself,
// such as MCP servers and hooks, do not get the approvals of earlier turns.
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

func (set *sessionRootSet) add(read []string, write []string) {
	if set == nil {
		return
	}
	set.mu.Lock()
	defer set.mu.Unlock()
	set.read = dedupeStrings(append(set.read, read...))
	set.write = dedupeStrings(append(set.write, write...))
}

// restore adds the remembered directories to scope, without those that a link has
// redirected. One that is gone for now is skipped. The Scope gets the path that was
// checked and does not resolve it again.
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
		if resolved, err := normalizeScopeRoot(root); err == nil && resolved == root {
			scope.addReadRoot(root)
		}
	}
	for _, root := range set.write {
		if resolved, err := normalizeScopeRoot(root); err == nil && resolved == root {
			scope.addRoot(root)
		}
	}
}

// grantSessionPermissions records a checked grant. The Scope, the remembered roots
// and the policy get the same places.
func (engine *Engine) grantSessionPermissions(grant PreparedGrant) {
	if engine.scope != nil {
		for _, root := range grant.read {
			engine.scope.addReadRoot(root)
		}
		for _, root := range grant.write {
			engine.scope.addRoot(root)
		}
		engine.sessionRoots.add(grant.read, grant.write)
	}
	engine.sessionProfiles.add(grant.profile)
}

// PreparedGrant is a permission profile whose paths, and the directories to open for
// them, are settled. Made before the user is asked, it still means the same places
// when they answer.
type PreparedGrant struct {
	profile     RequestPermissionProfile
	read, write []string
}

// PrepareGrant resolves the paths of profile once. The directory to open is the
// resolved path itself when it is a directory, else the one it is in.
func PrepareGrant(profile RequestPermissionProfile) (PreparedGrant, error) {
	resolved, err := withResolvedPaths(profile)
	if err != nil {
		return PreparedGrant{}, err
	}
	grant := PreparedGrant{profile: resolved}
	if fs := resolved.FileSystem; fs != nil {
		if grant.read, err = rootsOfResolved(fs.Read); err != nil {
			return PreparedGrant{}, fmt.Errorf("grant read permission %w", err)
		}
		if grant.write, err = rootsOfResolved(fs.Write); err != nil {
			return PreparedGrant{}, fmt.Errorf("grant write permission %w", err)
		}
	}
	return grant, nil
}

func rootsOfResolved(paths []string) ([]string, error) {
	roots := make([]string, 0, len(paths))
	for _, path := range paths {
		root := permissionRoot(path)
		if normalized, err := normalizeScopeRoot(root); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		} else if normalized != root {
			return nil, fmt.Errorf("%s: %w", path, errLeadsElsewhere)
		}
		roots = append(roots, root)
	}
	return dedupeStrings(roots), nil
}

// PrepareGrantRoots is PrepareGrant for a profile from RequestPermissionGrantProfile.
// Its paths already are the directories to open, so none is looked up again.
func PrepareGrantRoots(profile RequestPermissionProfile) PreparedGrant {
	grant := PreparedGrant{profile: profile}
	if fs := profile.FileSystem; fs != nil {
		grant.read, grant.write = fs.Read, fs.Write
	}
	return grant
}

// Profile returns the permissions with their settled paths, for the question.
func (grant PreparedGrant) Profile() RequestPermissionProfile {
	return grant.profile
}

// Opened is Profile with the directories that are opened in place of the paths.
func (grant PreparedGrant) Opened() RequestPermissionProfile {
	profile := grant.profile
	if profile.FileSystem != nil {
		fs := *profile.FileSystem
		fs.Read, fs.Write = grant.read, grant.write
		profile.FileSystem = &fs
	}
	return profile
}

func (grant PreparedGrant) check() error {
	if fs := grant.profile.FileSystem; fs != nil {
		for _, path := range append(append([]string{}, fs.Read...), fs.Write...) {
			if resolved, ok := resolveApprovedPath(path); !ok || resolved != path {
				return fmt.Errorf("%s: %w", path, errLeadsElsewhere)
			}
		}
	}
	for _, root := range append(append([]string{}, grant.read...), grant.write...) {
		resolved, err := normalizeScopeRoot(root)
		if err != nil {
			return fmt.Errorf("%s: %w", root, err)
		}
		if resolved != root {
			return fmt.Errorf("%s: %w", root, errLeadsElsewhere)
		}
	}
	return nil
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
func withResolvedPaths(profile RequestPermissionProfile) (RequestPermissionProfile, error) {
	if profile.FileSystem == nil {
		return profile, nil
	}
	fs := *profile.FileSystem
	for _, list := range []*[]string{&fs.Read, &fs.Write} {
		resolved := make([]string, 0, len(*list))
		for _, path := range *list {
			place, ok := resolveApprovedPath(path)
			if !ok {
				return RequestPermissionProfile{}, fmt.Errorf("cannot tell where %s leads", path)
			}
			resolved = append(resolved, place)
		}
		*list = resolved
	}
	profile.FileSystem = &fs
	return profile, nil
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
