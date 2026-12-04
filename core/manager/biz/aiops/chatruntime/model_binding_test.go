package chatruntime

import (
	"context"
	"testing"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/llm"
	"github.com/vincent-wuhan/opskeeper/core/domain"
)

// spawnSelection runs a sync SpawnWorker against a persona whose
// binding is provider/model and returns the Selection the kernel saw.
// ctxProvider/ctxModel simulate the coordinator's inherited choice
// (what SpawnWorker stamps into ctx at the SpawnWorker boundary).
func spawnSelection(t *testing.T, provider, model, ctxProvider, ctxModel string) domain.ModelSelection {
	t.Helper()
	scripted := newScriptedKernel("worker-result")
	store, parentID := newSeededRuntimeStore(t, 7)
	reg := NewAgentRegistry()
	reg.Add(&Agent{
		Name:        "investigator",
		Description: "test agent",
		WhenToUse:   "test",
		Provider:    provider,
		Model:       model,
	})
	rt, err := NewRuntime(Config{
		Sessions:      store,
		Kernel:        scripted,
		ToolBag:       nil,
		AgentRegistry: reg,
		MaxIterations: 3,
	})
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	// SpawnWorker stamps req.Provider/req.Model into the worker ctx
	// itself (worker.go:381), so passing them on the request is all it
	// takes to simulate the coordinator's inherited choice.
	w, err := rt.SpawnWorker(context.Background(), SpawnRequest{
		AgentName:     "investigator",
		Prompt:        "diagnose",
		ParentSession: parentID,
		Provider:      ctxProvider,
		Model:         ctxModel,
	})
	if err != nil || w == nil {
		t.Fatalf("SpawnWorker: %v / %v", w, err)
	}
	return scripted.lastRequest(t).Selection
}

type fakeBindingCatalog struct {
	providers []llm.ProviderInfo
}

func (f *fakeBindingCatalog) Providers() []llm.ProviderInfo { return f.providers }

func bindingCatalog() *fakeBindingCatalog {
	return &fakeBindingCatalog{providers: []llm.ProviderInfo{
		{ID: "deepseek", Label: "DeepSeek", Model: "deepseek-chat", Models: []string{"deepseek-chat", "deepseek-reasoner"}},
		{ID: "zhipu", Label: "Zhipu", Model: "glm-5.4", Models: []string{"glm-5.4"}},
	}}
}

func TestResolvePersonaBindingBothEmpty(t *testing.T) {
	res := ResolvePersonaBinding(bindingCatalog(), "ag", "agents/ag.md", "", "")
	if res.Provider != "" || res.Model != "" || res.Warning != nil {
		t.Fatalf("empty binding resolved to %+v, want zero value", res)
	}
}

func TestResolvePersonaBindingFullPair(t *testing.T) {
	res := ResolvePersonaBinding(bindingCatalog(), "ag", "agents/ag.md", "deepseek", "deepseek-reasoner")
	if res.Provider != "deepseek" || res.Model != "deepseek-reasoner" {
		t.Fatalf("res = %+v, want deepseek/deepseek-reasoner", res)
	}
	if res.Warning != nil {
		t.Fatalf("unexpected warning: %s", res.Warning.Reason)
	}
}

func TestResolvePersonaBindingModelOnlyKept(t *testing.T) {
	res := ResolvePersonaBinding(bindingCatalog(), "ag", "agents/ag.md", "", "glm-5.4")
	if res.Provider != "" || res.Model != "glm-5.4" || res.Warning != nil {
		t.Fatalf("res = %+v, want model-only passthrough", res)
	}
}

func TestResolvePersonaBindingProviderOnlyKept(t *testing.T) {
	res := ResolvePersonaBinding(bindingCatalog(), "ag", "agents/ag.md", "zhipu", "")
	if res.Provider != "zhipu" || res.Model != "" || res.Warning != nil {
		t.Fatalf("res = %+v, want provider-only passthrough", res)
	}
}

func TestResolvePersonaBindingUnknownProviderDegrades(t *testing.T) {
	res := ResolvePersonaBinding(bindingCatalog(), "ag", "agents/ag.md", "nonexistent", "some-model")
	if res.Provider != "" || res.Model != "" {
		t.Fatalf("res = %+v, want fully degraded binding", res)
	}
	if res.Warning == nil || res.Warning.Code != "model_binding_unresolved" {
		t.Fatalf("warning = %+v, want model_binding_unresolved", res.Warning)
	}
	if res.Warning.Path != "agents/ag.md" {
		t.Fatalf("warning path = %q, want agents/ag.md", res.Warning.Path)
	}
}

func TestResolvePersonaBindingUnofferedModelDropsModelKeepsProvider(t *testing.T) {
	res := ResolvePersonaBinding(bindingCatalog(), "ag", "agents/ag.md", "deepseek", "not-a-slug")
	if res.Provider != "deepseek" || res.Model != "" {
		t.Fatalf("res = %+v, want provider kept, model dropped", res)
	}
	if res.Warning == nil || res.Warning.Code != "model_binding_unresolved" {
		t.Fatalf("warning = %+v, want model_binding_unresolved", res.Warning)
	}
}

func TestResolvePersonaBindingNilCatalogPassesThrough(t *testing.T) {
	res := ResolvePersonaBinding(nil, "ag", "agents/ag.md", "anything", "whatever")
	if res.Provider != "anything" || res.Model != "whatever" || res.Warning != nil {
		t.Fatalf("res = %+v, want verbatim passthrough on nil catalog", res)
	}
}

func TestResolvePersonaBindingTrimsWhitespace(t *testing.T) {
	res := ResolvePersonaBinding(bindingCatalog(), "ag", "agents/ag.md", " deepseek ", " deepseek-chat ")
	if res.Provider != "deepseek" || res.Model != "deepseek-chat" {
		t.Fatalf("res = %+v, want trimmed deepseek/deepseek-chat", res)
	}
}

// --- spawn override semantics (per-role-model-routing, 3-level
// fallback: persona binding > inherited choice > global default) ---

func TestSpawnPersonaBindingOverridesBoth(t *testing.T) {
	sel := spawnSelection(t, "deepseek", "deepseek-chat", "zhipu", "glm-5.4")
	if sel.Provider != "deepseek" || sel.Model != "deepseek-chat" {
		t.Fatalf("sel = %+v, want deepseek/deepseek-chat (persona wins)", sel)
	}
}

func TestSpawnUnboundPersonaInherits(t *testing.T) {
	sel := spawnSelection(t, "", "", "zhipu", "glm-5.4")
	if sel.Provider != "zhipu" || sel.Model != "glm-5.4" {
		t.Fatalf("sel = %+v, want zhipu/glm-5.4 (inherited)", sel)
	}
}

func TestSpawnModelOnlyBindingKeepsInheritedProvider(t *testing.T) {
	sel := spawnSelection(t, "", "glm-5.4", "zhipu", "glm-5.4")
	if sel.Provider != "zhipu" || sel.Model != "glm-5.4" {
		t.Fatalf("sel = %+v, want zhipu/glm-5.4 (model overridden, provider inherited)", sel)
	}
}

func TestSpawnProviderOnlyBindingOverridesProvider(t *testing.T) {
	sel := spawnSelection(t, "zhipu", "", "zhipu", "glm-5.4")
	if sel.Provider != "zhipu" || sel.Model != "glm-5.4" {
		t.Fatalf("sel = %+v, want zhipu/glm-5.4 (provider bound, model inherited)", sel)
	}
}
