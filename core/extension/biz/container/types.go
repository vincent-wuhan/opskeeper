// Package container is the plugin-package half of what used to be one
// package: the on-disk shapes OpsKeeper reads out of a third-party plugin
// container, and the loader that walks a directory and returns them.
//
// # Why it left chatruntime
//
// These types are not the chat runtime's. A `Pack` is what a `.claude-plugin`
// directory declares; a `Skill` is a SKILL.md; `LoadResult` is what a
// directory walk found. The importer that converts a container into a PiG
// package, the marketplace that distributes one, and the chat runtime that
// mounts one all need them, and the only two that could see them were in
// core/manager together with the runtime — so a module cut could not separate
// the plugin story from the AI story without dragging the runtime's type
// system along (decision 270 measured exactly that: a closed cluster of
// fourteen types, one of which was a second copy of a blast-radius enum
// core/domain already had).
//
// So the cluster moved here and chatruntime kept aliases, which is the same
// move decision 241 made for ContainerKind and LoadWarning one step earlier.
// The enum did not get an alias: `ToolDecl.Class` now uses the contract type
// directly, so the duplicate is gone rather than relocated.
//
// # What is deliberately not here
//
// `ToolClass`/`Policy` — the per-request capability gate — stayed in
// chatruntime. They decide what this turn may run, not what a plugin
// package contains, and only the runtime asks.
package container

import (
	"encoding/json"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/domain"
)

// Activation controls when a skill is mounted into the toolBag. See
// (metadata.opskeeper.activation) and
type Activation struct {
	// Mode = "always" (default) | "keyword".
	// + sealsuite chatruntime semantics.
	Mode string `yaml:"mode" json:"mode"`

	// Keywords trigger activation when Mode == "keyword". Case-insensitive
	// substring match against the user query.
	Keywords []string `yaml:"keywords" json:"keywords"`
}

// Requires expresses host-level dependencies of a skill. Matches openclaw
// SKILL.md `metadata.requires` shape. opskeeper reads this verbatim per
type Requires struct {
	// Bins lists native binaries the skill expects on PATH (e.g. ["find", "du"]).
	// They go into the sandbox process whitelist.
	Bins []string `yaml:"bins" json:"bins"`

	// Config lists settings keys that must be filled by an admin before
	// the skill can run (e.g. ["accountsPath"]). Lands in system_settings.
	Config []string `yaml:"config" json:"config"`

	// Credentials declares the credential SLOTS this skill needs and HOW
	// each one's fields inject into the skill's exec environment (HLD-017,
	// the env/file analog of n8n's credential `authenticate`). A per-skill
	// BINDING (installed_skills.bindings) picks WHICH stored credential
	// fills each slot; at exec opskeeper resolves the {{field}} templates from
	// that credential's fields. opskeeper stays semantics-agnostic — the skill
	// author owns the mapping, the operator owns the choice.
	Credentials []CredentialRequirement `yaml:"credentials" json:"credentials"`
}

// CredentialRequirement is one credential slot declared by a skill/MCP.
type CredentialRequirement struct {
	// Slot is the logical key the binding references (e.g. "tencentcloud").
	// Unique within the skill.
	Slot string `yaml:"slot" json:"slot"`

	// Label is the human display name for the binding UI.
	Label string `yaml:"label" json:"label"`

	// Fields lists the field names this slot expects in the bound
	// credential (e.g. ["secret_id","secret_key","region"]) — drives the
	// "missing field" check and the create-credential hint.
	Fields []string `yaml:"fields" json:"fields"`

	// Inject is the declarative mapping of the credential's fields into
	// the skill's exec environment.
	Inject CredentialInject `yaml:"inject" json:"inject"`
}

// CredentialInject declares where a slot's fields go at exec time. Each
// value is a template over the bound credential's fields ("{{secret_id}}").
type CredentialInject struct {
	// Env maps ENV_VAR_NAME -> "{{field}}" template.
	Env map[string]string `yaml:"env" json:"env"`

	// Files materializes a templated blob into a file before exec (removed
	// after) — for tools that read a credentials file (~/.aws/credentials,
	// kubeconfig) rather than env vars.
	Files []CredentialFile `yaml:"files" json:"files"`
}

// CredentialFile is one credential file to materialize for a skill run.
type CredentialFile struct {
	Path    string `yaml:"path" json:"path"`       // target path in the skill's exec dir
	Content string `yaml:"content" json:"content"` // template over the credential fields
	Mode    string `yaml:"mode" json:"mode"`       // octal perms, default "0600"
}

