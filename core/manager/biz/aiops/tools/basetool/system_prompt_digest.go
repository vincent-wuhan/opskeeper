// system_prompt_digest.go propagates the composed system prompt of the
// live turn onto ctx so the proposal-creation path (decorators'
// ReviewGate) can snapshot it into chat_mutating_proposals.resume_payload
// (open-webui-adopt-governance). Same leaf-package shape as
// llm_choice.go / turn_user_text.go: the paths that know the prompt
// (chatruntime coordinator turn, worker turn) stamp it, and the one
// reader (the review gate) must not import chatruntime.
package basetool

import "context"

type systemPromptCtxKeyT struct{}

var systemPromptCtxKey = systemPromptCtxKeyT{}

// WithSystemPrompt stamps ctx with the turn's composed system prompt.
// The review gate truncates before persisting, so stamp it verbatim.
func WithSystemPrompt(ctx context.Context, prompt string) context.Context {
	return context.WithValue(ctx, systemPromptCtxKey, prompt)
}

// SystemPromptFromContext returns the live turn's system prompt; ok is
// false when no prompt was stamped (tests, non-chat paths).
func SystemPromptFromContext(ctx context.Context) (string, bool) {
	v, ok := ctx.Value(systemPromptCtxKey).(string)
	return v, ok
}
