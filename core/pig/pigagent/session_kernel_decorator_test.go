package pigagent

import (
	"context"
	"net/http"
	"testing"

	"github.com/MichaelKinsy/PiG/ai"
)

// The helper's branching is the flag-off contract and the compose rule in
// miniature; these tests pin it without a live runtime.

func TestStreamOptionsDecoratorNilWhenRegistryHasNoHook(t *testing.T) {
	k := &SessionKernel{}
	got := k.streamOptionsDecorator(ai.StreamOptions{})
	if got != nil {
		t.Fatal("resolver without Fetch must yield a nil decorator: flag off means the session path is untouched")
	}
}

func TestStreamOptionsDecoratorInstallsFetch(t *testing.T) {
	k := &SessionKernel{}
	want := &http.Client{}
	got := k.streamOptionsDecorator(ai.StreamOptions{Fetch: want})
	if got == nil {
		t.Fatal("resolver with Fetch must yield a decorator")
	}
	out, err := got(context.Background(), &ai.Model{}, ai.StreamOptions{})
	if err != nil {
		t.Fatalf("decorate: %v", err)
	}
	if out.Fetch != want {
		t.Fatal("decorated options lost the resolver's Fetch")
	}
}

func TestStreamOptionsDecoratorComposesWithHostDecorator(t *testing.T) {
	k := &SessionKernel{}
	resolverFetch := &http.Client{}
	hostRan := false
	k.opts.StreamOptionsDecorator = func(_ context.Context, _ *ai.Model, options ai.StreamOptions) (ai.StreamOptions, error) {
		hostRan = true
		options.Headers = ai.ProviderHeaders{"x-host": ai.ProviderHeader("1")}
		return options, nil
	}
	got := k.streamOptionsDecorator(ai.StreamOptions{Fetch: resolverFetch})
	out, err := got(context.Background(), &ai.Model{}, ai.StreamOptions{})
	if err != nil {
		t.Fatalf("decorate: %v", err)
	}
	if !hostRan {
		t.Fatal("host decorator never ran")
	}
	if out.Fetch != resolverFetch {
		t.Fatal("host decorator lost the resolver's Fetch")
	}
	if out.Headers["x-host"] == nil || *out.Headers["x-host"] != "1" {
		t.Fatal("host decorator's own changes were dropped")
	}
}
