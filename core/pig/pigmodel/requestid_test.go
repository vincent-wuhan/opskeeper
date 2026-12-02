package pigmodel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vincent-wuhan/opskeeper/core/domain"
)

// request_id exposure tests (ai-session-audit tasks 1.3 front half, D1).
//
// The rule the spec pins: the stored id MUST be the provider's own, and
// absence stays absence ("provider 未给时留空，不猜测"). Each case here
// drives a real adapter against a fixture whose id field is distinctive,
// so a value that arrived by any path other than the provider's stream is
// caught by the assertion — there is no "close enough" id.

// sseWithID returns an SSE fixture whose provider id field is set to want.
// Each family reads its id from a different frame, so each gets its own
// fixture rather than a shared one.
func sseWithID(t *testing.T, id domain.ProviderID, want string) string {
	t.Helper()
	switch id {
	case domain.ProviderOpenAI:
		// The adapter reads chunk.id on every chunk; one chunk with the id
		// and one terminating chunk with usage is the smoke shape.
		return `data: {"id":"` + want + `","choices":[{"delta":{"content":"hello"},"finish_reason":null}]}

data: {"id":"` + want + `","choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}

data: [DONE]

`
	case domain.ProviderAnthropic:
		// The adapter reads message_start's message.id.
		return "event: message_start\n" +
			"data: {\"type\":\"message_start\",\"message\":{\"id\":\"" + want + "\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n" +
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n" +
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	case domain.ProviderGemini:
		// The adapter reads the SSE envelope's responseId.
		return "data: {\"responseId\":\"" + want + "\",\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello\"}]}}]}\n\n" +
			"data: {\"candidates\":[{\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":1,\"candidatesTokenCount\":1,\"totalTokenCount\":2}}\n\n"
	default:
		t.Fatalf("no id-carrying fixture for provider %q", id)
		return ""
	}
}

// TestReplyRequestIDPerProvider drives all three wire families and asserts
// the settled reply carries the provider's id.
func TestReplyRequestIDPerProvider(t *testing.T) {
	for _, tc := range []struct {
		id   domain.ProviderID
		want string
	}{
		{domain.ProviderOpenAI, "chatcmpl-req-42"},
		{domain.ProviderAnthropic, "msg_req_anthropic_7"},
		{domain.ProviderGemini, "gemini-resp-9"},
	} {
		t.Run(string(tc.id), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(sseWithID(t, tc.id, tc.want)))
			}))
			defer srv.Close()

			src := NewStaticSource(map[domain.ProviderID]ProviderConfig{
				tc.id: configuredProvider(tc.id, srv.URL),
			}, tc.id)
			reg := NewRegistry(src)
			model, opts, err := reg.Model(context.Background(), domain.ModelSelection{
				Provider: tc.id, Model: configuredProvider(tc.id, srv.URL).DefaultModel,
			})
			if err != nil {
				t.Fatalf("Model: %v", err)
			}
			msg := streamOneTurn(t, model, opts)

			if got := ReplyRequestID(msg); got != tc.want {
				t.Fatalf("ReplyRequestID = %q, want the provider's own %q", got, tc.want)
			}
		})
	}
}

// TestReplyRequestIDEmptyWhenProviderGivesNone pins the honest-empty rule:
// a stream with no id field must settle to "" (the stored NULL), never to
// a derived or zero-value stand-in.
func TestReplyRequestIDEmptyWhenProviderGivesNone(t *testing.T) {
	// An OpenAI-compatible stream whose chunks carry no id at all.
	const noID = `data: {"choices":[{"delta":{"content":"hello"},"finish_reason":null}]}

data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}

data: [DONE]

`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(noID))
	}))
	defer srv.Close()

	src := NewStaticSource(map[domain.ProviderID]ProviderConfig{
		domain.ProviderOpenAI: configuredProvider(domain.ProviderOpenAI, srv.URL),
	}, domain.ProviderOpenAI)
	reg := NewRegistry(src)
	cfg := configuredProvider(domain.ProviderOpenAI, srv.URL)
	model, opts, err := reg.Model(context.Background(), domain.ModelSelection{
		Provider: domain.ProviderOpenAI, Model: cfg.DefaultModel,
	})
	if err != nil {
		t.Fatalf("Model: %v", err)
	}
	msg := streamOneTurn(t, model, opts)
	if got := ReplyRequestID(msg); got != "" {
		t.Fatalf("ReplyRequestID = %q, want empty when the provider sent no id", got)
	}
}

// TestReplyRequestIDNilSafe is the accessor's contract at the edges: a nil
// message (the error-path shape every caller checks for) reads as empty.
func TestReplyRequestIDNilSafe(t *testing.T) {
	if got := ReplyRequestID(nil); got != "" {
		t.Fatalf("ReplyRequestID(nil) = %q, want empty", got)
	}
}
