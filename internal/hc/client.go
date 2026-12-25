package hc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/execution-associates/herdr-mcp/internal/herdr"
)

// generation is the hc protocol this client speaks.
const generation = 1

// personBudget covers a call hc puts no total limit on: one that types is held
// while a person is typing, and a terminal.put to another machine goes in
// pieces, each bounded (remote/put.rs).
const personBudget = 15 * time.Minute

// waitDefault is how many seconds a wait takes unless told otherwise. hc's own
// 180 outlasts the 60 s after which many MCP clients drop a call, and the answer
// with it. Ending early costs little: hc keeps the turn for the next wait.
const waitDefault = 50

// Client makes one JSON-RPC call per connection: hc answers a plain connection
// one call at a time, so sharing one would queue a send behind a wait.
type Client struct {
	Config Config
	// Caller is sent with methods in TakesCaller. Empty sends none.
	Caller      string
	TakesCaller map[string]bool
	// Folder is where calls for this machine start, as in the hc command: hc's API
	// starts them in the core's folder. Empty leaves that alone.
	Folder string
	// MaxOutput is how many bytes of a program's or file's text one result holds.
	// Zero is no limit.
	MaxOutput int
	// CallTimeout overrides the per-method budget, for tests.
	CallTimeout func(method string, params json.RawMessage) time.Duration
	sequence    atomic.Uint64
	coreOnce    sync.Once
	coreID      string
	coreChanged atomic.Bool
}

// Socket is the path this client dials.
func (c *Client) Socket() string { return c.Config.Socket }

// CoreChanged reports whether the last core to answer is not the first one, so
// that terminal calls are refused.
func (c *Client) CoreChanged() bool { return c.coreChanged.Load() }

// Call runs one hc method. A *herdr.UnavailableError means the request was not
// sent; any failure after sending leaves its outcome unknown.
func (c *Client) Call(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	if method == "terminal.run" {
		var args map[string]json.RawMessage
		if json.Unmarshal(params, &args) == nil && args["task"] != nil {
			return c.runTask(ctx, args)
		}
	}
	return c.call(ctx, method, params)
}

func (c *Client) call(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	params, err := textParams(method, params)
	if err != nil {
		return nil, err
	}
	short := false
	if method == "terminal.list" {
		if params, short, err = listParams(params); err != nil {
			return nil, err
		}
	}
	if c.Caller != "" && c.TakesCaller[method] {
		if params, err = withCaller(params, c.Caller); err != nil {
			return nil, fmt.Errorf("add caller to %s: %w", method, err)
		}
	}

	if c.Folder != "" && startsInFolder[method] {
		if params, err = withFolder(params, c.Folder); err != nil {
			return nil, fmt.Errorf("add cwd to %s: %w", method, err)
		}
	}

	params = withWaitDefault(method, params)

	budget := c.budget(method, params)
	started := time.Now()
	conn, _, changed, err := c.connect(ctx, started.Add(budget))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if changed && strings.HasPrefix(method, "terminal.") {
		return nil, c.differentCore()
	}
	stopCancel := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopCancel()

	result, err := c.exchange(conn, method, params, func(err error) error {
		return herdr.CallFailure(ctx, method, time.Since(started), budget, err)
	})
	var refused *herdr.APIError
	if err != nil && !errors.As(err, &refused) {
		return nil, fmt.Errorf("%w; the outcome is unknown: it may have run, so check before retrying", err)
	}
	if err != nil {
		return nil, err
	}
	if method == "machine.exec" {
		return execResult(result, c.MaxOutput)
	}
	if short {
		return shortList(result)
	}
	return limitText(method, result, c.MaxOutput)
}

// Ping is a hello: it reports the core's version and protocol generation.
func (c *Client) Ping(ctx context.Context) (version string, protocol int, err error) {
	conn, version, _, err := c.connect(ctx, time.Now().Add(c.budget("hello", nil)))
	if err != nil {
		return "", 0, err
	}
	_ = conn.Close()
	return version, generation, nil
}

// connect dials and greets the core, leaving the connection ready for a request.
func (c *Client) connect(ctx context.Context, deadline time.Time) (net.Conn, string, bool, error) {
	conn, err := herdr.Dial(ctx, c.Config.Socket)
	if err != nil {
		return nil, "", false, err
	}
	// The context's deadline stays off the socket: a read can time out before
	// ctx.Err is set and report a budget that never elapsed. hello and Call close
	// the connection when the context ends.
	version, changed, err := c.hello(ctx, conn, deadline)
	if err != nil {
		_ = conn.Close()
		return nil, "", false, err
	}
	return conn, version, changed, nil
}

func (c *Client) hello(ctx context.Context, conn net.Conn, deadline time.Time) (string, bool, error) {
	if err := conn.SetDeadline(deadline); err != nil {
		return "", false, fmt.Errorf("set hc socket deadline: %w", err)
	}
	stopCancel := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopCancel()
	result, err := c.exchange(conn, "hello", json.RawMessage(fmt.Sprintf(`{"generation":%d}`, generation)), func(err error) error {
		return &herdr.UnavailableError{SocketPath: c.Config.Socket, Err: err}
	})
	if err != nil {
		return "", false, err
	}
	var reply struct {
		Generation int    `json:"generation"`
		Version    string `json:"version"`
		Core       struct {
			ID string `json:"id"`
		} `json:"core"`
	}
	if err := json.Unmarshal(result, &reply); err != nil {
		return "", false, fmt.Errorf("decode hello result: %w", err)
	}
	if reply.Generation != generation {
		return "", false, fmt.Errorf("hc speaks protocol generation %d, but this herdr-mcp needs %d; install versions that match", reply.Generation, generation)
	}
	c.coreOnce.Do(func() { c.coreID = reply.Core.ID })
	changed := reply.Core.ID != c.coreID
	c.coreChanged.Store(changed)
	return reply.Version, changed, nil
}

