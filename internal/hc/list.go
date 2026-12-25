package hc

import (
	"encoding/json"
	"fmt"
	"strings"
)

// listed are the fields of a terminal that help choose one: hc's own short form
// (`hc ls --json`), and what else identifies it.
var listed = []string{
	"address", "name", "title", "template", "parent", "labels", "cwd",
	"state", "status", "records", "turn", "exit_code", "signal", "reason",
}

// listParams takes out full, which is the bridge's own.
func listParams(params json.RawMessage) (json.RawMessage, bool, error) {
	var args map[string]json.RawMessage
	if len(params) > 0 {
		if err := json.Unmarshal(params, &args); err != nil {
			return nil, false, err
		}
	}
	raw, given := args["full"]
	if !given {
		return params, true, nil
	}
	var full bool
	if err := json.Unmarshal(raw, &full); err != nil {
		return nil, false, fmt.Errorf("full must be true or false")
	}
	delete(args, "full")
	params, err := json.Marshal(args)
	return params, !full, err
}

// shortList keeps each terminal's listed fields as hc sent them, without empty
// ones. A null status stays: it means hc can't see the program's turns.
func shortList(result json.RawMessage) (json.RawMessage, error) {
	var list map[string]json.RawMessage
	if err := json.Unmarshal(result, &list); err != nil {
		return nil, err
	}
	var terminals []map[string]json.RawMessage
	if json.Unmarshal(list["terminals"], &terminals) != nil || terminals == nil {
		return result, nil
	}
	short := make([]map[string]json.RawMessage, len(terminals))
	for i, terminal := range terminals {
		short[i] = map[string]json.RawMessage{}
		for _, field := range listed {
			switch value := terminal[field]; string(value) {
			case "", `""`, "{}", "[]":
			case "null":
				if field == "status" {
					short[i][field] = value
				}
			default:
				short[i][field] = value
			}
		}
		// What runs in it, under hc's name for that: the app it reports, else its
		// program. The whole argv can hold an agent's task.
		var program struct {
			Argv   []string
			Status struct{ App string }
		}
		_ = json.Unmarshal(terminal["argv"], &program.Argv)
		_ = json.Unmarshal(terminal["status"], &program.Status)
		agent := program.Status.App
		if agent == "" && len(program.Argv) > 0 {
			agent = program.Argv[0][strings.LastIndexByte(program.Argv[0], '/')+1:]
		}
		if agent != "" {
			short[i]["agent"], _ = encodeResult(agent)
		}
	}
	var err error
	if list["terminals"], err = encodeResult(short); err != nil {
		return nil, err
	}
	return encodeResult(list)
}
