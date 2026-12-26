// Package hc bridges herdr-core (hc): its schema, socket rules and JSON-RPC
// client. Admission, filtering and tool registration stay with the classic code.
package hc

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/execution-associates/herdr-mcp/internal/herdr"
)

// DefaultDenyMethods are denied, whatever else the operator denies, unless the
// operator enables them by name.
var DefaultDenyMethods = []string{"server.stop", "server.restart", "machine.add", "machine.rename", "machine.rm"}

const (
	componentPrefix = "#/components/schemas/"
	requestPrefix   = "#/schemas/request/$defs/"
)

// LoadSchema asks the hc binary for its schema. takesCaller names the methods
// whose "caller" parameter the bridge owns. folder is the client's
// (Client.Folder), for the tools to name.
func LoadSchema(ctx context.Context, binary, folder string) (schema *herdr.Schema, takesCaller map[string]bool, err error) {
	output, err := herdr.RunSchema(ctx, binary, "schema")
	if err != nil {
		return nil, nil, err
	}
	return parseSchema(output, folder)
}

// parseSchema rewrites hc's OpenRPC document into the request shape
// herdr.Schema reads, so both backends share one tool generator.
func parseSchema(data []byte, folder string) (*herdr.Schema, map[string]bool, error) {
	var document struct {
		Methods []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Params      []struct {
				Name     string `json:"name"`
				Required bool   `json:"required"`
				Schema   any    `json:"schema"`
			} `json:"params"`
		} `json:"methods"`
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		return nil, nil, fmt.Errorf("decode hc schema: %w", err)
	}

	definitions := map[string]any{}
	for name, definition := range document.Components.Schemas {
		herdr.RewriteRefs(definition, componentPrefix, requestPrefix)
		definitions[name] = definition
	}
	variants := []any{}
	takesCaller := map[string]bool{}
	descriptions := map[string]string{}
	for _, method := range document.Methods {
		// Never offered, whatever the policy. The bridge makes the handshake and
		// reads the schema itself, and streams and pieced uploads need framed
		// mode, which it does not speak.
		switch method.Name {
		case "hello", "rpc.discover", "events.subscribe", "terminal.attach":
			continue
		}
		if strings.HasPrefix(method.Name, "terminal.put_") {
			continue
		}
		if method.Name == "machine.exec" {
			method.Description = strings.Replace(method.Description, "(base64)", "as text", 1) +
				" A stream that isn't UTF-8 comes back as stdout_base64 or stderr_base64 instead."
		}
		if method.Name == "terminal.list" {
			method.Description += " Gives the facts that help choose one; terminal_get has the rest."
		}
		properties := map[string]any{}
		required := []string{}
		for _, param := range method.Params {
			if param.Name == "caller" {
				takesCaller[method.Name] = true
				continue
			}
			switch {
			case param.Name == "cwd" && startsInFolder[method.Name]:
				where := "the core's folder, which is probably not yours, so pass an absolute path"
				if folder != "" {
					where = folder
				}
				param.Schema = map[string]any{"type": []string{"string", "null"}, "description": "The folder to start in. Default: " + where + "; on another machine, its home."}
			case param.Name == "timeout" && (method.Name == "terminal.wait" || method.Name == "terminal.run" || method.Name == "terminal.send"):
				description := fmt.Sprintf("Seconds to wait. Default %d, or wait_timeout in hc's config. Past it, the result has reason timeout while the work goes on: call terminal_wait again. Many clients drop a call after 60 s.", waitDefault)
				if method.Name != "terminal.wait" {
					description = "With wait: s" + description[1:]
				}
				param.Schema = map[string]any{"type": []string{"number", "null"}, "description": description}
			case method.Name == "machine.exec" && param.Name == "input":
				param.Schema = map[string]any{"type": []string{"string", "null"}, "description": "Text for its stdin. Without it, stdin is closed."}
			case method.Name == "file.write" && param.Name == "data":
				param.Name = "text"
				param.Schema = map[string]any{"type": "string", "description": "The whole new content, as text."}
			case method.Name == "terminal.put" && param.Name == "data":
				properties["text"] = map[string]any{"type": []string{"string", "null"}, "description": "The content of a text file. Give exactly one of text or base64."}
				properties["base64"] = map[string]any{"type": []string{"string", "null"}, "description": "The content of a binary file, as base64 without line breaks. Give exactly one of text or base64."}
				continue
			}
			herdr.RewriteRefs(param.Schema, componentPrefix, requestPrefix)
			properties[param.Name] = param.Schema
			if param.Required {
				required = append(required, param.Name)
			}
		}
		if method.Name == "terminal.list" {
			properties["full"] = map[string]any{"type": "boolean", "default": false, "description": "Every field of every terminal, as terminal_get gives them."}
		}
		if method.Name == "terminal.run" {
			properties["task"] = map[string]any{"type": []string{"string", "null"}, "description": "The agent's first message. A template gets it after its own text; any other program gets it once it reports idle within 45 s, only without wait. With on, put a template's task in argv instead. Check first_message.sent: true = typed, false = not typed, null = unknown (such as a send held while a person types), so read the screen before resending."}
		}
		input := map[string]any{"type": "object", "properties": properties}
		if len(required) > 0 {
			input["required"] = required
		}
		// The dot keeps these apart from component names, which have none.
		name := "params." + method.Name
		definitions[name] = input
		variants = append(variants, map[string]any{"properties": map[string]any{
			"method": map[string]any{"const": method.Name},
			"params": map[string]any{"$ref": requestPrefix + name},
		}})
		descriptions[method.Name] = method.Description
	}

	request, err := json.Marshal(map[string]any{"oneOf": variants, "$defs": definitions})
	if err != nil {
		return nil, nil, fmt.Errorf("encode hc schema: %w", err)
	}
	return &herdr.Schema{
		Protocol:     generation,
		Schemas:      map[string]json.RawMessage{"request": request},
		Digest:       fmt.Sprintf("sha256:%x", sha256.Sum256(data)),
		Descriptions: descriptions,
	}, takesCaller, nil
}