// OpskeeperExt is the opskeeper-private extension subtree under metadata.opskeeper.
// — these fields are ignored by openclaw / claude-code, so
// the same SKILL.md file runs on multiple platforms.
type OpskeeperExt struct {
	// Scope = "manager" (default) | "edge". Edge-scope skills run on the
	// edge agent via frontier tunnel (plugin runtime).
	Scope string `yaml:"scope" json:"scope"`

	// EdgeRuntime is a free-form hint for the edge plugin runtime
	// (e.g. "subprocess", "wasm"). Empty = subprocess default.
	EdgeRuntime string `yaml:"edge_runtime" json:"edge_runtime"`

	// EdgeCapabilities is the edge-side sandbox declaration — a list of
	// capability statements Kept as raw map slice so
	// future capability shapes don't break the parser.
	EdgeCapabilities []map[string]any `yaml:"edge_capabilities" json:"edge_capabilities"`

	// Activation overrides the skill-level Activation (one is canonical,
	// the other is for ergonomics). Loader prefers OpskeeperExt.Activation
	// when both are set, with a warning.
	Activation Activation `yaml:"activation" json:"activation"`

	// MinOpskeeperVersion gates loading on the running opskeeper build (e.g.
	// ">=0.7.30"). Failed gate produces a warning, not an error, in PR-2.
	MinOpskeeperVersion string `yaml:"min_opskeeper_version" json:"min_opskeeper_version"`
}

// SkillMetadata is the `metadata` frontmatter subtree common to both
// openclaw and claude-code SKILL.md files plus the opskeeper extension.
type SkillMetadata struct {
	// OS gates loading on GOOS (— openclaw field). Empty = any.
	OS []string `yaml:"os" json:"os"`

	// Requires is the openclaw `metadata.requires` shape.
	Requires Requires `yaml:"requires" json:"requires"`

	// Opskeeper is the opskeeper-private extension subtree.
	Opskeeper OpskeeperExt `yaml:"opskeeper" json:"opskeeper"`
}

// ToolDecl is a single tool declared by a skill. PR-2 stores the
// declaration only — actual factory binding lives in PR-3.
type ToolDecl struct {
	// Name is the wire-level tool name the LLM sees.
	Name string `yaml:"name" json:"name"`

	// Impl is the registered factory key (e.g. "builtin:filetools.Find").
	Impl string `yaml:"impl" json:"impl"`

	// Class is the blast-radius classification — domain.ClassRead and its
	// siblings, the same enum the control plane grades on.
	Class domain.ToolClass `yaml:"class" json:"class"`

	// Description is the LLM-facing summary.
	Description string `yaml:"description" json:"description"`

	// WhenToUse is the LLM-facing decision hint —
	// claude-code splits "what is it" (description) from "when to pick it"
	// (when_to_use). opskeeper follows the same split at tool granularity.
	WhenToUse string `yaml:"when_to_use" json:"when_to_use"`

	// Confirmation = "required" | "" — flips the per-tool confirmation
	// gate even if the policy class would otherwise allow it.
	Confirmation string `yaml:"confirmation" json:"confirmation"`

	// TimeoutSeconds caps the per-call wall time. 0 = use runtime default.
	TimeoutSeconds int `yaml:"timeout_seconds" json:"timeout_seconds"`
}

// Provenance records where a Skill / Agent / Pack came from. Filled by
// the marketplace install path; empty for filesystem drops.
type Provenance struct {
	// Source = "fs" | "tgz" | "git" | "marketplace" | "" (unknown).
	Source string `yaml:"source" json:"source"`

	// SourceURL is the original location (git URL, tgz fetch URL,
	// marketplace slug). Diagnostic only.
	SourceURL string `yaml:"source_url" json:"source_url"`

	// InstalledAt is the wall time of install. Zero for built-ins.
	InstalledAt time.Time `yaml:"installed_at" json:"installed_at"`

	// ManifestSHA256 is hex of the SKILL.md / agent .md / plugin.json
	// content — used by signature verification.
	ManifestSHA256 string `yaml:"manifest_sha256" json:"manifest_sha256"`

	// SignatureState = "unsigned" | "valid" | "invalid" | "unknown".
	SignatureState string `yaml:"signature_state" json:"signature_state"`
}

