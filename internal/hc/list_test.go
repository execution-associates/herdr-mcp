package hc

import (
	"context"
	"encoding/json"
	"testing"
)

// The reported problem: an agent that lists terminals again and again got every
// field of each one.
func TestTerminalListIsShortUnlessFull(t *testing.T) {
	const (
		agent = `{"address":"t7","name":"review","title":"a <b>","argv":["/usr/bin/claude","a long task"],"cols":200,"cwd":"/app","exit_code":null,` +
			`"foreground":{"name":"node"},"labels":{"team":"x"},"parent":"t3","paste_gap_ms":null,"records":{},"state":"live","status":{"state":"working","app":"claude-code"},"submit":null,"template":null,"turn":2}`
		finished = `{"address":"box/t8","name":null,"title":"","argv":["bash"],"cwd":"/","exit_code":0,"labels":{},"reason":"exited","records":{"r":{"state":"blocked"}},"state":"finished","status":null,"turn":0}`
		list     = `{"hidden_finished":4,"machines":[{"name":"box","state":"connected"}],"terminals":[` + agent + `,` + finished + `]}`
		short    = `{"hidden_finished":4,"machines":[{"name":"box","state":"connected"}],"terminals":[` +
			`{"address":"t7","agent":"claude-code","cwd":"/app","labels":{"team":"x"},"name":"review","parent":"t3","state":"live","status":{"state":"working","app":"claude-code"},"title":"a <b>","turn":2},` +
			`{"address":"box/t8","agent":"bash","cwd":"/","exit_code":0,"reason":"exited","records":{"r":{"state":"blocked"}},"state":"finished","status":null,"turn":0}]}`
	)
	fake := fakeCore(t, greetThen(func(string) string { return `"result":` + list }))
	c := client(t, fake.socket)
	for _, test := range []struct{ params, sent, want string }{
		{"null", "null", short},
		{`{"all":true}`, `{"all":true}`, short},
		{`{"full":false,"all":true}`, `{"all":true}`, short},
		{`{"full":true}`, `{}`, list},
	} {
		got, err := c.Call(context.Background(), "terminal.list", json.RawMessage(test.params))
		if err != nil || string(got) != test.want {
			t.Errorf("%s: %s, %v, want %s", test.params, got, err, test.want)
		}
		fake.mu.Lock()
		if sent := string(fake.params); sent != test.sent {
			t.Errorf("%s: hc got %s", test.params, sent)
		}
		fake.mu.Unlock()
	}
	if _, err := c.Call(context.Background(), "terminal.list", json.RawMessage(`{"full":"yes"}`)); err == nil {
		t.Error("full took a string")
	}
}
