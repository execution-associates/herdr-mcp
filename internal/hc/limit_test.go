package hc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// lines is n numbered lines, about 10 bytes each.
func lines(n int) string {
	var text strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&text, "line %d\n", i)
	}
	return text.String()
}

func limited(t *testing.T, limit int, method string, result map[string]any) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	fake := fakeCore(t, greetThen(func(string) string { return `"result":` + string(encoded) }))
	c := client(t, fake.socket)
	c.MaxOutput = limit
	raw, err := c.Call(context.Background(), method, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

// The reported problem: one call could return megabytes, leaving the agent no
// room for its task.
func TestLongOutputKeepsItsStartAndEnd(t *testing.T) {
	const limit = 10_000
	long := lines(20_000)
	for name, test := range map[string]struct {
		method, key string
		result      map[string]any
		advice      string
	}{
		"machine.exec":  {"machine.exec", "stdout", map[string]any{"stdout": []byte(long), "stderr": []byte("oops\n"), "code": 1}, "write the output to a file and use file_read"},
		"file.read":     {"file.read", "text", map[string]any{"text": long, "first": 1, "last": 20_000, "lines": 20_000}, "read them with offset 568 and limit"},
		"terminal.read": {"terminal.read", "text", map[string]any{"text": long, "complete": true}, "pass fewer lines"},
		"terminal.run":  {"terminal.run", "output", map[string]any{"address": "t7", "output": long}, "terminal_read with lines"},
	} {
		t.Run(name, func(t *testing.T) {
			got := limited(t, limit, test.method, test.result)[test.key].(string)
			if len(got) > limit+300 || len(got) < limit/2 {
				t.Fatalf("%d bytes for a limit of %d", len(got), limit)
			}
			head, rest, found := strings.Cut(got, "\n[herdr-mcp: ")
			note, tail, _ := strings.Cut(rest, "]\n")
			if !found || !strings.HasPrefix(long, head+"\n") || !strings.HasSuffix(long, "\n"+tail) || !strings.HasSuffix(tail, "line 20000\n") {
				t.Fatalf("not the start and the end in whole lines: %.40q ... %q", got, got[len(got)-40:])
			}
			if left := fmt.Sprintf("%d bytes", len(long)-len(head)-1-len(tail)); !strings.Contains(note, left) || !strings.Contains(note, test.advice) {
				t.Fatalf("note = %q, want %q and %q", note, left, test.advice)
			}
			if whole := limited(t, 0, test.method, test.result)[test.key]; whole != long {
				t.Fatal("cut without a limit")
			}
		})
	}
}

// A file's note must name exactly the lines that are missing.
func TestFileReadSaysWhichLinesAreMissing(t *testing.T) {
	all := strings.SplitAfter(lines(5_000), "\n")
	for _, last := range []int{4_999, 5_000} {
		text := strings.Join(all[99:last], "")
		got := limited(t, 4_000, "file.read", map[string]any{"text": text, "first": 100, "last": last, "lines": 5_000})["text"].(string)
		head, rest, _ := strings.Cut(got, "[herdr-mcp: ")
		note, tail, _ := strings.Cut(rest, "]\n")
		var from, to, size, offset int
		if _, err := fmt.Sscanf(note, "lines %d-%d (%d bytes) left out; read them with offset %d and limit", &from, &to, &size, &offset); err != nil {
			t.Fatalf("%q: %v", note, err)
		}
		missing := strings.Join(all[from-1:to], "")
		if head+missing+tail != text || size != len(missing) || offset != from {
			t.Fatalf("lines %d-%d (%d bytes) are not what is missing", from, to, size)
		}
	}
}

func TestOutputLimitEdges(t *testing.T) {
	const limit = 10_000
	exec := func(stdout, stderr []byte) map[string]any {
		return limited(t, limit, "machine.exec", map[string]any{"stdout": stdout, "stderr": stderr})
	}
	// A little over is not worth cutting; hc's own cut is one line over.
	if got := exec([]byte(strings.Repeat("a", limit+limitSlack)), nil)["stdout"].(string); strings.Contains(got, "herdr-mcp") {
		t.Error("cut a text barely over the limit")
	}
	// Both streams together stay within the limit, and a short one stays whole.
	long := []byte(lines(5_000))
	got := exec(long, long)
	if total := len(got["stdout"].(string)) + len(got["stderr"].(string)); total > limit+600 {
		t.Errorf("both streams = %d bytes", total)
	}
	if got := exec(long, []byte(lines(300))); got["stderr"] != lines(300) || len(got["stdout"].(string)) > limit {
		t.Errorf("a short stderr was cut, or stdout got its share too")
	}
	// One long line, cut between characters.
	text := exec([]byte(strings.Repeat("é", limit)), nil)["stdout"].(string)
	if !utf8.ValidString(text) || strings.Contains(text, "\uFFFD") || !strings.HasPrefix(text, "éé") || !strings.HasSuffix(text, "éé") {
		t.Errorf("long line = %.20q", text)
	}
	if note := limited(t, limit, "file.read", map[string]any{"text": strings.Repeat("a", 3*limit), "first": 1, "last": 1, "lines": 1})["text"].(string); !strings.Contains(note, "inside a long line") {
		t.Errorf("one-line file = %.80q", note[limit/2:])
	}
	// Half of a base64 stream is no use: readable text with a stray byte is
	// shown as text, and binary is left out.
	stray := append([]byte("caf\xe9\n"), long...)
	if got := exec(stray, nil); got["stdout_base64"] != nil || !strings.HasPrefix(got["stdout"].(string), "caf\uFFFD\nline 1\n") || !strings.Contains(got["stdout"].(string), "aren't UTF-8") {
		t.Errorf("text with a stray byte = %.60v", got["stdout"])
	}
	if got := exec(bytes.Repeat([]byte{0, 0xff}, limit), nil); got["stdout_base64"] != nil || !strings.HasPrefix(got["stdout"].(string), "[herdr-mcp: 20000 bytes of binary output") {
		t.Errorf("binary = %.80v", got)
	}
	if got := exec([]byte{0, 0xff}, nil); got["stdout_base64"] != "AP8=" {
		t.Errorf("short binary = %v", got)
	}
}
