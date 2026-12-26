package hc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// DefaultMaxOutput is how many bytes of output one result holds: what hc itself
// gives back from a terminal.run with wait.
const DefaultMaxOutput = 50_000

// limitSlack is how far over the limit a text may be before it is cut. Cutting
// for less saves nothing, and hc's own cut adds a line past DefaultMaxOutput.
const limitSlack = 1_000

// limitText cuts the text in a result that can be long to its start and end.
// machine.exec's streams are cut as they are decoded.
func limitText(method string, result json.RawMessage, limit int) (json.RawMessage, error) {
	key := "text"
	switch method {
	case "file.read", "terminal.read":
	case "terminal.run":
		key = "output"
	default:
		return result, nil
	}
	if limit <= 0 || len(result) <= limit {
		return result, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(result, &fields); err != nil {
		return nil, err
	}
	var text string
	if json.Unmarshal(fields[key], &text) != nil || !tooLong(len(text), limit) {
		return result, nil
	}
	head, tail := ends(text, limit)
	left := len(text) - len(head) - len(tail)
	var note string
	switch method {
	case "file.read":
		var read struct{ First, Last int }
		_ = json.Unmarshal(result, &read)
		from := read.First + strings.Count(head, "\n")
		to := read.Last - strings.Count(strings.TrimSuffix(tail, "\n"), "\n") - 1
		if strings.HasSuffix(head, "\n") && text[len(text)-len(tail)-1] == '\n' {
			note = fmt.Sprintf("lines %d-%d (%d bytes) left out; read them with offset %d and limit", from, to, left, from)
		} else {
			note = fmt.Sprintf("%d bytes left out inside a long line, which offset and limit can't split; use machine_exec, such as cut -c", left)
		}
	case "terminal.read":
		note = fmt.Sprintf("%d bytes left out; pass fewer lines to start further down", left)
	case "terminal.run":
		note = fmt.Sprintf("%d bytes left out; terminal_read with lines gives them", left)
	}
	var err error
	if fields[key], err = encodeResult(join(head, note, tail)); err != nil {
		return nil, err
	}
	return encodeResult(fields)
}

// limitStream returns a machine.exec stream as text, cut to limit, or false for
// one short enough to return whole.
func limitStream(stream []byte, limit int) (string, bool) {
	if limit <= 0 || !tooLong(len(stream), limit) {
		return "", false
	}
	const advice = "to get everything, write the output to a file and use file_read with offset and limit"
	if bytes.IndexByte(stream, 0) >= 0 {
		return fmt.Sprintf("[herdr-mcp: %d bytes of binary output left out; write it to a file instead]", len(stream)), true
	}
	text, lossy := string(stream), ""
	if !utf8.ValidString(text) {
		text, lossy = strings.ToValidUTF8(text, "\uFFFD"), "; bytes that aren't UTF-8 show as \uFFFD"
	}
	head, tail := ends(text, limit)
	return join(head, fmt.Sprintf("%d bytes left out%s; %s", len(text)-len(head)-len(tail), lossy, advice), tail), true
}

// streamLimits shares limit between a program's two streams: a short one leaves
// the other what it doesn't need.
func streamLimits(limit, stdout, stderr int) (int, int) {
	half := limit / 2
	switch {
	case limit <= 0 || stdout+stderr <= limit:
		return limit, limit
	case stderr <= half:
		return limit - stderr, limit
	case stdout <= half:
		return limit, limit - stdout
	}
	return half, half
}

func tooLong(length, limit int) bool { return length > limit+limitSlack }

// ends returns the start and the end of a text longer than limit, half of limit
// each, in whole lines unless a line is too long for that.
func ends(text string, limit int) (head, tail string) {
	half := limit / 2
	cut := half
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	head = text[:cut]
	if at := strings.LastIndexByte(head, '\n'); at >= half/2 {
		head = head[:at+1]
	}
	cut = len(text) - half
	for cut < len(text) && !utf8.RuneStart(text[cut]) {
		cut++
	}
	tail = text[cut:]
	if text[cut-1] == '\n' {
		return head, tail
	}
	if at := strings.IndexByte(tail, '\n'); at >= 0 && at < half/2 {
		tail = tail[at+1:]
	}
	return head, tail
}

func join(head, note, tail string) string {
	if head != "" && !strings.HasSuffix(head, "\n") {
		head += "\n"
	}
	return head + "[herdr-mcp: " + note + "]\n" + tail
}
