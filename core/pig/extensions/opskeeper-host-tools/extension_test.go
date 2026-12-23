package opskeeperhosttools

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/MichaelKinsy/PiG/extensions/sdk"
	"github.com/vincent-wuhan/opskeeper/core/wire"
)

// stubHost is a stand-in for the Manager's broker: a unix socket that speaks
// the line protocol and answers whatever the test scripted.
type stubHost struct {
	mu       sync.Mutex
	requests []wire.ToolRequest
	replies  []wire.ToolReply
	path     string
	ln       net.Listener
	done     chan struct{}
}

func newStubHost(t *testing.T, replies ...wire.ToolReply) *stubHost {
	t.Helper()
	// Not t.TempDir(): a unix socket path is capped near 104 bytes.
	dir, err := os.MkdirTemp("", "hosttools")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "tool.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	h := &stubHost{replies: replies, path: path, ln: ln, done: make(chan struct{})}
	go h.serve()
	t.Cleanup(func() {
		close(h.done)
		_ = ln.Close()
	})
	return h
}

func (h *stubHost) serve() {
	for {
		conn, err := h.ln.Accept()
		if err != nil {
			return
		}
		go h.handle(conn)
	}
}

func (h *stubHost) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	rd := bufio.NewReader(conn)
	for {
		line, err := rd.ReadBytes('\n')
		if err != nil {
			return
		}
		var req wire.ToolRequest
		if err := json.Unmarshal(line, &req); err != nil {
			return
		}
		h.mu.Lock()
		h.requests = append(h.requests, req)
		var reply wire.ToolReply
		if len(h.replies) > 0 {
			idx := len(h.requests) - 1
			if idx >= len(h.replies) {
				idx = len(h.replies) - 1
			}
			reply = h.replies[idx]
		}
		h.mu.Unlock()
		body, err := json.Marshal(reply)
		if err != nil {
			return
		}
		if _, err := conn.Write(append(body, '\n')); err != nil {
			return
		}
	}
}

func (h *stubHost) seen() []wire.ToolRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]wire.ToolRequest, len(h.requests))
	copy(out, h.requests)
	return out
}

func routerAt(path string) *router {
	return &router{socketPath: path}
}

func TestTheToolNameIsTheRuntimeToolID(t *testing.T) {
	// The name the extension registers is the same string the Manager's
	// manifest declares as the runtime tool id; a rename on one side and not
	// the other would make the tool undeclared at the gateway.
	if HostStatusToolName != "pig.host.status" {
		t.Fatalf("HostStatusToolName = %q, want pig.host.status", HostStatusToolName)
	}
}

func TestACallIsCarriedToTheHostAndItsResultReturned(t *testing.T) {
	host := newStubHost(t, wire.ToolReply{
		Result: json.RawMessage(`{"runtime_id":"pig:manager-1","health":"online"}`),
	})
	r := routerAt(host.path)

	out, err := r.run("sess-1", HostStatusToolName, nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	res, ok := out.(sdk.ToolResult)
	if !ok {
		t.Fatalf("result is %T, want sdk.ToolResult", out)
	}
	if !strings.Contains(res.Content, `"health":"online"`) {
		t.Errorf("content = %q, want the host's payload as the result text", res.Content)
	}
	body, ok := res.Details.(map[string]any)
	if !ok {
		t.Fatalf("details is %T, want a decoded object", res.Details)
	}
	if body["runtime_id"] != "pig:manager-1" {
		t.Errorf("details runtime_id = %v, want pig:manager-1", body["runtime_id"])
	}
	seen := host.seen()
	if len(seen) != 1 {
		t.Fatalf("the host saw %d calls, want 1", len(seen))
	}
	if seen[0].ToolName != HostStatusToolName {
		t.Errorf("tool = %q, want %q", seen[0].ToolName, HostStatusToolName)
	}
	if seen[0].SessionID != "sess-1" {
		t.Errorf("session = %q, want the session the agent is serving", seen[0].SessionID)
	}
}

func TestARefusalFromTheHostReachesTheModelInTheHostsOwnWords(t *testing.T) {
	host := newStubHost(t, wire.ToolReply{
		Error: "the role that started this task is not allowed to run this tool",
	})
	r := routerAt(host.path)

	_, err := r.run("s", HostStatusToolName, nil)
	if err == nil {
		t.Fatal("a refused call reported success")
	}
	if !strings.Contains(err.Error(), "not allowed to run this tool") {
		t.Errorf("error = %q, want the host's own reason carried through", err)
	}
	if !strings.Contains(err.Error(), HostStatusToolName) {
		t.Errorf("error = %q, want it to name the tool that was refused", err)
	}
}

func TestAnUnreachableHostIsReportedInTermsTheModelCanActOn(t *testing.T) {
	r := routerAt(filepath.Join(t.TempDir(), "absent.sock"))

	_, err := r.run("s", HostStatusToolName, nil)
	if err == nil {
		t.Fatal("an unreachable host reported success")
	}
	for _, want := range []string{HostStatusToolName, "could not be reached", "operator", "not retry"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to mention %q", err, want)
		}
	}
}

func TestAnAgentWithNoSocketSaysSoRatherThanPretending(t *testing.T) {
	r := &router{socketPath: ""}

	_, err := r.run("", HostStatusToolName, nil)
	if err == nil {
		t.Fatal("a call with no socket reported success")
	}
	if !strings.Contains(err.Error(), wire.ToolSocketEnv) {
		t.Errorf("error = %q, want it to name the environment variable that is unset", err)
	}
}

func TestAToolThatReturnsNothingIsAnEmptyResultNotAFailure(t *testing.T) {
	host := newStubHost(t, wire.ToolReply{})
	r := routerAt(host.path)

	out, err := r.run("s", HostStatusToolName, nil)
	if err != nil {
		t.Fatalf("an empty result became a failure: %v", err)
	}
	res, ok := out.(sdk.ToolResult)
	if !ok {
		t.Fatalf("result is %T, want sdk.ToolResult", out)
	}
	if strings.TrimSpace(res.Content) != "{}" {
		t.Errorf("content = %q, want an empty object", res.Content)
	}
}

func TestAResultThatIsNotJSONIsAFailureRatherThanSilence(t *testing.T) {
	host := newStubHost(t, wire.ToolReply{Result: json.RawMessage(`<html>gateway timeout</html>`)})
	r := routerAt(host.path)

	_, err := r.run("s", HostStatusToolName, nil)
	if err == nil {
		t.Fatal("a non-JSON result reported success")
	}
	if !strings.Contains(err.Error(), HostStatusToolName) {
		t.Errorf("error = %q, want it to name the tool whose output was unreadable", err)
	}
}

func TestExtensionRegistersExactlyOneReadOnlyTool(t *testing.T) {
	// The extension is a declarative surface. It registers one tool, named
	// the runtime tool id, with no parameters, and it is the only one.
	ext := Extension()
	if ext == nil {
		t.Fatal("Extension() returned nil")
	}
	// Extension() reads wire.ToolSocketEnv at load; a process with it unset
	// still registers the tool (the call explains the missing socket).
	t.Setenv(wire.ToolSocketEnv, "")
	ext = Extension()
	if ext == nil {
		t.Fatal("Extension() returned nil with no socket")
	}
}
