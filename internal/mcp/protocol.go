package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// maxMessageBytes caps a single framed MCP message so a hostile or buggy peer
// cannot drive an unbounded allocation with an enormous Content-Length header
// (Atoi accepts values up to ~9.2e18). 64 MiB is far above any legitimate
// JSON-RPC payload Zero exchanges.
const maxMessageBytes = 64 * 1024 * 1024

type rpcMessage struct {
	JSONRPC       string          `json:"jsonrpc,omitempty"`
	ID            any             `json:"id,omitempty"`
	Method        string          `json:"method,omitempty"`
	Params        json.RawMessage `json:"params,omitempty"`
	Result        json.RawMessage `json:"result,omitempty"`
	Error         *rpcError       `json:"error,omitempty"`
	methodPresent bool            `json:"-"`
}

func (m rpcMessage) isRequestOrNotification() bool {
	return m.methodPresent || m.Method != ""
}

func (m *rpcMessage) UnmarshalJSON(data []byte) error {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var wire struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      any             `json:"id"`
		Params  json.RawMessage `json:"params"`
		Result  json.RawMessage `json:"result"`
		Error   *rpcError       `json:"error"`
	}
	if err := decoder.Decode(&wire); err != nil {
		return err
	}
	m.JSONRPC = wire.JSONRPC
	m.ID = wire.ID
	m.Params = wire.Params
	m.Result = wire.Result
	m.Error = wire.Error
	if raw, ok := probe["method"]; ok {
		m.methodPresent = true
		var method string
		if err := json.Unmarshal(raw, &method); err == nil {
			m.Method = method
		}
	}
	return nil
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (err *rpcError) Error() string {
	if len(err.Data) == 0 || string(err.Data) == "null" {
		return err.Message
	}
	return err.Message + ": " + string(err.Data)
}

type messageReader struct {
	reader *bufio.Reader
	// stray is set where Zero is the client: servers print ordinary text and logs
	// between their messages. Such a line is then skipped, and the first text kept
	// here.
	stray *strayLine
}

type messageWriter struct {
	writer *bufio.Writer
}

func newMessageReader(reader io.Reader) *messageReader {
	return &messageReader{reader: bufio.NewReader(reader)}
}

func newMessageWriter(writer io.Writer) *messageWriter {
	return &messageWriter{writer: bufio.NewWriter(writer)}
}

// read returns the next JSON-RPC message. The MCP stdio transport frames each
// message as newline-delimited JSON (one message per line, no embedded
// newlines); for backward compatibility it also accepts LSP-style
// `Content-Length` framing. Both paths are bounded by maxMessageBytes so a
// hostile peer cannot exhaust memory.
func (reader *messageReader) read() (rpcMessage, error) {
	for {
		line, err := reader.readLine()
		trimmed := strings.TrimSpace(line)
		if err != nil {
			// A final message without a trailing newline still arrives with EOF.
			if errors.Is(err, io.EOF) && !reader.skip(trimmed) && isJSONStart(trimmed) {
				return decodeMessage([]byte(trimmed))
			}
			return rpcMessage{}, err
		}
		if trimmed == "" || reader.skip(trimmed) {
			continue // skip blank separator lines between messages
		}
		if isJSONStart(trimmed) {
			return decodeMessage([]byte(trimmed))
		}
		// Not JSON — treat this line as the start of an LSP-style header block.
		return reader.readHeaderFramed(strings.TrimRight(line, "\r\n"))
	}
}

// skip reports whether a line is passed over because it is no message. Ordinary
// text is kept for a later connect error, a log line in JSON is not. Of a header
// block only Content-Length is needed, so the headers before it can be passed
// over too.
func (reader *messageReader) skip(trimmed string) bool {
	if reader.stray == nil {
		return false
	}
	if isJSONStart(trimmed) && json.Valid([]byte(trimmed)) {
		return !holdsMessage(trimmed)
	}
	if brokenMessage(trimmed) {
		// Without the error a call waits for an answer that has already come.
		return false
	}
	if _, ok := headerValue(trimmed, "content-length"); ok {
		return false
	}
	if _, ok := headerValue(trimmed, "content-type"); !ok {
		reader.stray.keep(trimmed)
	}
	return true
}

// holdsMessage reports whether a line of valid JSON is a message, or an array
// with one in it. Some servers leave out "jsonrpc" in their answers. A request has
// a method, an answer has a result or an error. A line with both is a log, such as
// {"level":"error","method":"GET","error":"timeout"}.
func holdsMessage(line string) bool {
	decoder := json.NewDecoder(strings.NewReader(line))
	if line[0] == '[' {
		_, _ = decoder.Token()
	}
	for decoder.More() {
		var fields struct{ JSONRPC, Method, ID, Result, Error json.RawMessage }
		// The only possible error is an element that is no object.
		_ = decoder.Decode(&fields)
		answer := fields.Result != nil || fields.Error != nil
		if fields.JSONRPC != nil || fields.Method != nil && !answer || fields.Method == nil && fields.ID != nil && answer {
			return true
		}
	}
	return false
}

