package tui

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// lastAssistantAnswer returns the text of the most recent assistant row — the
// last final answer if one exists, else the last assistant row of any kind. Empty
// when the conversation has no assistant text yet.
func (m model) lastAssistantAnswer() string {
	lastAny := ""
	for i := len(m.transcript) - 1; i >= 0; i-- {
		row := m.transcript[i]
		if row.kind != rowAssistant {
			continue
		}
		if row.final {
			return row.text
		}
		if lastAny == "" {
			lastAny = row.text
		}
	}
	return lastAny
}

// plainTranscriptText renders the conversation as a plain, role-prefixed text
// document for /export — the readable content (user prompts, assistant answers,
// system notes, errors), skipping tool-call/permission UI noise.
func (m model) plainTranscriptText() string {
	var b strings.Builder
	for _, row := range m.transcript {
		var prefix string
		switch row.kind {
		case rowUser:
			prefix = "you: "
		case rowAssistant:
			prefix = "zero: "
		case rowSystem:
			prefix = "· "
		case rowError:
			prefix = "error: "
		default:
			continue
		}
		text := strings.TrimRight(row.text, "\n")
		if strings.TrimSpace(text) == "" {
			continue
		}
		b.WriteString(prefix)
		b.WriteString(text)
		b.WriteString("\n\n")
	}
	return b.String()
}

// handleExportCommand writes the transcript to a file and returns a status
// message. With no argument it derives a timestamped filename in the workspace;
// a relative path is resolved against the workspace root. An existing file is
// never replaced: a named one is refused, a derived name gets a number.
func (m model) handleExportCommand(args string) string {
	body := m.plainTranscriptText()
	if strings.TrimSpace(body) == "" {
		return "Export\nnothing to export yet."
	}

	path := strings.TrimSpace(args)
	named := path != ""
	if !named {
		stamp := m.now().Format("20060102-150405")
		path = fmt.Sprintf("zero-transcript-%s.txt", stamp)
	}
	if !filepath.IsAbs(path) && m.cwd != "" {
		path = filepath.Join(m.cwd, path)
	}
	target := path
	err := writeNewTranscript(target, body)
	for n := 2; !named && errors.Is(err, fs.ErrExist) && n <= maxExportNames; n++ {
		target = fmt.Sprintf("%s-%d.txt", strings.TrimSuffix(path, ".txt"), n)
		err = writeNewTranscript(target, body)
	}
	if errors.Is(err, fs.ErrExist) {
		return "Export\n" + target + " already exists and was not changed. Choose another name."
	}
	if err != nil {
		return "Export\nfailed to write " + target + ": " + err.Error()
	}
	return "Export\nwrote transcript to " + target
}

// maxExportNames bounds the numbered names tried for exports in one second.
const maxExportNames = 100

// writeNewTranscript creates path and fails with fs.ErrExist when anything is
// there already. 0o600: a transcript can include tool/bash output that echoed
// secrets, so it must not be world/group-readable on a shared machine. The mode
// only applies to a file created here, one more reason not to reuse one.
func writeNewTranscript(path, body string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	created, statErr := file.Stat()
	_, err = writeTranscriptBody(file, body)
	if err = errors.Join(err, file.Close()); err != nil {
		// Leave no half transcript behind that would block the next try, but only
		// if the name still means the file made here.
		if now, lstatErr := os.Lstat(path); statErr == nil && lstatErr == nil && os.SameFile(created, now) {
			err = errors.Join(err, os.Remove(path))
		}
		return err
	}
	return nil
}

// writeTranscriptBody is replaced in tests.
var writeTranscriptBody = (*os.File).WriteString
