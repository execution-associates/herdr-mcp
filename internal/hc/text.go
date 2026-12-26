package hc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"unicode/utf8"
)

// hc expects stdin and file contents as base64. Keep empty strings distinct
// from missing or null arguments.
func textParams(method string, params json.RawMessage) (json.RawMessage, error) {
	if method != "machine.exec" && method != "terminal.put" && method != "file.write" {
		return params, nil
	}
	var args map[string]json.RawMessage
	if len(params) > 0 {
		if err := json.Unmarshal(params, &args); err != nil {
			return nil, err
		}
	}
	take := func(key string) (*string, error) {
		raw, ok := args[key]
		if !ok {
			return nil, nil
		}
		delete(args, key)
		var value *string
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, fmt.Errorf("%s must be a string", key)
		}
		return value, nil
	}
	key, wire := "text", "data"
	if method == "machine.exec" {
		key, wire = "input", "input"
	}
	text, err := take(key)
	if err != nil {
		return nil, err
	}
	switch method {
	case "machine.exec":
		if text == nil {
			return params, nil
		}
	case "file.write":
		if text == nil {
			return nil, fmt.Errorf("text is required (\"\" writes an empty file)")
		}
	case "terminal.put":
		binary, err := take("base64")
		if err != nil {
			return nil, err
		}
		if (text == nil) == (binary == nil) {
			return nil, fmt.Errorf("give exactly one of text or base64")
		}
		if binary != nil {
			args[wire], _ = json.Marshal(*binary)
		}
	}
	if text != nil {
		args[wire], _ = json.Marshal([]byte(*text))
	}
	return json.Marshal(args)
}

func execResult(result json.RawMessage, limit int) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(result, &fields); err != nil {
		return nil, err
	}
	var streams struct{ Stdout, Stderr []byte }
	if err := json.Unmarshal(result, &streams); err != nil {
		return nil, fmt.Errorf("decode output: %w", err)
	}
	outLimit, errLimit := streamLimits(limit, len(streams.Stdout), len(streams.Stderr))
	for _, stream := range []struct {
		key   string
		data  []byte
		limit int
	}{{"stdout", streams.Stdout, outLimit}, {"stderr", streams.Stderr, errLimit}} {
		text, cut := limitStream(stream.data, stream.limit)
		if !cut {
			if !utf8.Valid(stream.data) {
				fields[stream.key+"_base64"] = fields[stream.key]
				delete(fields, stream.key)
				continue
			}
			text = string(stream.data)
		}
		var err error
		if fields[stream.key], err = encodeResult(text); err != nil {
			return nil, err
		}
	}
	return encodeResult(fields)
}

func encodeResult(value any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(buf.Bytes()), nil
}

// Readable returns text blocks for reads and nil for ordinary JSON results.
func Readable(method string, result json.RawMessage) []string {
	if method != "terminal.read" && method != "file.read" {
		return nil
	}
	var read struct {
		Text, Why, How     string
		Complete           bool
		First, Last, Lines int
	}
	if json.Unmarshal(result, &read) != nil {
		return nil
	}
	if method == "file.read" {
		return []string{fmt.Sprintf("[lines %d-%d of %d]\n%s", read.First, read.Last, read.Lines, read.Text)}
	}
	if read.Complete {
		if read.How == "screen" {
			// hc counts a screen alone as complete when no lines were asked for.
			return []string{read.Text, "[the screen only; pass lines, such as 100, for the history above it]"}
		}
		return []string{read.Text}
	}
	note := "[incomplete: output may be missing]"
	switch read.Why {
	case "":
	case "working", "blocked", "error":
		note = fmt.Sprintf("[incomplete: only the screen, no history, because its status is %s; read again once that changes]", read.Why)
	default:
		note = fmt.Sprintf("[incomplete: output may be missing (%s)]", read.Why)
	}
	return []string{read.Text, note}
}