// Skill is a parsed SKILL.md descriptor in memory. The on-disk format
// is YAML frontmatter + markdown body. The body is captured
// verbatim into PromptBody and gets prepended with `[能力: <name>]`
// during system-prompt assembly.
type Skill struct {
	// Name is the snake_case unique key. Required.
	Name string `yaml:"name" json:"name"`

	// Version is optional; "" if author didn't declare one.
	Version string `yaml:"version" json:"version"`

	// Description is the one-liner shown to the LLM at listing time.
	// Required.
	Description string `yaml:"description" json:"description"`

	// WhenToUse is the longer "when should the LLM pick this" text.
	// Recommended.
	WhenToUse string `yaml:"when_to_use" json:"when_to_use"`

	// PromptBody is the markdown body of SKILL.md verbatim (after H1
	// normalization ). Loaded outside frontmatter so
	// the YAML tag is `-`.
	PromptBody string `yaml:"-" json:"prompt_body"`

	// Activation is the top-level activation hint (matches sealsuite
	// shape). also allows it under metadata.opskeeper; the
	// opskeeper one wins when both are set.
	Activation Activation `yaml:"activation" json:"activation"`

	// ConfigSection is the legacy openclaw-style settings binding key
	// (e.g. for "config_section: feilian.openapi"). Kept for compat.
	ConfigSection string `yaml:"config_section" json:"config_section"`

	// Tools is the per-skill tool declaration list.
	Tools []ToolDecl `yaml:"tools" json:"tools"`

	// Metadata is the `metadata` subtree (os, requires, opskeeper.*).
	Metadata SkillMetadata `yaml:"metadata" json:"metadata"`

	// Provenance is filled by the install path; empty for built-ins
	// and direct fs drops.
	Provenance Provenance `yaml:"-" json:"provenance"`

	// Dir is the absolute directory the skill was loaded from. Used
	// by factories that need to resolve relative paths (openapi.yaml,
	// domains/*.md, etc.).
	Dir string `yaml:"-" json:"dir"`

	// UnknownFields preserves any frontmatter keys we don't recognize.
	// explicitly calls for this so that openclaw / claude-code
	// adding new fields doesn't break opskeeper loading. Map values are
	// kept as decoded YAML scalars / sequences / mappings.
	UnknownFields map[string]any `yaml:"-" json:"unknown_fields"`
}

// Agent is a parsed agent persona (frontmatter markdown).
// — same on-disk shape as SKILL.md but the body is the agent's system
// prompt rather than skill prose. Snake_case YAML tags
type Agent struct {
	// Name is the agent identifier used at spawn time. Required.
	Name string `yaml:"name" json:"name"`

	// Description is the human listing string. Required.
	Description string `yaml:"description" json:"description"`

	// WhenToUse is the coordinator's spawn-decision hint. Required —
	// calls this the strict field a coordinator reads.
	WhenToUse string `yaml:"when_to_use" json:"when_to_use"`

	// Tools is the explicit tool whitelist. Empty = inherit from policy.
	Tools []string `yaml:"tools" json:"tools"`

	// DisallowedTools is the blacklist (applied after whitelist). Black
	// wins over white
	DisallowedTools []string `yaml:"disallowed_tools" json:"disallowed_tools"`

	// PermissionMode = "read-only" | "mutating-with-confirm" | "dual-sign-required".
	PermissionMode string `yaml:"permission_mode" json:"permission_mode"`

	// MaxTurns caps the worker's internal ReAct loop.
	MaxTurns int `yaml:"max_turns" json:"max_turns"`

	// Model is the LLM identifier (e.g. "anthropic/claude-sonnet-4-6").
	// Empty = inherit coordinator default.
	Model string `yaml:"model" json:"model"`

	// Provider pins the LLM provider this persona's Model resolves
	// against. Empty = inherit coordinator choice, or Resolve's
	// KnownProviders scan when only Model is set. Fills both halves of
	// domain.ModelSelection at spawn so a same-slug model across two
	// providers resolves by configuration intent, not scan order.
	Provider string `yaml:"provider" json:"provider,omitempty"`

	// CriticalReminder is the system-reminder block injected on every
	// turn. — anti-drift mechanism.
	CriticalReminder string `yaml:"critical_reminder" json:"critical_reminder"`

	// Avatar 是 persona 的形象值：emoji 文本（如 "🛰️"）或图片 URL。
	// 后端只透传，不做形态判定；前端按 http(s) 前缀分流渲染。
	Avatar string `yaml:"avatar" json:"avatar"`

	// InitialPrompt is prepended to the first user message at spawn.
	InitialPrompt string `yaml:"initial_prompt" json:"initial_prompt"`

	// Background = true forces async execution (long-running workers).
	Background bool `yaml:"background" json:"background"`

	// OmitClaudeMd skips inheriting the global system context. Used
	// for tightly-scoped reviewer agents.
	OmitClaudeMd bool `yaml:"omit_claude_md" json:"omit_claude_md"`

	// SystemPrompt is the markdown body — the actual system prompt
	// the worker LLM sees. Loaded outside frontmatter.
	SystemPrompt string `yaml:"-" json:"system_prompt"`

	// Source tells the API/UI where this persona came from:
	//   "builtin" — shipped in the binary (programmatic Add)
	//   "disk" — loaded from agents/*.md
	//   "user" — created by the user via /v1/agents/custom (Phase 3)
	// "user" agents are editable + deletable from the UI; the others
	// stay read-only.
	Source string `yaml:"-" json:"source,omitempty"`

	// Metadata mirrors the SKILL.md metadata subtree — agents may
	// declare os / requires / opskeeper extensions too.
	Metadata SkillMetadata `yaml:"metadata" json:"metadata"`

	// Provenance fills on install.
	Provenance Provenance `yaml:"-" json:"provenance"`

	// Dir is the directory of the .md file.
	Dir string `yaml:"-" json:"dir"`

	// UnknownFields preserves unrecognized frontmatter keys.
	UnknownFields map[string]any `yaml:"-" json:"unknown_fields"`
}

