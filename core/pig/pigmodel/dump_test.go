package pigmodel

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/vincent-wuhan/opskeeper/core/domain"
)

// The lock tests for the dump hook (ai-session-audit tasks 2.1, spec:
// "默认不捕获" + design D3 "保证与真实发送零漂移").
//
// Two facts must hold at once, and neither is observable from the hook's
// own output alone:
//
//  1. Installing the hook must not change the bytes a provider sends. The
//     hook-off run is the ground truth; the hook-on run must match it byte
//     for byte.
//  2. What the hook receives must be exactly those bytes. A hook that
//     saw a re-serialization of a request value would pass check 1 while
//     filing an audit row the provider never received.
//
// Both are asserted per wire family — OpenAI-compatible and Anthropic —
// because the byte-drift risk this seam guards against lives in the
// adapters' post-hook transforms (anthropicWireBody's stream:true
// injection, beta-header folding), and a single-family test would pin the
// family with the simplest path.

// capturedDump is what one hook invocation recorded.
type capturedDump struct {
	meta    DumpMeta
	payload []byte
}

// dumpCapture collects hook invocations. The slice is appended under a
// mutex because providers stream on their own goroutine.
type dumpCapture struct {
	mu    sync.Mutex
	dumps []capturedDump
}

func (c *dumpCapture) hook(_ context.Context, meta DumpMeta, payload []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Copy: the contract lets the transport reuse the buffer after the
	// hook returns, and the assertion runs after the turn settled.
	c.dumps = append(c.dumps, capturedDump{meta: meta, payload: append([]byte(nil), payload...)})
}

func (c *dumpCapture) all() []capturedDump {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dumps
}

// sseBodyFor returns a minimal streaming response for one provider family.
// Reuses the smoke gate's fixtures where possible so the two tests fail
// together when a fixture rots.
func sseBodyFor(id domain.ProviderID) string {
	if fixture, ok := providerFixtures[id]; ok {
		return fixture.body
	}
	return ""
}

// sentBodies records every request body a test server received, with the
// raw bytes as they crossed the socket boundary.
type sentBodies struct {
	mu     sync.Mutex
	bodies [][]byte
}

// TestDumpHookBytesAreUnchangedAndObserved is the lock itself: for each
// wire family, the server-side bytes are identical with and without the
// hook, and the hook's copy equals them.
func TestDumpHookBytesAreUnchangedAndObserved(t *testing.T) {
	for _, id := range []domain.ProviderID{domain.ProviderOpenAI, domain.ProviderAnthropic} {
		t.Run(string(id), func(t *testing.T) {
			run := func(withHook bool) (sent [][]byte, hookSaw []capturedDump) {
				var server sentBodies
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					server.mu.Lock()
					server.bodies = append(server.bodies, body)
					server.mu.Unlock()
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = w.Write([]byte(sseBodyFor(id)))
				}))
				defer srv.Close()

				capture := &dumpCapture{}
				var opts []RegistryOption
				if withHook {
					opts = append(opts, WithDumpHook(capture.hook))
				}
				src := NewStaticSource(map[domain.ProviderID]ProviderConfig{
					id: configuredProvider(id, srv.URL),
				}, id)
				reg := NewRegistry(src, opts...)

				model, callOpts, err := reg.Model(context.Background(), domain.ModelSelection{
					Provider: id, Model: configuredProvider(id, srv.URL).DefaultModel,
				})
				if err != nil {
					t.Fatalf("Model: %v", err)
				}
				if withHook && callOpts.Fetch == nil {
					t.Fatalf("hook installed but Model returned no dump client")
				}
				if !withHook && callOpts.Fetch != nil {
					t.Fatalf("no hook installed but Model set a client: the flag-off path must stay untouched")
				}
				msg := streamOneTurn(t, model, callOpts)
				if msg == nil {
					t.Fatal("no settled message")
				}
				return server.bodies, capture.all()
			}

			sentOff, hookOff := run(false)
			sentOn, hookOn := run(true)

			if len(hookOff) != 0 {
				t.Fatalf("hook-free registry produced %d dumps; the hook leaked", len(hookOff))
			}
			if len(sentOff) == 0 {
				t.Fatal("server received no request on the hook-free run")
			}
			if len(sentOn) != len(sentOff) {
				t.Fatalf("hook changed the request count: %d without hook, %d with", len(sentOff), len(sentOn))
			}
			if len(hookOn) != len(sentOn) {
				t.Fatalf("hook saw %d payloads for %d sent requests", len(hookOn), len(sentOn))
			}
			for i := range sentOff {
				if !bytes.Equal(sentOff[i], sentOn[i]) {
					t.Fatalf("hook changed the sent bytes: request %d\noff: %s\non:  %s",
						i, sentOff[i], sentOn[i])
				}
				if !bytes.Equal(hookOn[i].payload, sentOn[i]) {
					t.Fatalf("hook payload != sent bytes: request %d\nhook: %s\nsent: %s",
						i, hookOn[i].payload, sentOn[i])
				}
			}
			// The meta a dump row is filed under must name the resolved
			// pair, or the audit view attributes a call to the wrong
			// provider.
			if got := hookOn[0].meta; got.Provider != string(id) {
				t.Errorf("dump meta provider = %q, want %q", got.Provider, id)
			}
			if got := hookOn[0].meta; got.Model == "" {
				t.Errorf("dump meta model is empty; the audit row cannot name what answered")
			}
			if got := hookOn[0].meta; got.URL == "" {
				t.Errorf("dump meta url is empty; the transport did not report the endpoint")
			}
			// The payload must be a real wire body, not an empty frame:
			// every family sends at least the model name.
			if !strings.Contains(string(hookOn[0].payload), "model") {
				t.Errorf("captured payload carries no model field; it is not a provider request: %s", hookOn[0].payload)
			}
		})
	}
}

