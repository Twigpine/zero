// Package skills discovers reusable instruction "skills" stored on disk as
// */SKILL.md files. Each skill is a directory containing a SKILL.md whose
// optional YAML-ish frontmatter carries a name/description and whose markdown
// body is the skill content the model can pull in on demand (PRD F15).
//
// The loader is deliberately dependency-free: frontmatter is hand-parsed (no
// YAML library) and malformed files are skipped rather than failing the whole
// load, so a single bad skill never hides the good ones.
package skills

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Twigpine/zero/internal/fsutil"
)

// Skill is a single discovered skill. Name and Description come from the
// SKILL.md frontmatter (Name falls back to the directory name); Content is the
// markdown body; Path is the absolute path to the SKILL.md file.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Content     string `json:"content,omitempty"`
	Path        string `json:"path"`
}

const skillFileName = "SKILL.md"

// errNotDirectory is returned when a skills root path exists but is not a
// directory. On Windows, os.ReadDir reports that case as ErrNotExist
// (ENOTDIR aliases ERROR_PATH_NOT_FOUND), so load reclassifies it explicitly.
var errNotDirectory = errors.New("not a directory")

// DefaultDir resolves the skills directory, mirroring sessions.DefaultRoot. An
// explicit ZERO_SKILLS_DIR override wins; otherwise it is
// $XDG_DATA_HOME/zero/skills or ~/.local/share/zero/skills. The directory is
// NOT created — a missing directory simply yields no skills.
//
// DefaultDir is the primary write root for install/remove/lock. Runtime discovery
// also considers AgentsDir and plugin skill roots via LoadFromRoots.
func DefaultDir(env map[string]string) string {
	if override := strings.TrimSpace(envValue(env, "ZERO_SKILLS_DIR")); override != "" {
		return override
	}
	dataHome := strings.TrimSpace(envValue(env, "XDG_DATA_HOME"))
	home := strings.TrimSpace(envValue(env, "HOME"))
	if home == "" {
		if userHome, err := os.UserHomeDir(); err == nil {
			home = userHome
		}
	}
	base := dataHome
	if base == "" {
		if home == "" {
			// No XDG_DATA_HOME and no resolvable home: returning a relative path
			// here (".local/share/zero/skills") would bind skills to the process
			// CWD, so signal "no skills dir" and let the caller handle it.
			return ""
		}
		base = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(base, "zero", "skills")
}

// AgentsDir returns ~/.agents/skills when that path exists and is a directory.
// It is a shared, read-only multi-agent skills root (Zero, Hermes, Claude Code,
// etc.) and is never the target of install/remove/lock. Missing, non-directory,
// or unresolvable home yields "" with no error and no directory creation.
//
// Home resolution matches other packages: HOME, then USERPROFILE, then
// os.UserHomeDir(). ZERO_SKILLS_DIR is intentionally ignored — agents is a
// pure convention path, not a Zero-specific override.
func AgentsDir(env map[string]string) string {
	home := strings.TrimSpace(firstNonEmpty(
		envValue(env, "HOME"),
		envValue(env, "USERPROFILE"),
	))
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(userHome) == "" {
			return ""
		}
		home = userHome
	}
	dir := filepath.Join(home, ".agents", "skills")
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return ""
	}
	return dir
}

// collectRoots assembles ordered non-empty skill roots. primary is typically
// DefaultDir (or an injected test dir); agents is typically AgentsDir's result.
func collectRoots(primary string, agents string, pluginRoots []string) []string {
	roots := make([]string, 0, 2+len(pluginRoots))
	if primary = strings.TrimSpace(primary); primary != "" {
		roots = append(roots, primary)
	}
	if agents = strings.TrimSpace(agents); agents != "" {
		roots = append(roots, agents)
	}
	for _, root := range pluginRoots {
		if root = strings.TrimSpace(root); root != "" {
			roots = append(roots, root)
		}
	}
	return roots
}

// GlobalRoots returns discovery roots for management CLI list/info: an explicit
// primary write/root dir (usually skillsDir / DefaultDir) plus AgentsDir when
// present. Plugin roots are excluded from management UX.
func GlobalRoots(primary string) []string {
	return collectRoots(primary, AgentsDir(nil), nil)
}

