package aiops

import (
	"time"
)

// ProviderHealthState is the "last observed health" row for one provider
// (ai-observability task 3.1, design D5).
//
// Why a table and not a system_settings key: the state is per-provider
// and written on every observed transition, so a settings key would
// either be one JSON blob racing on concurrent provider transitions or
// one key per provider with no shared schema — and neither gets
// AutoMigrate, a CHECK constraint or an index for free the way a model
// row does. The table is three columns; the ledger stays the source of
// truth for the *numbers*, this row only remembers what the previous
// query saw so a transition can be detected and audited. Losing the row
// (fresh deploy, manual delete) costs at most one spurious "transition"
// audit row on the next health query — the aggregates themselves are
// recomputed from the ledger every time (D3: nothing derived is
// persisted except this comparison anchor).
type ProviderHealthState struct {
	// ProviderID is the catalog id (llmpig directory), same stable id the
	// ledger's provider_id column carries — renames keep history readable.
	ProviderID string `gorm:"primaryKey;size:64;column:provider_id"`

	// State is the last classified health state: healthy | degraded |
	// unreachable (values enforced by the service layer's classifier;
	// no CHECK tag so a future state vocabulary change needs no
	// migration).
	State string `gorm:"size:16;not null;column:state"`

	// Since is when the provider entered State, UTC.
	Since time.Time `gorm:"column:since;not null"`

	// UpdatedAt is the last write, UTC — the heartbeat of the observer,
	// not the state's age.
	UpdatedAt time.Time `gorm:"column:updated_at;not null"`
}

// TableName pins the table name explicitly, like every aiops model.
func (ProviderHealthState) TableName() string { return "ai_provider_health_states" }
