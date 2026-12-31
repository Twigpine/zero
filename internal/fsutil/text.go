package fsutil

import (
	"bytes"
	"os"
)

// ByteOrderMark is what some editors, and PowerShell with -Encoding utf8, put at the start
// of a UTF-8 file. It is not part of the text.
const ByteOrderMark = "\xEF\xBB\xBF"

// ReadTextFile is os.ReadFile for a file that people write by hand. It leaves out a byte
// order mark, which JSON does not allow.
func ReadTextFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	return bytes.TrimPrefix(data, []byte(ByteOrderMark)), err
}
