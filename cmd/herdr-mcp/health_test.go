package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/execution-associates/herdr-mcp/internal/hc"
	"github.com/execution-associates/herdr-mcp/internal/herdr"
	"github.com/execution-associates/herdr-mcp/internal/mcpserver"
)

// The reported problem: with no tool calls to notice, /healthz went on saying
// available after the core had stopped.
func TestHealthzAsksTheSocketEveryTime(t *testing.T) {
	const generation, protocol = 1, 20
	for name, test := range map[string]struct {
		backend  func(socket string) herdr.Backend
		protocol int
		pong     string
	}{
		"hc": {
			func(socket string) herdr.Backend { return &hc.Client{Config: hc.Config{Socket: socket}} },
			generation, `{"generation":1,"version":"test"}`,
		},
		"classic": {
			func(socket string) herdr.Backend { return &herdr.Client{SocketPath: socket} },
			protocol, `{"protocol":20,"version":"test"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Not t.TempDir: a socket path must stay under 104 bytes on macOS.
			directory, err := os.MkdirTemp("", "health")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(directory) })
			socket := filepath.Join(directory, "s.sock")
			stop := answer(t, socket, test.pong)

			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			client := test.backend(socket)
			queue := herdr.NewQueue(ctx, client, test.protocol)
			queue.Logf = func(string, ...any) {}
			queue.MarkObserved(test.protocol) // as a successful start does
			handler := healthHandler(&runtimeBundle{Server: &mcpserver.Server{}, Client: client, Queue: queue})
			available := func(ctx context.Context) bool {
				t.Helper()
				response := httptest.NewRecorder()
				handler(response, httptest.NewRequest(http.MethodGet, "/healthz", nil).WithContext(ctx))
				var body struct {
					OK    bool               `json:"ok"`
					Herdr herdr.Availability `json:"herdr"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if response.Code != http.StatusOK || !body.OK {
					t.Fatalf("the bridge itself is fine, but /healthz = %d %s", response.Code, response.Body)
				}
				return body.Herdr.Available
			}

			if !available(ctx) {
				t.Fatal("unavailable while the socket answers")
			}
			stop()
			gone, hangUp := context.WithCancel(ctx)
			hangUp()
			if !available(gone) {
				t.Fatal("a monitor that hung up was taken for an outage")
			}
			if available(ctx) {
				t.Fatal("still available after the socket stopped answering")
			}
			answer(t, socket, test.pong)
			if !available(ctx) {
				t.Fatal("still unavailable after the socket came back")
			}
		})
	}
}

// With a different core at the socket every terminal call is refused until a
// restart, so a bridge that still said ok would hide it.
func TestHealthzReportsADifferentCore(t *testing.T) {
	directory, err := os.MkdirTemp("", "health")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	socket := filepath.Join(directory, "s.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := &hc.Client{Config: hc.Config{Socket: socket}}
	queue := herdr.NewQueue(ctx, client, 1)
	queue.Logf = func(string, ...any) {}
	handler := healthHandler(&runtimeBundle{Server: &mcpserver.Server{}, Client: client, Queue: queue})
	for _, test := range []struct {
		core    string
		changed bool
	}{{"first", false}, {"second", true}, {"first", false}} {
		stop := answer(t, socket, `{"generation":1,"version":"test","core":{"id":"`+test.core+`"}}`)
		response := httptest.NewRecorder()
		handler(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		stop()
		var body struct {
			OK    bool               `json:"ok"`
			Herdr herdr.Availability `json:"herdr"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		status := http.StatusOK
		if test.changed {
			status = http.StatusServiceUnavailable
		}
		if response.Code != status || body.OK == test.changed || !body.Herdr.Available || body.Herdr.CoreChanged != test.changed {
			t.Fatalf("core %s: %d %s", test.core, response.Code, response.Body)
		}
	}
}

// answer replies to every request on socket with result until stopped.
func answer(t *testing.T, socket, result string) (stop func()) {
	t.Helper()
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	stop = func() { _ = listener.Close() }
	t.Cleanup(stop)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				line, err := bufio.NewReader(conn).ReadBytes('\n')
				if err != nil {
					return
				}
				var request herdr.Request
				_ = json.Unmarshal(line, &request)
				_, _ = fmt.Fprintf(conn, `{"id":%q,"result":%s}`+"\n", request.ID, result)
			}()
		}
	}()
	return stop
}