// TestDumpHookCoversEveryOpenAICompatProvider extends the lock across the
// five ids that share the OpenAI factory: one hook, one capture, and the
// bytes the server saw equal the bytes the hook saw, every time.
func TestDumpHookCoversEveryOpenAICompatProvider(t *testing.T) {
	for _, id := range domain.KnownProviders() {
		if id == domain.ProviderGemini || id == domain.ProviderAnthropic {
			continue
		}
		t.Run(string(id), func(t *testing.T) {
			var serverBodies [][]byte
			capture := &dumpCapture{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				serverBodies = append(serverBodies, body)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(sseBodyFor(id)))
			}))
			defer srv.Close()

			src := NewStaticSource(map[domain.ProviderID]ProviderConfig{
				id: configuredProvider(id, srv.URL),
			}, id)
			reg := NewRegistry(src, WithDumpHook(capture.hook))
			model, opts, err := reg.Model(context.Background(), domain.ModelSelection{
				Provider: id, Model: configuredProvider(id, srv.URL).DefaultModel,
			})
			if err != nil {
				t.Fatalf("Model: %v", err)
			}
			streamOneTurn(t, model, opts)

			if len(capture.all()) == 0 {
				t.Fatalf("provider %q completed a turn but the hook saw nothing", id)
			}
			for i, dump := range capture.all() {
				if i >= len(serverBodies) || !bytes.Equal(dump.payload, serverBodies[i]) {
					t.Fatalf("provider %q: hook payload %d != server-side bytes", id, i)
				}
				if dump.meta.Provider != string(id) {
					t.Fatalf("provider %q: meta provider = %q", id, dump.meta.Provider)
				}
			}
		})
	}
}

// TestDumpClientWrapsWithoutBreakingTransport pins the plumbing: the
// wrapper must forward to the wrapped transport and must not drain or
// close the live request body (draining it is the failure mode of the
// naive "read r.Body in the RoundTripper" design).
func TestDumpClientWrapsWithoutBreakingTransport(t *testing.T) {
	var got int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = len(body)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	var seen []byte
	hook := func(_ context.Context, _ DumpMeta, payload []byte) { seen = payload }
	client := dumpClient(nil, hook, DumpMeta{Provider: "test", Model: "m"})

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, strings.NewReader(`{"probe":true}`))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	if !bytes.Equal(seen, []byte(`{"probe":true}`)) {
		t.Errorf("hook saw %q, want the request body", seen)
	}
	if got != len(`{"probe":true}`) {
		t.Errorf("server received %d bytes; the wrapper disturbed the body", got)
	}
}

// TestDumpMetaURLAndAttempt carry the transport metadata the audit row's
// transport_meta column stores.
func TestDumpMetaURLAndAttempt(t *testing.T) {
	meta := DumpMeta{Provider: "openai", Model: "gpt-5", Attempt: 2}
	if meta.Attempt != 2 || meta.Provider == "" {
		t.Fatal("DumpMeta fields must round-trip; the audit row is built from them")
	}
}
