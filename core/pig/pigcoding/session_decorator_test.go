package pigcoding_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MichaelKinsy/PiG/ai"
	"github.com/vincent-wuhan/opskeeper/core/domain"

	"github.com/vincent-wuhan/opskeeper/core/pig/pigcoding"
	pigmodel "github.com/vincent-wuhan/opskeeper/core/pig/pigmodel"
)

// The tests here pin the ai-session-audit 5.2 fix: the PiG SDK session loop
// assembles its own StreamOptions and never set Fetch, so a dump transport
// installed on it was silently absent from every chat-session provider call
// (ai_call_dumps stayed at zero with the flag on). The fix is the
// Start.StreamOptionsDecorator seam, installed through the session agent's
// SetStreamFunction overlay. These tests drive that seam over a REAL
// OpenAI-compatible provider — the faux provider never touches the wire, so
// a transport assertion against it would prove nothing.

// countingRoundTripper records how many provider requests flowed through it.
// One hit per provider call is the contract; zero is the bug.
type countingRoundTripper struct{ hits atomic.Int64 }

func (t *countingRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	t.hits.Add(1)
	return http.DefaultTransport.RoundTrip(r)
}

// sseFor returns a minimal OpenAI-compatible streaming reply. The body need
// not survive the provider's full parse: the turn may end early — what the
// test asserts is that requests left through the counted transport.
func sseFor() string {
	return strings.Join([]string{
		"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}",
		"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}",
		"data: [DONE]",
		"",
	}, "\n")
}

func decoratedSessionModel(t *testing.T, srvURL string, transport http.RoundTripper) (*ai.Model, func(context.Context, *ai.Model, ai.StreamOptions) (ai.StreamOptions, error)) {
	t.Helper()
	src := pigmodel.NewStaticSource(map[domain.ProviderID]pigmodel.ProviderConfig{
		domain.ProviderOpenAI: {
			ID:           "openai",
			APIKey:       "sk-test",
			BaseURL:      srvURL,
			Models:       []string{"test-model"},
			DefaultModel: "test-model",
		},
	}, domain.ProviderOpenAI)
	reg := pigmodel.NewRegistry(src)

	model, callOpts, err := reg.Model(context.Background(), domain.ModelSelection{
		Provider: domain.ProviderOpenAI,
		Model:    "test-model",
	})
	if err != nil {
		t.Fatalf("Registry.Model: %v", err)
	}
	var decorate func(context.Context, *ai.Model, ai.StreamOptions) (ai.StreamOptions, error)
	if callOpts.Fetch != nil {
		fetch := callOpts.Fetch
		decorate = func(_ context.Context, _ *ai.Model, options ai.StreamOptions) (ai.StreamOptions, error) {
			if options.Fetch == nil {
				options.Fetch = fetch
			}
			return options, nil
		}
	} else {
		decorate = func(_ context.Context, _ *ai.Model, options ai.StreamOptions) (ai.StreamOptions, error) {
			if options.Fetch == nil {
				options.Fetch = &http.Client{Transport: transport}
			}
			return options, nil
		}
	}
	return model, decorate
}

func TestStreamOptionsDecoratorReachesProviderRequests(t *testing.T) {
	transport := &countingRoundTripper{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseFor()))
	}))
	defer srv.Close()

	withFauxProvider(t)
	rt := newRuntime(t)

	model, decorate := decoratedSessionModel(t, srv.URL, transport)

	sess, err := rt.Start(pigcoding.Start{
		Model:                  model,
		SystemPrompt:           "test",
		SkipBuiltinTools:       true,
		NoSession:              true,
		StreamOptionsDecorator: decorate,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = sess.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// The turn may fail against the stub reply; the assertion is that
	// provider calls flowed through the decorated options.
	_, _ = sess.Send(ctx, "ping")

	if transport.hits.Load() == 0 {
		t.Fatal("decorated options never reached a provider HTTP call: Fetch was stripped or ignored on the session path")
	}
}

// TestStreamOptionsDecoratorNilKeepsStockPath pins the flag-off contract: no
// decorator wired, the session settles a turn exactly as pre-audit builds
// did — the overlay's absence must not change the path.
func TestStreamOptionsDecoratorNilKeepsStockPath(t *testing.T) {
	withFauxProvider(t)
	rt := newRuntime(t)
	registerFaux(t, rt)
	model, err := rt.BuildModel("test-faux/faux-1")
	if err != nil {
		t.Fatalf("BuildModel: %v", err)
	}

	sess, err := rt.Start(pigcoding.Start{
		Model:            model,
		SystemPrompt:     "You are a concise assistant.",
		SkipBuiltinTools: true,
		NoSession:        true,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = sess.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := sess.Send(ctx, "What is 1 + 1?"); err != nil {
		t.Fatalf("Send without decorator: %v", err)
	}
}
