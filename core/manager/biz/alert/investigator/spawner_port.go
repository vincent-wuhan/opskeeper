//go:build !exclude

package investigator

import (
	"context"
	"time"
)

// SpawnedInvestigation is what a spawned investigator worker reports back:
// the terminal answer text, its own session id, and any worker-level error.
// It carries the fields the multi-hypothesis verifier reads; everything else
// a chatruntime Worker holds stays behind the port.
type SpawnedInvestigation struct {
	Answer    string
	SessionID string
	Err       string
}

// InvestigationSpawner is the alert domain's narrow port over the agent
// kernel's spawn path. The chatruntime implements it through its SpawnWorker;
// the implementation is injected at the assembly root, so this package never
// imports the kernel — the alert <-> aiops cycle stays cut (decision 118).
type InvestigationSpawner interface {
	Spawn(ctx context.Context, req InvestigationSpawnRequest) (SpawnedInvestigation, error)
}

// InvestigationSpawnRequest carries what the alert domain decides about a
// spawned worker: which persona runs it, the prompt, and the owner identity.
// It is translated to the kernel's own SpawnRequest at the implementation
// site, so field additions there do not ripple into this package.
type InvestigationSpawnRequest struct {
	AgentName   string
	Prompt      string
	Background  bool
	SessionKind string
	OwnerUserID uint64
}

// SpawnTimeout bounds one spawned investigation. It lives next to the port
// because every implementation should enforce it the same way.
const SpawnTimeout = 15 * time.Minute
