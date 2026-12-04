// dump.go is the seam the ai-session-audit change captures wire payloads
// through (openspec/changes/ai-session-audit, design D3).
//
// The problem it solves is precision of the audit record. The natural-looking
// place to capture "what we asked the provider" is next to the caller — but
// what the caller holds at that point is a pigmodel.Request, and the request
// a provider actually sends is that request after three transformations the
// caller never sees: ai.NormalizeContext's transcript normalization, the
// provider adapter's native shape (OpenAI chat.completions vs Anthropic
// messages vs Gemini generateContent), and the provider's own option mapping
// (cache keys, stream flags, beta headers, sampling merge). Capturing before
// any of those would file a payload the provider never received, and an
// audit row that differs from the wire is worse than no row: it teaches the
// operator to distrust the drawer.
//
// So the capture point is the outermost transport wrapper, one RoundTrip
// below PiG's provider adapters. The hook receives the request body at the
// moment it enters the HTTP layer — the bytes that go on the wire, after
// every transformation above, and not a reconstruction of them.
//
// # Why a caller-owned http.Client and not StreamOptions.OnPayload
//
// PiG's StreamOptions already ships a payload hook (OnPayload), and the
// obvious design is "install it via Request.Tune". Two upstream facts make
// it unusable for a byte-exact dump:
//
//   - The hook runs on the payload *value*, before serialization — and for
//     Anthropic the body written to the socket is not the serialization of
//     that value: the adapter injects "stream":true and folds params.betas
//     into the anthropic-beta header only inside its wire-body step, which
//     runs after the hook. Serializing the hooked value in parallel would
//     drift from the sent bytes by exactly those fields.
//   - Merely setting OnPayload changes what a provider sends: the Google
//     adapter lowers the request through a different REST path when the
//     hook is present than when it is absent. A hook that alters the thing
//     it observes fails the spec's "hook 为 nil 时行为与字节完全不变" gate by
//     construction.
//
// A caller-owned client avoids both. StreamOptions.Fetch is an upstream
// contract: providers run it through providerHTTPClient, which preserves the
// provider's own retry and timeout policy and only replaces HTTP execution.
// The provider still serializes its own body and still calls client.Do on
// it; the transport wrapped around it observes that body at RoundTrip. No
// provider-side code path branches on whether the client was set, so the
// sent bytes are identical with and without the hook — which is what the
// lock test in dump_test.go asserts on both OpenAI-compatible and Anthropic
// adapters.
package pigmodel

import (
	"context"
	"io"
	"net/http"

	"github.com/MichaelKinsy/PiG/ai"
)

// DumpMeta describes one captured payload. Every field is what the registry
// already knows at capture time; nothing here is guessed.
type DumpMeta struct {
	// Provider is the resolved provider id (e.g. "openai", "anthropic").
	Provider string
	// Model is the resolved model slug, as the registry's Model() built it.
	Model string
	// URL is the endpoint the payload is about to be sent to.
	URL string
	// Attempt is the retry ordinal of this request within one LLM call:
	// 0 for the first attempt, 1 for the first retry, and so on. A retry
	// re-sends a payload that may differ from the original, so the ordinal
	// is what lets the audit row say which send this was. The transport
	// wrapper sees one request at a time and cannot count attempts on the
	// caller's behalf, so it reports what it was constructed with (0);
	// per-attempt capture is a wrapper-per-attempt concern and upstream's
	// retry transport sits below the boundary this type observes.
	Attempt int
}

// DumpHook observes the final wire payload of an LLM call at the send
// boundary.
//
// payload is the exact request body the transport is about to write —
// serialized by the provider adapter, transformed by every layer between
// the pigmodel.Request and the socket, and byte-identical to what the
// provider receives. The hook must not retain or mutate the slice; it
// receives a fresh copy per call, but the contract is "read it now".
//
// The hook runs on the streaming request's goroutine while the call is in
// flight, so it must be fast and must not block: a slow hook delays the
// provider request by exactly its own duration. A host that needs to do
// slow work with a payload should hand the bytes to its own goroutine.
type DumpHook func(ctx context.Context, meta DumpMeta, payload []byte)

// dumpRoundTripper is the transport wrapper the hook lives in.
//
// It reads request.GetBody() rather than buffering r.Body: GetBody returns
// the provider's serialized body again from the provider's own reader — the
// same bytes, without draining the live request. Every PiG provider
// constructs its request with http.NewRequestWithContext over a
// bytes.Reader, so GetBody is always set; when a transport does not set
// it, the hook skips that call and the request is unaffected — a missed
// dump is a gap in the audit log, a drained body is a broken call.
type dumpRoundTripper struct {
	base http.RoundTripper
	hook DumpHook
	meta DumpMeta
}

func (t *dumpRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	if t.hook != nil && request.Body != nil && request.GetBody != nil {
		if body, err := request.GetBody(); err == nil {
			if payload, err := io.ReadAll(body); err == nil {
				meta := t.meta
				meta.URL = request.URL.String()
				t.hook(request.Context(), meta, payload)
			}
		}
	}
	return t.base.RoundTrip(request)
}

// dumpClient wraps a caller-owned HTTP client whose transport observes
// payloads through hook.
//
// base may be nil: the registry's providers do not set StreamOptions.Fetch
// themselves, so the common call arrives with a nil client and the wrapper
// falls back to the default transport. When a future caller does bring one,
// its transport is wrapped rather than replaced, so TLS, proxy and
// idle-pool settings stay exactly as the caller built them. CheckRedirect
// mirrors what PiG's own providerHTTPClient does for caller-supplied
// clients: a redirect response is surfaced as-is rather than followed, so
// the audit row describes the request actually made.
func dumpClient(base *http.Client, hook DumpHook, meta DumpMeta) *http.Client {
	var inner http.RoundTripper
	if base != nil && base.Transport != nil {
		inner = base.Transport
	} else {
		inner = http.DefaultTransport
	}
	return &http.Client{
		Transport:     &dumpRoundTripper{base: inner, hook: hook, meta: meta},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// StreamOptionsDecorator lifts this registry's dump transport onto the
// provider requests of a path that assembles its own options — the PiG SDK
// session loop, which builds a fresh StreamOptions per request and would
// otherwise never carry the Fetch client Model() installs.
//
// The returned function runs after the caller's options exist and before
// they stream: it installs the transport only when absent, so a caller that
// brought its own Fetch keeps it (the same compose-not-replace rule
// dumpClient applies at Model() time). A registry without a hook returns a
// decorator that installs nothing, and a nil-field registry is the flag-off
// contract: the session path runs exactly as pre-audit builds did, byte for
// byte.
//
// The flag is consulted per call through r.dumpHook's nil-ness — the same
// live read the Completer path performs at Model() — so a capture flip is
// observed by the next session turn without a restart. The per-call read
// also keeps the decorator honest after Registry.Close-style rebuilds: it
// dereferences nothing captured.
func (r *Registry) StreamOptionsDecorator() func(ctx context.Context, model *ai.Model, options ai.StreamOptions) (ai.StreamOptions, error) {
	return func(ctx context.Context, model *ai.Model, options ai.StreamOptions) (ai.StreamOptions, error) {
		if r == nil || r.dumpHook == nil || options.Fetch != nil {
			return options, nil
		}
		options.Fetch = dumpClient(options.Fetch, r.dumpHook, DumpMeta{
			Provider: model.ProviderMeta.ProviderID,
			Model:    model.ID,
		})
		return options, nil
	}
}
