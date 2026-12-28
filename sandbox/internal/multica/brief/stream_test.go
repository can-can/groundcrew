package brief

import (
	"bufio"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestStdinTranslatesJSONAndPreservesBigIntAndEscapes(t *testing.T) {
	const iss = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	input := strings.Join([]string{
		// Untouched line without multica stays byte-for-byte.
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"x":  1}}`,
		// Claude user frame with <, > and " escaped as \u003c, \u003e, \", plus big int.
		`{"type":"user","id":12345678901234567890,"message":{"role":"user","content":[{"type":"text","text":"Check: ` +
			"`multica issue wakeup checkin " + iss + ` w-1 --note \"\u003cwhat you checked\u003e\"` + "`" + ` && ` +
			"`multica attachment download \u003cid\u003e`" + `"}]}}`,
		// Non-JSON line passes through byte-for-byte even with multica in it.
		`not json multica issue get ` + iss,
		// Last line without newline (Grok _x.ai/interject).
		`{"jsonrpc":"2.0","id":2,"method":"_x.ai/interject","params":{"text":"Use ` + "`multica attachment download \\u003cid\\u003e`" + `"}}`,
	}, "\n")

	outBytes, err := io.ReadAll(Stdin(strings.NewReader(input)))
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	lines := strings.Split(string(outBytes), "\n")
	if len(lines) != 4 {
		t.Fatalf("got %d lines, want 4: %q", len(lines), string(outBytes))
	}
	if lines[0] != `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"x":  1}}` {
		t.Errorf("untouched line changed: %q", lines[0])
	}
	// Check line 1 is valid JSON, keeps big int, has no \u003c escape, and translated commands.
	if !strings.Contains(lines[1], "12345678901234567890") {
		t.Errorf("big integer lost precision: %s", lines[1])
	}
	if strings.Contains(lines[1], `\u003c`) {
		t.Errorf("output should not HTML-escape <: %s", lines[1])
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &m); err != nil {
		t.Fatalf("line 1 invalid JSON: %v\n%s", err, lines[1])
	}
	msg := m["message"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(msg, `gc-task wake check w-1 --note "<what you checked>"`) {
		t.Errorf("wakeup checkin not translated: %q", msg)
	}
	if !strings.Contains(msg, `gc-task file <id>`) {
		t.Errorf("attachment download not translated: %q", msg)
	}
	if lines[2] != "not json multica issue get "+iss {
		t.Errorf("non-JSON line changed: %q", lines[2])
	}
	var m3 map[string]any
	if err := json.Unmarshal([]byte(lines[3]), &m3); err != nil {
		t.Fatalf("line 3 invalid JSON: %v", err)
	}
	if got := m3["params"].(map[string]any)["text"].(string); got != "Use `gc-task file <id>`" {
		t.Errorf("last line without newline: got %q", got)
	}
}

func TestStdinStreamsBeforeEOF(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	r := bufio.NewReader(Stdin(pr))

	go func() {
		_, _ = io.WriteString(pw, "{\"method\":\"initialize\"}\n")
	}()
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("ReadString before EOF: %v", err)
	}
	if line != "{\"method\":\"initialize\"}\n" {
		t.Fatalf("got %q", line)
	}
	_ = pw.Close()
}

func TestStdinLargeLine(t *testing.T) {
	const iss = "ISS-1"
	pad := strings.Repeat("a", 256*1024)
	in := `{"type":"user","text":"` + pad + ` ` + "`multica issue get " + iss + " --output json`" + `"}` + "\n"
	b, err := io.ReadAll(Stdin(strings.NewReader(in)))
	if err != nil {
		t.Fatalf("ReadAll large line: %v", err)
	}
	if !strings.Contains(string(b), "`gc-task show ISS-1`") {
		t.Fatalf("large line not translated")
	}
}

func TestStdinTranslatesRepoCheckoutPromptWithoutMulticaWord(t *testing.T) {
	in := `{"type":"user","text":"For repository work, use the listed checkout command directly with --ref for a requested revision."}` + "\n"
	b, err := io.ReadAll(Stdin(strings.NewReader(in)))
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	want := "For repository work, get the listed repository with `git clone`, and check out the revision that the task names."
	if !strings.Contains(string(b), want) {
		t.Fatalf("prompt sentence not translated:\n%s", string(b))
	}
}
