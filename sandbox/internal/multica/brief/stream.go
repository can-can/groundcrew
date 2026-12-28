package brief

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

const maxStdinLine = 16 << 20

// Stdin translates the lines of an agent protocol (JSON, one value for each line).
func Stdin(r io.Reader) io.Reader {
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(filterStdin(r, pw))
	}()
	return pr
}

func filterStdin(r io.Reader, w io.Writer) error {
	br := bufio.NewReaderSize(r, 64*1024)
	var buf []byte
	for {
		buf = buf[:0]
		tooLong := false
		var readErr error
		for {
			chunk, err := br.ReadSlice('\n')
			if tooLong {
				if _, werr := w.Write(chunk); werr != nil {
					return werr
				}
			} else if len(buf)+len(chunk) > maxStdinLine {
				tooLong = true
				if len(buf) > 0 {
					if _, werr := w.Write(buf); werr != nil {
						return werr
					}
					buf = buf[:0]
				}
				if _, werr := w.Write(chunk); werr != nil {
					return werr
				}
			} else {
				buf = append(buf, chunk...)
			}
			if !errors.Is(err, bufio.ErrBufferFull) {
				readErr = err
				break
			}
		}
		if !tooLong && len(buf) > 0 {
			out := translateJSONLine(buf)
			if _, werr := w.Write(out); werr != nil {
				return werr
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}

func translateJSONLine(line []byte) []byte {
	if !bytes.Contains(line, []byte("multica")) &&
		!bytes.Contains(line, []byte("--parent")) &&
		!bytes.Contains(line, []byte("MULTICA_CLI_PATH")) &&
		!bytes.Contains(line, []byte(repoCheckoutPromptOld)) {
		return line
	}
	ending := []byte(nil)
	body := line
	switch {
	case bytes.HasSuffix(body, []byte("\r\n")):
		ending = []byte("\r\n")
		body = body[:len(body)-2]
	case bytes.HasSuffix(body, []byte("\n")):
		ending = []byte("\n")
		body = body[:len(body)-1]
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return line
	}
	// Reject lines with extra non-JSON bytes after the first value.
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return line
	}
	next, changed := walkStrings(val)
	if !changed {
		return line
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(next); err != nil {
		return line
	}
	// Encode appends '\n'; replace with the original line ending.
	encoded := bytes.TrimSuffix(out.Bytes(), []byte("\n"))
	if len(ending) > 0 {
		encoded = append(encoded, ending...)
	}
	return encoded
}

func walkStrings(v any) (any, bool) {
	switch x := v.(type) {
	case string:
		t := Message(x)
		return t, t != x
	case []any:
		changed := false
		for i, item := range x {
			n, c := walkStrings(item)
			if c {
				x[i] = n
				changed = true
			}
		}
		return x, changed
	case map[string]any:
		changed := false
		for k, item := range x {
			n, c := walkStrings(item)
			if c {
				x[k] = n
				changed = true
			}
		}
		return x, changed
	default:
		return v, false
	}
}