// DuplicateName records two skills that resolved to the same frontmatter name.
// Winner is the SKILL.md path of the skill that was kept (the one in the
// lexicographically-first directory); Loser is the path that was dropped.
type DuplicateName struct {
	Name   string
	Winner string
	Loser  string
}

// Load scans dir for */SKILL.md files and returns the parsed skills sorted by
// name. A missing directory yields an empty slice with no error; individual
// malformed skill files are skipped rather than failing the whole load.
//
// When two skills declare the SAME frontmatter name, resolution is made
// DETERMINISTIC by a documented rule: the skill in the lexicographically-first
// directory name wins (os.ReadDir returns entries sorted by filename, so the
// first one encountered is kept and later same-name duplicates are dropped).
// This guarantees Load always resolves a duplicated name to the same winner
// regardless of sort stability. LoadFromRoots reports the dropped collisions
// so callers can warn about any such shadowing.
//
// NOTE: Load scans one root. Runtime discovery uses LoadFromRoots (primary
// DefaultDir, optional ~/.agents/skills, then plugin skill roots). Prefer
// that multi-root helper for agent/CLI discovery; keep Load for single-dir
// install/write call sites.
func Load(dir string) ([]Skill, error) {
	skills, _, err := load(dir)
	return skills, err
}

// LoadFromRoots loads and merges skills from the provided directories (earlier
// entries win on name clashes). Empty roots are skipped. Missing directories are
// treated as empty (same as Load). Intra-root and cross-root collisions are
// reported as DuplicateName.
//
// The first non-empty root is the required primary: non-missing load failures
// (permission, I/O, not a directory, etc.) are returned so callers do not
// confuse a broken primary skills dir with "no skills". Later optional roots
// (e.g. ~/.agents/skills, plugin roots) fail open so one bad optional directory
// does not hide the rest.
func LoadFromRoots(dirs []string) ([]Skill, []DuplicateName, error) {
	merged := make([]Skill, 0)
	duplicates := []DuplicateName{}
	byName := map[string]int{}
	primary := true

	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		loaded, rootDups, err := load(dir)
		if err != nil {
			if primary {
				// Required primary root: surface real I/O failures instead of
				// collapsing to an empty skill list.
				return nil, nil, err
			}
			// Optional roots fail open: one bad directory must not hide the rest.
			continue
		}
		primary = false
		duplicates = append(duplicates, rootDups...)
		for _, skill := range loaded {
			if winnerIdx, clash := byName[skill.Name]; clash {
				duplicates = append(duplicates, DuplicateName{
					Name:   skill.Name,
					Winner: merged[winnerIdx].Path,
					Loser:  skill.Path,
				})
				continue
			}
			byName[skill.Name] = len(merged)
			merged = append(merged, skill)
		}
	}

	sort.Slice(merged, func(left int, right int) bool {
		return merged[left].Name < merged[right].Name
	})
	return merged, duplicates, nil
}

// ListFromRoots is like LoadFromRoots but strips Content (like List).
func ListFromRoots(dirs []string) ([]Skill, []DuplicateName, error) {
	loaded, dups, err := LoadFromRoots(dirs)
	if err != nil {
		return nil, dups, err
	}
	listed := make([]Skill, 0, len(loaded))
	for _, skill := range loaded {
		skill.Content = ""
		listed = append(listed, skill)
	}
	return listed, dups, nil
}

// confineSkillPath resolves manifestPath through symlinks and returns the real
// path only if it stays within rootReal (the already-symlink-resolved skills
// root). This stops a symlinked SKILL.md — or a symlinked skill directory — from
// making the permission-allow skill tool read files outside the skills root.
// ok=false also covers a missing path or one that is a directory.
func confineSkillPath(rootReal string, manifestPath string) (string, bool) {
	real, err := filepath.EvalSymlinks(manifestPath)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(rootReal, real)
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	// Only read regular files. A non-regular in-root target (directory, FIFO,
	// device, socket) named SKILL.md would otherwise make os.ReadFile block
	// indefinitely — skill is a permission-allow tool over a user-controlled dir.
	info, err := os.Lstat(real)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return real, true
}

