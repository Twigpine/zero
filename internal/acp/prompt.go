package acp

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Twigpine/zero/internal/redaction"
)

// maxEmbeddedBytes bounds the text of all embedded resources of one message. It is
// half of what one file read may return, because a message is sent again with every
// later one.
const maxEmbeddedBytes = 64 * 1024

// lineFragment matches the part of a file URI that names lines, such as #L10,
// #L10-L20 or #L10:20.
var lineFragment = regexp.MustCompile(`^L(\d+)(?:[-:]L?(\d+))?$`)

// promptText turns the blocks of a message into the text the model reads. The
// session stores the same text, so a restored conversation says what the model saw.
//
// A mentioned resource is named where the user mentioned it. It is not opened: the
// model reads a file with its tools, under the usual permission rules. Text that the
// editor embedded comes after the message.
func promptText(blocks []ContentBlock, folder string) string {
	var message, embedded strings.Builder
	room := maxEmbeddedBytes
	afterMention := false
	mention := func(text string) {
		if last, _ := utf8.DecodeLastRuneInString(message.String()); message.Len() > 0 && !unicode.IsSpace(last) {
			message.WriteByte(' ')
		}
		message.WriteString(text)
		afterMention = true
	}
	for _, block := range blocks {
		switch block.Type {
		case "text":
			if first, _ := utf8.DecodeRuneInString(block.Text); afterMention && (unicode.IsLetter(first) || unicode.IsDigit(first)) {
				message.WriteByte(' ')
			}
			message.WriteString(block.Text)
			afterMention = afterMention && block.Text == ""
		case "resource_link":
			mention(resourceName(block.URI, block.Name, folder))
		case "resource":
			var resource struct {
				URI  string  `json:"uri"`
				Text *string `json:"text"`
			}
			_ = json.Unmarshal(block.Resource, &resource)
			name := resourceName(resource.URI, "", folder)
			mention(name)
			if resource.Text == nil {
				message.WriteString(" (binary content, not shown)")
				continue
			}
			// Secrets are blanked as in a file that a tool reads, and before the text is
			// cut, because half a secret is not recognized as one.
			text := redaction.RedactString(*resource.Text, redaction.Options{})
			embedded.WriteString(embeddedText(name, text, room))
			room -= min(room, len(text))
		}
	}
	return message.String() + embedded.String()
}

// embeddedText shows at most room bytes of the text of a resource. The text can hold
// anything, so the fence around it is longer than any it contains.
func embeddedText(name, text string, room int) string {
	size := ""
	if len(text) > room {
		for room > 0 && !utf8.RuneStart(text[room]) {
			room--
		}
		size = fmt.Sprintf(", only the first %d of %d bytes", room, len(text))
		text = text[:room]
	}
	fence := "```"
	for strings.Contains(text, fence) {
		fence += fence
	}
	return "\n\nContent of " + name + " as sent by the editor" + size + ":\n" + fence + "\n" + strings.TrimSuffix(text, "\n") + "\n" + fence + "\n"
}

// resourceName names a resource in one line, for example
// [file "internal/acp/agent.go", lines 10-20] or [link "https://example.com/", "a page"].
// The values come from the editor and can be the name of any file, so each one is
// quoted: a line break or a quotation mark in it cannot look like the rest of the prompt.
func resourceName(uri, name, folder string) string {
	kind, target, details := "link", uri, ""
	if parsed, err := url.Parse(uri); err == nil {
		if path, ok := filePath(parsed, runtime.GOOS == "windows"); ok {
			kind, target = "file", path
			if strings.HasSuffix(path, "/") {
				kind = "folder"
			}
			if relative, err := filepath.Rel(folder, path); err == nil && filepath.IsLocal(relative) {
				target = filepath.ToSlash(relative)
			}
			details = uriDetails(parsed)
		}
	}
	if name != "" && !strings.HasSuffix(target, name) {
		details += ", " + strconv.Quote(name)
	}
	return "[" + kind + " " + strconv.Quote(target) + details + "]"
}

// uriDetails tells what a file URI says besides the path. That can be the rest of the
// path, when the editor did not escape a # or a ? in it.
func uriDetails(uri *url.URL) string {
	details := ""
	if uri.RawQuery != "" {
		details = ", query " + strconv.Quote(uri.RawQuery)
	}
	if lines := lineFragment.FindStringSubmatch(uri.Fragment); lines == nil {
		if uri.Fragment != "" {
			details += ", fragment " + strconv.Quote(uri.Fragment)
		}
	} else if lines[2] == "" || lines[2] == lines[1] {
		details += ", line " + lines[1]
	} else {
		details += ", lines " + lines[1] + "-" + lines[2]
	}
	return details
}

// filePath returns the local path that a file URI names, with forward slashes, and
// false for any other URI. A host is a network share on Windows and another computer
// everywhere else.
func filePath(uri *url.URL, windows bool) (string, bool) {
	if uri.Scheme != "file" || uri.Path == "" {
		return "", false
	}
	path := uri.Path
	if windows {
		path = strings.ReplaceAll(path, `\`, "/")
	}
	if host := uri.Host; host != "" && !strings.EqualFold(host, "localhost") {
		return "//" + host + path, windows && !strings.Contains(host, ":")
	}
	// The path of file:///C:/x is /C:/x.
	if windows && len(path) > 2 && path[2] == ':' {
		path = path[1:]
	}
	return path, true
}