// brokenMessage reports whether a line that is not valid JSON was meant as a
// message, or as an array that starts with an object and has one in it. It goes by
// the same names as holdsMessage, but no call waits for a request, so only an
// answer counts. The names inside a result or a log are not looked at.
func brokenMessage(line string) bool {
	if !strings.HasPrefix(strings.TrimLeft(line, "[ \t"), "{") {
		return false
	}
	names, open := map[string]bool{}, []byte{}
	object := 0 // the depth of the outer object, which can be inside arrays
	for i := 0; i < len(line); i++ {
		switch c := line[i]; c {
		case '{', '[':
			open = append(open, c)
			if c == '{' && object == 0 {
				object = len(open)
				clear(names)
			}
		case '}', ']':
			// In ASCII an opening bracket is two before its closing one.
			if len(open) == 0 || open[len(open)-1] != c-2 {
				return maybeAnswer(line)
			}
			if len(open) == object {
				if names["jsonrpc"] || names["id"] && !names["method"] && (names["result"] || names["error"]) {
					return true
				}
				object = 0
			}
			open = open[:len(open)-1]
		case '"':
			start := i
			for i++; i < len(line) && line[i] != '"'; i++ {
				if line[i] == '\\' {
					i++
				}
			}
			if i >= len(line) {
				open = append(open, c)
			} else if len(open) == object && strings.HasPrefix(strings.TrimLeft(line[i+1:], " \t"), ":") {
				var name string
				_ = json.Unmarshal([]byte(line[start:i+1]), &name)
				names[name] = true
			}
		}
	}
	if line[0] == '{' && names["method"] && !names["jsonrpc"] {
		return false // a log that is cut off is still known by its method
	}
	return len(open) > 0 && maybeAnswer(line)
}

// maybeAnswer is for a line whose brackets or quotation marks do not match, so that
// nobody can tell what is inside what. A name counts wherever it is then: it is
// better to end a call than to let it wait for an answer that has already come.
func maybeAnswer(line string) bool {
	line = escapedLetters.Replace(line)
	has := func(name string) bool { return strings.Contains(line, `"`+name+`"`) }
	return has("jsonrpc") || has("id") && (has("result") || has("error"))
}

// escapedLetters replaces the letters a to z that are written as escapes in JSON.
var escapedLetters = func() *strings.Replacer {
	var pairs []string
	for c := 'a'; c <= 'z'; c++ {
		pairs = append(pairs, fmt.Sprintf(`\u%04x`, c), string(c), fmt.Sprintf(`\u%04X`, c), string(c))
	}
	return strings.NewReplacer(pairs...)
}()

// headerValue returns the value of a header line with this name.
func headerValue(line, header string) (string, bool) {
	name, value, ok := strings.Cut(line, ":")
	return value, ok && strings.EqualFold(strings.TrimSpace(name), header)
}

func isJSONStart(s string) bool {
	return s != "" && (s[0] == '{' || s[0] == '[')
}

func decodeMessage(body []byte) (rpcMessage, error) {
	var message rpcMessage
	if err := json.Unmarshal(body, &message); err != nil {
		return rpcMessage{}, fmt.Errorf("invalid MCP JSON-RPC message: %w", err)
	}
	return message, nil
}

// readLine reads a single line (without the trailing newline), bounded to
// maxMessageBytes so an unterminated stream cannot drive unbounded allocation.
func (reader *messageReader) readLine() (string, error) {
	var buf []byte
	for {
		chunk, err := reader.reader.ReadSlice('\n')
		buf = append(buf, chunk...)
		if len(buf) > maxMessageBytes {
			return "", fmt.Errorf("MCP message exceeds %d-byte limit", maxMessageBytes)
		}
		if err == nil {
			return string(buf), nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return string(buf), err
	}
}

// readHeaderFramed parses an LSP-style header block (starting with firstLine)
// up to the blank separator, then reads the Content-Length body.
func (reader *messageReader) readHeaderFramed(firstLine string) (rpcMessage, error) {
	contentLength := 0
	line := firstLine
	for {
		if value, ok := headerValue(line, "content-length"); ok {
			parsed, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || parsed <= 0 {
				return rpcMessage{}, fmt.Errorf("invalid MCP content length %q", value)
			}
			if parsed > maxMessageBytes {
				return rpcMessage{}, fmt.Errorf("MCP content length %d exceeds %d-byte limit", parsed, maxMessageBytes)
			}
			contentLength = parsed
		}
		next, err := reader.readLine()
		if err != nil {
			return rpcMessage{}, err
		}
		if strings.TrimRight(next, "\r\n") == "" {
			break
		}
		line = strings.TrimRight(next, "\r\n")
	}
	if contentLength <= 0 {
		return rpcMessage{}, fmt.Errorf("missing MCP content length")
	}
	body := make([]byte, contentLength)
	if _, err := io.ReadFull(reader.reader, body); err != nil {
		return rpcMessage{}, err
	}
	return decodeMessage(body)
}

// write emits a message using MCP stdio newline-delimited JSON framing. json
// output contains no literal newlines, so the single trailing '\n' is the only
// delimiter.
func (writer *messageWriter) write(message rpcMessage) error {
	if message.JSONRPC == "" {
		message.JSONRPC = "2.0"
	}
	body, err := json.Marshal(message)
	if err != nil {
		return err
	}
	if _, err := writer.writer.Write(body); err != nil {
		return err
	}
	if err := writer.writer.WriteByte('\n'); err != nil {
		return err
	}
	return writer.writer.Flush()
}