// load is the shared scanner behind Load and LoadFromRoots: it parses every
// SKILL.md, deduplicates by frontmatter name (first directory wins) and reports
// the dropped collisions.
func load(dir string) ([]Skill, []DuplicateName, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return []Skill{}, nil, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// Windows maps ENOTDIR to ERROR_PATH_NOT_FOUND, which is also
			// ErrNotExist. A primary skills path that exists but is not a
			// directory must still surface as a load error, not "no skills".
			if info, statErr := os.Stat(dir); statErr == nil && !info.IsDir() {
				return nil, nil, &os.PathError{
					Op:   "readdir",
					Path: dir,
					Err:  errNotDirectory,
				}
			}
			return []Skill{}, nil, nil
		}
		return nil, nil, err
	}

	// Resolve the skills root through symlinks so each SKILL.md can be confined to
	// it. skill is a permission-allow read-only core/MCP tool, so the loader must
	// never follow a symlinked SKILL.md (or skill dir) out of the root and become
	// an arbitrary-file reader. Fall back to an absolute dir if EvalSymlinks fails
	// so confinement still has a stable root.
	rootReal, rootErr := filepath.EvalSymlinks(dir)
	if rootErr != nil {
		if abs, absErr := filepath.Abs(dir); absErr == nil {
			rootReal = abs
		} else {
			rootReal = dir
		}
	}

	skills := make([]Skill, 0, len(entries))
	// byName maps a frontmatter name to the index of the winning skill in skills,
	// so a later same-name duplicate can be recognized and dropped deterministically.
	byName := make(map[string]int, len(entries))
	duplicates := []DuplicateName{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		manifestPath := filepath.Join(dir, entry.Name(), skillFileName)
		realPath, ok := confineSkillPath(rootReal, manifestPath)
		if !ok {
			// Missing/unreadable SKILL.md, a directory, or a symlink escaping the
			// skills root: skip it rather than read a file outside the root. One bad
			// or hostile skill must not hide the rest or leak external files.
			continue
		}
		data, err := os.ReadFile(realPath)
		if err != nil {
			continue
		}
		absPath := manifestPath
		if resolved, absErr := filepath.Abs(manifestPath); absErr == nil {
			absPath = resolved
		}
		skill := parseSkill(entry.Name(), absPath, string(data))
		if winnerIdx, clash := byName[skill.Name]; clash {
			// os.ReadDir yields entries sorted by directory name, so the skill already
			// recorded came from the lexicographically-first directory and wins; this
			// later one is dropped (but reported as a duplicate).
			duplicates = append(duplicates, DuplicateName{
				Name:   skill.Name,
				Winner: skills[winnerIdx].Path,
				Loser:  skill.Path,
			})
			continue
		}
		byName[skill.Name] = len(skills)
		skills = append(skills, skill)
	}

	// Names are unique after dedup, so this sort is fully deterministic.
	sort.Slice(skills, func(left int, right int) bool {
		return skills[left].Name < skills[right].Name
	})
	return skills, duplicates, nil
}

// parseSkill splits optional `---`-delimited frontmatter from the markdown body.
// Frontmatter is a simple parser for `name:`/`description:` keys (no YAML
// dependency). Without frontmatter, Name defaults to the directory name and
// Description is empty.
func parseSkill(dirName string, path string, raw string) Skill {
	raw = strings.TrimPrefix(raw, fsutil.ByteOrderMark)
	body := raw
	name := dirName
	description := ""

	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	if frontmatter, remainder, ok := splitFrontmatter(normalized); ok {
		body = remainder
		if parsedName := FrontmatterValue(frontmatter, "name"); parsedName != "" {
			name = parsedName
		}
		description = FrontmatterValue(frontmatter, "description")
	}

	return Skill{
		Name:        name,
		Description: description,
		Content:     strings.TrimSpace(body),
		Path:        path,
	}
}

