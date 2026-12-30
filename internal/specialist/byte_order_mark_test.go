package specialist

import (
	"testing"

	"github.com/Twigpine/zero/internal/fsutil"
)

func TestParseMarkdownWithByteOrderMark(t *testing.T) {
	manifest, err := ParseMarkdown(fsutil.ByteOrderMark + "---\nname: helper\ndescription: Helps\ntools: [read_file]\n---\nPrompt\n")
	if err != nil || manifest.Metadata.Name != "helper" || manifest.SystemPrompt != "Prompt" {
		t.Fatalf("ParseMarkdown = %+v, %v", manifest, err)
	}
}