// Pack is a parsed plugin container — a directory shipping zero or more
// skills + agents + commands together. opskeeper recognizes both
// claude-code's `.claude-plugin/plugin.json` and openclaw's
// `openclaw.plugin.json`. PR-2 only parses the manifest
// metadata; recursive load of skills/ agents/ commands/ subdirs is a
// later PR (TODO in plugin_container.go).
type Pack struct {
	// ID is the pack key (e.g. "acme-tools"). Required.
	ID string `yaml:"id" json:"id"`

	// DisplayName is the human-friendly title.
	DisplayName string `yaml:"name" json:"display_name"`

	// Version follows semver (e.g. "1.2.3").
	Version string `yaml:"version" json:"version"`

	// Description is a one-liner.
	Description string `yaml:"description" json:"description"`

	// ConfigSchema is a JSON Schema describing tenant-level config that
	// admins fill in via the SPA install dialog. Optional.
	ConfigSchema json.RawMessage `yaml:"config_schema" json:"config_schema"`

	// UIMetadata holds platform-specific extras the SPA may show. We
	// stuff openclaw legacy fields under UIMetadata["openclaw_legacy"]
	// so future SPA can render them as-is.
	UIMetadata map[string]any `yaml:"ui_metadata" json:"ui_metadata"`

	// Source is the install source ("fs" | "tgz" | "git" | "marketplace").
	Source string `yaml:"source" json:"source"`

	// ManifestSHA256 is hex of the manifest content.
	ManifestSHA256 string `yaml:"manifest_sha256" json:"manifest_sha256"`

	// SignatureState = "unsigned" | "valid" | "invalid" | "unknown".
	SignatureState string `yaml:"signature_state" json:"signature_state"`

	// Dir is the absolute pack root.
	Dir string `yaml:"-" json:"dir"`
}

// LoadResult is what plugin_container / registry loaders return after a
// directory walk: the discovered Pack (if any), the skills + agents
// found inside, and accumulated warnings (one per skipped / normalized
// entry).
type LoadResult struct {
	Pack     *Pack         `json:"pack"`
	Skills   []*Skill      `json:"skills"`
	Agents   []*Agent      `json:"agents"`
	Warnings []LoadWarning `json:"warnings"`
}

// LoadWarning is a non-fatal load issue. Code is a stable identifier
// (e.g. "name_normalized", "missing_when_to_use") so SPA / tests can
// filter without scraping Reason text.
//
// It moved to core/domain (decision 241) for the same reason ContainerKind
// did, and the evidence is a file that used to sit three declarations below
// this one: `biz/marketplace` carried its own `LoadWarning` with the comment
// "mirrors chatruntime.LoadWarning so we don't leak that import out of
// biz/marketplace" — in a package whose usecase.go imported this one eight
// symbols over, LoadWarning among them. The copy was defended by a reason
// that was not true, and a copy defended by a false reason is a copy that
// will drift. The declaration there is gone; the one here is an alias, so
// all 31 uses in this file and the rest of the package are unchanged.
type LoadWarning = domain.LoadWarning