// splitFrontmatter detects a leading `---` line, captures lines up to the
// closing `---`, and returns the frontmatter block plus the remaining body. It
// reports ok=false when there is no opening delimiter or no closing delimiter
// (in which case the whole input is treated as body).
func splitFrontmatter(normalized string) (string, string, bool) {
	if !strings.HasPrefix(normalized, "---\n") && normalized != "---" {
		return "", "", false
	}
	lines := strings.Split(normalized, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return "", "", false
	}
	for index := 1; index < len(lines); index++ {
		if strings.TrimSpace(lines[index]) == "---" {
			frontmatter := strings.Join(lines[1:index], "\n")
			body := strings.Join(lines[index+1:], "\n")
			return frontmatter, body, true
		}
	}
	// No closing delimiter — not valid frontmatter; treat the whole file as body.
	return "", "", false
}

// FrontmatterValue reads the text of a top-level key from a frontmatter block as
// one line. Matching is case-insensitive on the key; the first occurrence wins.
// A value may continue on the more indented lines below its key, either as plain
// or quoted text or after a YAML block marker such as `>-` or `|`.
func FrontmatterValue(frontmatter string, key string) string {
	prefix := strings.ToLower(key) + ":"
	lines := strings.Split(frontmatter, "\n")
	top := -1
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if top < 0 {
			top = indentation(line)
		}
		// A more indented line belongs to the key above it.
		if indentation(line) > top || !strings.HasPrefix(strings.ToLower(trimmed), prefix) {
			continue
		}
		value := strings.TrimSpace(trimmed[len(prefix):])
		block := isBlockMarker(value)
		var words []string
		var quote byte // the one that is still open
		if !block && value != "" && !strings.HasPrefix(value, "#") {
			// Text on the line of the key stays as it is written.
			words = append(words, value)
			quote = openQuote(value, 0)
		}
		for _, next := range lines[index+1:] {
			if strings.TrimSpace(next) != "" && indentation(next) <= top {
				break
			}
			next = strings.TrimSpace(next)
			if !block && quote == 0 && strings.HasPrefix(next, "#") {
				continue // a comment; in a block or in quotes it is text
			}
			if !block && (quote != 0 || len(words) == 0) {
				quote = openQuote(next, quote)
			}
			if next != "" {
				words = append(words, next)
			}
		}
		if block || len(words) > 0 {
			value = strings.Join(words, " ")
		}
		if block {
			// Quotes in a block are part of the text.
			return value
		}
		return unquote(value)
	}
	return ""
}

// openQuote returns the quote that is still open after text, or 0. open is the one
// that was open before it; without one, text is the start of a value.
func openQuote(text string, open byte) byte {
	if open == 0 {
		if text == "" || text[0] != '"' && text[0] != '\'' {
			return 0
		}
		open, text = text[0], text[1:]
	}
	for index := 0; index < len(text); index++ {
		switch {
		case open == '"' && text[index] == '\\':
			index++ // the next character is escaped
		case text[index] != open:
		case open == '\'' && index+1 < len(text) && text[index+1] == open:
			index++ // two are one that belongs to the text
		default:
			return 0
		}
	}
	return open
}

var (
	doubleQuoted = strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\n`, " ")
	singleQuoted = strings.NewReplacer("''", "'")
)

func unquote(value string) string {
	if len(value) > 1 && value[0] == value[len(value)-1] {
		switch inner := value[1 : len(value)-1]; value[0] {
		case '"':
			return strings.TrimSpace(doubleQuoted.Replace(inner))
		case '\'':
			return singleQuoted.Replace(inner)
		}
	}
	if value != "" && value[0] != '"' && value[0] != '\'' {
		return value // quotes inside plain text are part of it
	}
	return strings.Trim(value, `"'`)
}

func indentation(line string) int {
	return len(line) - len(strings.TrimLeft(line, " \t"))
}

// isBlockMarker reports whether value is the header of a YAML block scalar: `>`
// or `|`, then optional indentation and chomping indicators and a comment.
func isBlockMarker(value string) bool {
	words := strings.Fields(value)
	if len(words) == 0 || len(words) > 1 && words[1][0] != '#' {
		return false
	}
	marker := words[0]
	return strings.ContainsRune(">|", rune(marker[0])) &&
		strings.Trim(marker[1:], "+-123456789") == ""
}

func envValue(env map[string]string, key string) string {
	if env != nil {
		return env[key]
	}
	return os.Getenv(key)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