// exchange returns the core's own error as a *herdr.APIError: hc's numeric code
// is left out, and the call's outcome is known.
func (c *Client) exchange(conn net.Conn, method string, params json.RawMessage, failed func(error) error) (json.RawMessage, error) {
	request := herdr.Request{JSONRPC: "2.0", ID: fmt.Sprintf("herdr-mcp:%d", c.sequence.Add(1)), Method: method, Params: params}
	result, failure, err := herdr.Exchange(conn, request, failed)
	if err != nil || failure == nil {
		return result, err
	}
	var reply struct {
		Message string `json:"message"`
		Data    struct {
			Kind string `json:"kind"`
			Hint string `json:"hint"`
		} `json:"data"`
	}
	if json.Unmarshal(failure, &reply) != nil || reply.Message == "" {
		reply.Message = string(failure)
	}
	return nil, &herdr.APIError{Message: reply.Message, Kind: reply.Data.Kind, Hint: reply.Data.Hint}
}

func withCaller(params json.RawMessage, caller string) (json.RawMessage, error) {
	object := map[string]json.RawMessage{}
	if err := json.Unmarshal(params, &object); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(caller)
	if err != nil {
		return nil, err
	}
	object["caller"] = encoded
	return json.Marshal(object)
}

// startsInFolder are the methods with a cwd.
var startsInFolder = map[string]bool{
	"terminal.run": true, "machine.exec": true, "file.read": true, "file.write": true, "file.edit": true,
}

// withFolder does what the hc command does: cwd is folder, or relative to it,
// unless the call is for another machine, where folder means nothing.
func withFolder(params json.RawMessage, folder string) (json.RawMessage, error) {
	object := map[string]json.RawMessage{}
	if err := json.Unmarshal(params, &object); err != nil {
		return nil, err
	}
	given := func(key string) bool { return object[key] != nil && string(object[key]) != "null" }
	if given("on") {
		return params, nil
	}
	if given("cwd") {
		var cwd string
		if json.Unmarshal(object["cwd"], &cwd) != nil || filepath.IsAbs(cwd) {
			return params, nil // a wrong type is for the core to refuse
		}
		folder = filepath.Join(folder, cwd)
	}
	encoded, err := json.Marshal(folder)
	if err != nil {
		return nil, err
	}
	object["cwd"] = encoded
	return json.Marshal(object)
}

// withWaitDefault adds waitDefault to a call that waits for a turn and has no
// timeout, unless hc's config sets one.
func withWaitDefault(method string, params json.RawMessage) json.RawMessage {
	object := map[string]json.RawMessage{}
	if len(params) > 0 && json.Unmarshal(params, &object) != nil {
		return params // for the core to refuse
	}
	switch method {
	case "terminal.wait":
	case "terminal.run", "terminal.send":
		if string(object["wait"]) != "true" {
			return params
		}
	default:
		return params
	}
	if given := object["timeout"]; given != nil && string(given) != "null" {
		return params
	}
	// hc rereads its config on each call.
	if config, err := LoadConfig(); err != nil || config.WaitTimeoutSet {
		return params
	}
	object["timeout"] = json.RawMessage(strconv.Itoa(waitDefault))
	if encoded, err := json.Marshal(object); err == nil {
		return encoded
	}
	return params
}

// budget is how long to wait for an answer: past hc's own bound for the method,
// including dialing another machine.
func (c *Client) budget(method string, params json.RawMessage) time.Duration {
	if c.CallTimeout != nil {
		return c.CallTimeout(method, params)
	}
	var given struct {
		Timeout *float64 `json:"timeout"`
		Wait    bool     `json:"wait"`
	}
	// A wrongly typed argument is for the core to refuse.
	_ = json.Unmarshal(params, &given)
	timeout := func(fallback time.Duration) time.Duration {
		if given.Timeout != nil {
			return seconds(*given.Timeout)
		}
		return fallback
	}

	// hc rereads its timeouts on each call. The socket stays the startup one.
	config, err := LoadConfig()
	if err != nil {
		config = c.Config
	}
	budget := 2*config.MachineTimeout + 15*time.Second
	switch method {
	case "terminal.send", "terminal.keys", "terminal.put", "terminal.run":
		budget += personBudget
	}
	switch {
	case method == "terminal.wait", given.Wait && (method == "terminal.run" || method == "terminal.send"):
		budget += timeout(config.WaitTimeout)
	case method == "machine.exec":
		budget += timeout(60 * time.Second)
	case method == "terminal.interrupt":
		budget += timeout(10 * time.Second)
	}
	return budget
}

func (c *Client) differentCore() error {
	return &herdr.APIError{Message: fmt.Sprintf("nothing was sent: a different hc core now answers at %s, so IDs like t7 may mean other terminals. Ask your user to restart herdr-mcp, and don't reuse terminal IDs from before", c.Socket()), Hint: "nothing was typed"}
}
