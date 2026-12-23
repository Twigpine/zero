package sessions

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func appendMessage(t *testing.T, store *Store) Event {
	t.Helper()
	event, err := store.AppendEvent("s", AppendEventInput{Type: EventMessage, Payload: map[string]any{"content": "ok"}})
	if err != nil {
		t.Fatal(err)
	}
	return event
}

// changeInPlace replaces text with other text of the same length inside the file
// itself. The time of the file moves on by later.
func changeInPlace(t *testing.T, path, old, new string, later time.Duration) {
	t.Helper()
	before := modTime(t, path)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	at := bytes.LastIndex(data, []byte(old))
	if at < 0 || len(old) != len(new) {
		t.Fatalf("cannot replace %q with %q in %s", old, new, data)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt([]byte(new), int64(at)); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	setModTime(t, path, before.Add(later))
}

func modTime(t *testing.T, path string) time.Time {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.ModTime()
}

func setModTime(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// An append must not read back what the previous append of the same Store wrote.
// To see that without a clock, the test changes both files so that nothing but
// their text differs. Zero itself never changes them like that.
func TestAppendDoesNotReadBackItsOwnFiles(t *testing.T) {
	driveKeepsFileNumbersApart(t, true)
	store := NewStore(StoreOptions{RootDir: t.TempDir()})
	if _, err := store.Create(CreateInput{SessionID: "s", Title: "mine"}); err != nil {
		t.Fatal(err)
	}
	last := appendMessage(t, store)
	for tries := 0; hasRoundTime(t, store.metadataPath("s")) || hasRoundTime(t, store.eventsPath("s")); tries++ {
		if tries == 5 {
			t.Skip("this drive rounds file times, so the files are always read")
		}
		last = appendMessage(t, store)
	}
	changeInPlace(t, store.metadataPath("s"), `"mine"`, `"read"`, 0)
	changeInPlace(t, store.eventsPath("s"), fmt.Sprintf(`"sequence":%d`, last.Sequence), `"sequence":9`, 0)

	event := appendMessage(t, store)
	if event.Sequence != last.Sequence+1 {
		t.Errorf("event %d follows event %d, so the append read the event log again", event.Sequence, last.Sequence)
	}
	if session, err := store.Get("s"); err != nil || session.Title != "mine" {
		t.Errorf("title = %q (err %v), so the append read the metadata again", session.Title, err)
	}
}

// driveKeepsFileNumbersApart decides for one test what the drive is taken for.
func driveKeepsFileNumbersApart(t *testing.T, answer bool) {
	t.Helper()
	real := keepsFileNumbersApart
	keepsFileNumbersApart = func(string) bool { return answer }
	t.Cleanup(func() { keepsFileNumbersApart = real })
}

// On other drives a new file can have the number, size and time of the one it
// replaced, so an append has to read both files again.
func TestAppendReadsTheFilesOnOtherDrives(t *testing.T) {
	driveKeepsFileNumbersApart(t, false)
	store := NewStore(StoreOptions{RootDir: t.TempDir()})
	if _, err := store.Create(CreateInput{SessionID: "s", Title: "mine"}); err != nil {
		t.Fatal(err)
	}
	last := appendMessage(t, store)
	changeInPlace(t, store.metadataPath("s"), `"mine"`, `"read"`, 0)
	changeInPlace(t, store.eventsPath("s"), fmt.Sprintf(`"sequence":%d`, last.Sequence), `"sequence":9`, 0)

	if event := appendMessage(t, store); event.Sequence != 10 {
		t.Errorf("event %d was added after event 9", event.Sequence)
	}
	if session, err := store.Get("s"); err != nil || session.Title != "read" {
		t.Errorf("title = %q (err %v), want the one from the file", session.Title, err)
	}
}

func hasRoundTime(t *testing.T, path string) bool {
	t.Helper()
	return modTime(t, path).Nanosecond()%int(10*time.Millisecond) == 0
}

// On a drive that rounds file times, two versions of a file can have the same
// time and the same number, so such a file is never taken as unchanged.
func TestFileWithARoundTimeIsReadAgain(t *testing.T) {
	driveKeepsFileNumbersApart(t, true)
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	fine := time.Date(2026, 6, 4, 10, 0, 0, 123456700, time.UTC)
	for _, test := range []struct {
		name string
		at   time.Time
		want bool
	}{
		{"exact", fine, true},
		{"rounded to 10 ms", fine.Truncate(10 * time.Millisecond), false},
		{"rounded to 2 s", fine.Truncate(2 * time.Second), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			setModTime(t, path, test.at)
			if test.want && hasRoundTime(t, path) {
				t.Skip("this drive rounds file times")
			}
			if got := unchanged(path, describeForReuse(path)); got != test.want {
				t.Errorf("unchanged = %v, want %v", got, test.want)
			}
		})
	}
}

// Whatever changes the session between two appends of a Store has to show in the
// second one, and no event number may be used twice.
func TestAppendSeesWhatChangedSinceTheLastOne(t *testing.T) {
	tests := []struct {
		name         string
		change       func(t *testing.T, mine, other *Store)
		wantTitle    string
		wantSequence int
	}{
		{"title of the same length", func(t *testing.T, _, other *Store) {
			if _, err := other.UpdateTitle("s", "them"); err != nil {
				t.Fatal(err)
			}
		}, "them", 3},
		{"title of the same length at the same time", func(t *testing.T, _, other *Store) {
			before := modTime(t, other.metadataPath("s"))
			if _, err := other.UpdateTitle("s", "them"); err != nil {
				t.Fatal(err)
			}
			setModTime(t, other.metadataPath("s"), before)
		}, "them", 3},
		{"title edited by hand", func(t *testing.T, _, other *Store) {
			changeInPlace(t, other.metadataPath("s"), `"mine"`, `"them"`, time.Second)
		}, "them", 3},
		{"title changed by the same store", func(t *testing.T, mine, _ *Store) {
			if _, err := mine.UpdateTitle("s", "them"); err != nil {
				t.Fatal(err)
			}
		}, "them", 3},
		{"event of another store", func(t *testing.T, _, other *Store) {
			appendMessage(t, other)
		}, "mine", 4},
		{"other store stopped after the event, before the metadata", func(t *testing.T, _, other *Store) {
			before := modTime(t, other.eventsPath("s"))
			appendWithoutMetadata(t, other)
			setModTime(t, other.eventsPath("s"), before)
		}, "mine", 4},
		{"same store stopped after the event, before the metadata", func(t *testing.T, mine, _ *Store) {
			appendWithoutMetadata(t, mine)
		}, "mine", 4},
		{"rewind", func(t *testing.T, _, other *Store) {
			if err := other.TruncateEvents("s", 1); err != nil {
				t.Fatal(err)
			}
		}, "mine", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			mine, other := NewStore(StoreOptions{RootDir: root}), NewStore(StoreOptions{RootDir: root})
			if _, err := mine.Create(CreateInput{SessionID: "s", Title: "mine"}); err != nil {
				t.Fatal(err)
			}
			appendMessage(t, mine)
			appendMessage(t, mine)
			tt.change(t, mine, other)
			if got := appendMessage(t, mine).Sequence; got != tt.wantSequence {
				t.Errorf("sequence = %d, want %d", got, tt.wantSequence)
			}
			checkSession(t, mine, tt.wantTitle, tt.wantSequence)
		})
	}
}

