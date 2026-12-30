package aiops

import "time"

// usage_daily.go — the ai_usage_daily table (ai-observability 8.3): the
// downsampled archive of ai_usage_records.
//
// The Open Question for 8.3 was "hot retention 30/90 days and archive
// target (object storage or a downsampled table)". The answer recorded
// here is: 90 days hot, a downsampled daily table as the archive — it
// needs no new infrastructure (no bucket, no credential), survives the
// same backup as the rest of the aiops tables, and keeps the spend/cost
// trend visible after the per-attempt rows are gone.
//
// One row = one UTC day × provider × model × source × status. The model
// is the served name, falling back to the requested one — the same rule
// the usage report's by-model breakdown uses.
type UsageDaily struct {
	ID uint64 `gorm:"primaryKey;autoIncrement"`
	// Day is the UTC calendar day as YYYY-MM-DD. A string rather than a
	// date column so SQLite, MySQL and PostgreSQL agree on how the unique
	// key sorts and compares.
	Day        string `gorm:"size:10;not null;column:day;uniqueIndex:idx_ai_usage_daily_key,priority:1"`
	ProviderID string `gorm:"size:64;not null;default:'';column:provider_id;uniqueIndex:idx_ai_usage_daily_key,priority:2"`
	Model      string `gorm:"size:128;not null;default:'';column:model;uniqueIndex:idx_ai_usage_daily_key,priority:3"`
	Source     string `gorm:"size:16;not null;default:'';column:source;uniqueIndex:idx_ai_usage_daily_key,priority:4"`
	Status     string `gorm:"size:16;not null;default:'';column:status;uniqueIndex:idx_ai_usage_daily_key,priority:5"`

	Requests     int64 `gorm:"not null;default:0;column:requests"`
	Errors       int64 `gorm:"not null;default:0;column:errors"`
	InputTokens  int64 `gorm:"not null;default:0;column:input_tokens"`
	OutputTokens int64 `gorm:"not null;default:0;column:output_tokens"`
	// CostUSD is the effective cost (reported preferred, computed
	// fallback) summed over the archived rows.
	CostUSD   float64   `gorm:"not null;default:0;column:cost_usd"`
	UpdatedAt time.Time `gorm:"column:updated_at"`
}

// TableName pins the archive table's name.
func (UsageDaily) TableName() string { return "ai_usage_daily" }
