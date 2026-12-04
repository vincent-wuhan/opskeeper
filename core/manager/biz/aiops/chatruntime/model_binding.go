// model_binding.go resolves a persona's provider/model binding against
// the deployment's provider catalog, at load/replace time rather than
// spawn time.
//
// The load-time choice is deliberate (change per-role-model-routing,
// decision D2): a binding that names an unknown provider or an
// unoffered model degrades to "no binding" plus a LoadWarning here, so
// a configuration typo cannot turn an in-flight incident's worker
// spawn into an error. Spawn keeps zero new failure branches; the
// degraded persona simply routes like any unbound one and the warning
// (and the gallery's「跟随会话」rendering) makes the miss visible.
package chatruntime

import (
	"strings"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/llm"
)

// BindingCatalog is the narrow read surface model-binding validation
// needs. Structural, so llmpig.CatalogView satisfies it unchanged.
type BindingCatalog interface {
	Providers() []llm.ProviderInfo
}

// ResolvedBinding is a persona's model binding after validation. A
// degraded binding comes back with both fields empty and Warning
// non-nil — the caller routes it like any unbound persona.
type ResolvedBinding struct {
	Provider string
	Model    string
	// Warning is non-nil when the declared binding was dropped. Path
	// identifies the persona; Code is the stable
	// model_binding_unresolved.
	Warning *LoadWarning
}

// warnUnresolved builds the degradation warning for a dropped binding.
func warnUnresolved(path, provider, model, reason string) *LoadWarning {
	return &LoadWarning{
		Path:   path,
		Code:   "model_binding_unresolved",
		Reason: reason,
	}
}

// ResolvePersonaBinding validates a persona's declared provider/model
// against the catalog. name identifies the persona in warnings; path
// is the persona's origin (file path, or "user:<name>" for
// user-agent rows).
//
// Semantics per the spec's validation requirement:
//   - both empty → no binding, no warning (the default posture)
//   - provider set and known, model empty → provider kept; the spawn
//     path fills the provider's default model
//   - model set, provider empty → model kept; Resolve's KnownProviders
//     scan disambiguates (status quo, unchanged)
//   - provider set and unknown → both dropped, warning
//   - provider set and known but model not offered → model dropped,
//     provider kept, warning (the provider's default model serves)
func ResolvePersonaBinding(catalog BindingCatalog, name, path, provider, model string) ResolvedBinding {
	provider = strings.TrimSpace(provider)
	model = strings.TrimSpace(model)
	if provider == "" && model == "" {
		return ResolvedBinding{}
	}
	if catalog == nil {
		// No catalog wired: keep the declared values rather than drop
		// them. An assembly without a catalog resolves bindings the
		// same way it resolves session picks — through Resolve's own
		// errors — and silently re-routing those to the deployment
		// default would misdirect cost with no visible trace.
		return ResolvedBinding{Provider: provider, Model: model}
	}
	if provider == "" {
		return ResolvedBinding{Model: model}
	}

	providers := catalog.Providers()
	var known *llm.ProviderInfo
	for i := range providers {
		if providers[i].ID == provider {
			known = &providers[i]
			break
		}
	}
	if known == nil {
		return ResolvedBinding{
			Warning: warnUnresolved(path, provider, model,
				"persona "+name+" declares provider "+provider+" which this deployment does not configure; binding dropped, persona routes with the inherited or default model"),
		}
	}
	if model == "" {
		return ResolvedBinding{Provider: provider}
	}
	for _, m := range known.Models {
		if m == model {
			return ResolvedBinding{Provider: provider, Model: model}
		}
	}
	return ResolvedBinding{
		Provider: provider,
		Warning: warnUnresolved(path, provider, model,
			"persona "+name+" declares model "+model+" which provider "+provider+" does not offer; model dropped, the provider's default serves"),
	}
}