// appendWithoutMetadata lets an append fail when the event is in the log and the
// metadata is about to be written, by taking the name of its temporary file.
func appendWithoutMetadata(t *testing.T, store *Store) {
	t.Helper()
	inTheWay := fmt.Sprintf("%s.tmp-%d", store.metadataPath("s"), store.idCounter.Load()+1)
	if err := os.Mkdir(inTheWay, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendEvent("s", AppendEventInput{Type: EventMessage}); err == nil || !strings.Contains(err.Error(), "write zero session metadata") {
		t.Fatalf("append error = %v, want the metadata write to fail", err)
	}
	if err := os.Remove(inTheWay); err != nil {
		t.Fatal(err)
	}
}

// checkSession checks the title and that the log holds the events 1 to count,
// each once and in order, with the metadata agreeing.
func checkSession(t *testing.T, store *Store, title string, count int) {
	t.Helper()
	session, err := store.Get("s")
	if err != nil || session == nil {
		t.Fatalf("session = %v, err %v", session, err)
	}
	if session.Title != title || session.EventCount != count {
		t.Errorf("metadata has title %q and %d events, want %q and %d", session.Title, session.EventCount, title, count)
	}
	events, err := store.ReadEvents("s")
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != count {
		t.Errorf("log has %d events, want %d", len(events), count)
	}
	for index, event := range events {
		if event.Sequence != index+1 {
			t.Fatalf("event %d in the log has sequence %d", index+1, event.Sequence)
		}
	}
}

func TestAppendFailsOnceTheMetadataIsRemoved(t *testing.T) {
	store := NewStore(StoreOptions{RootDir: t.TempDir()})
	if _, err := store.Create(CreateInput{SessionID: "s"}); err != nil {
		t.Fatal(err)
	}
	appendMessage(t, store)
	if err := os.Remove(store.metadataPath("s")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendEvent("s", AppendEventInput{Type: EventMessage}); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("append to a removed session: err = %v, want not exist", err)
	}
}

// Two processes write the same session, first in turns and then at once, and the
// other one also stops in the middle of an append.
func TestTwoProcessesAppendToOneSession(t *testing.T) {
	root := t.TempDir()
	store := NewStore(StoreOptions{RootDir: root})
	if _, err := store.Create(CreateInput{SessionID: "s", Title: "mine"}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestAppendHelperProcess$")
	cmd.Env = append(os.Environ(), "ZERO_SESSIONS_APPEND_HELPER_ROOT="+root)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := false
	t.Cleanup(func() {
		if !exited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	replies := bufio.NewReader(stdout)
	send := func(command string) {
		t.Helper()
		if _, err := fmt.Fprintln(stdin, command); err != nil {
			t.Fatal(err)
		}
	}
	done := func() {
		t.Helper()
		if reply, err := replies.ReadString('\n'); err != nil || strings.TrimSpace(reply) != "done" {
			t.Fatalf("helper replied %q, err %v", reply, err)
		}
	}

	appendMessage(t, store)
	send("title them")
	done()
	appendMessage(t, store)
	checkSession(t, store, "them", 2)
	send("append 1")
	done()
	appendMessage(t, store)
	checkSession(t, store, "them", 4)

	send("append 20")
	for range 20 {
		appendMessage(t, store)
	}
	done()
	checkSession(t, store, "them", 44)

	send("stop before the metadata")
	if err := cmd.Wait(); err != nil {
		t.Fatalf("helper exit: %v", err)
	}
	exited = true
	appendMessage(t, store)
	checkSession(t, store, "them", 46)
}

func TestAppendHelperProcess(t *testing.T) {
	root := os.Getenv("ZERO_SESSIONS_APPEND_HELPER_ROOT")
	if root == "" {
		return
	}
	store := NewStore(StoreOptions{RootDir: root})
	commands := bufio.NewScanner(os.Stdin)
	for commands.Scan() {
		command, value, _ := strings.Cut(commands.Text(), " ")
		switch command {
		case "title":
			if _, err := store.UpdateTitle("s", value); err != nil {
				t.Fatal(err)
			}
		case "append":
			count, err := strconv.Atoi(value)
			if err != nil {
				t.Fatal(err)
			}
			for range count {
				appendMessage(t, store)
			}
		case "stop":
			appendWithoutMetadata(t, store)
			os.Exit(0)
		}
		fmt.Println("done")
	}
}
