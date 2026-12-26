package skills

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Twigpine/zero/internal/fsutil"
)

func TestLoadSkillWithByteOrderMark(t *testing.T) {
	for name, tc := range map[string]struct{ text, wantName, wantDescription string }{
		"frontmatter":    {"---\r\nname: notes\r\ndescription: Checks the notes\r\n---\r\nBody", "notes", "Checks the notes"},
		"no frontmatter": {"Body", "folder", ""},
	} {
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "folder"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "folder", "SKILL.md"), []byte(fsutil.ByteOrderMark+tc.text), 0o600); err != nil {
			t.Fatal(err)
		}
		skills, err := Load(root)
		if err != nil || len(skills) != 1 {
			t.Fatalf("%s: Load = %+v, %v", name, skills, err)
		}
		if got := skills[0]; got.Name != tc.wantName || got.Description != tc.wantDescription || got.Content != "Body" {
			t.Errorf("%s: skill = %+v", name, got)
		}
	}
}
