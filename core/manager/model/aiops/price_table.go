package aiops

import "time"

// price_table.go — the ai_price_tables table (ai-observability D4, tasks 4.1/4.2).
//
// One row is one price snapshot for one (provider, model, rate window)
// over one effective interval. The ledger's cost_computed_usd is computed
// against the row that was in effect WHEN the attempt happened (D4: "按当时
// 价目快照算定"), so a revision is a NEW row with a later effective_from —
// editing or deleting a row never rewrites history that was already priced.
//
// It lives in model/aiops next to UsageRecord for the reason
// usage_record.go gives: this is the one home for ai_* tables.
//
// # Unit convention (the part that goes wrong)
//
// Every *_price column is the price of ONE MILLION tokens ("per 1M"), in
// the row's currency. A price of 0.75 means 0.75 USD / 1M input tokens.
// cost = tokens / 1e6 * unit_price * multiplier, summed over the four
// segments. The arithmetic lives in biz/aiops/usagepricing.ComputeCost and
// nowhere else.
//
// NULL on a unit-price column means "this segment is not priced" and
// contributes exactly 0 — it does NOT mean unknown. All four NULL is a row
// that prices nothing: the resolver treats it as "no price" and the ledger's
// cost_computed_usd stays NULL ("not priced"), which is distinct from a
// computed 0 ("priced, and it came to zero").
//
// # Phase-1 rate window
//
// The design names "分时段费率窗口" (time-of-day rate windows). Phase 1 ships
// the simplest useful shape: a standard price plus an OPTIONAL off-peak
// discount — a multiplier applied only inside a weekly time window. Fields:
//
//	window_key             match key: "standard", "off-peak", ... A lookups
//	                       for (provider, model) at time T prefers the row
//	                       whose window contains T over a windowless row.
//	discount_multiplier    NULL = no window, full price. 0 < m <= 1.
//	window_days            bitmask of weekdays, bit0 = Sunday .. bit6 =
//	                       Saturday. 0 = no window.
//	window_start_hour      0..23, local (window_tz), inclusive.
//	window_end_hour        1..24, exclusive. May wrap past midnight.
//	window_tz              IANA name, default UTC. Prices are quoted by the
//	                       provider in ITS local off-peak clock, not ours.
//
// multiplier and the window must be given together (see Validate).
//
// Reserved, not built in phase 1 (add as nullable columns, no migration of
// existing rows needed): a reasoning-token unit price (reasoning is billed
// under output by every provider PiG prices today, and PiG's UsageCost has
// no reasoning line either); tiered / volume pricing; cache-write-1h vs 5m
// split; an external source id (design: "外部源导入"). Currency is stored
// now, but only USD rows are computable in phase 1 — the ledger column is
// cost_computed_USD.

// Price window key defaults and column limits.
const (
	// PriceWindowStandard is the window_key a full-day row carries.
	PriceWindowStandard = "standard"
	// PriceCurrencyDefault is the currency written when none is given.
	PriceCurrencyDefault = "USD"
	// PriceTZDefault is the window timezone when none is given.
	PriceTZDefault = "UTC"
)

// PriceTable is one price snapshot row of ai_price_tables.
//
// Unlike the older aiops models this one carries snake_case json tags: the
// table is new, the management UI is being built against it in the same
// change, and a PascalCase wire shape is the trap web/src/api/mcp.ts
// documents. Nullable numbers are pointers so that "absent" survives the
// round trip: omitting a price on create must clear it, not send 0.
type PriceTable struct {
	ID uint64 `gorm:"primaryKey;autoIncrement" json:"id"`

	// ProviderID is the llmpig catalog id — the same value the ledger's
	// provider_id column carries. Model is the model id the ledger's
	// model_served (falling back to model_requested) is matched against,
	// exact string.
	ProviderID string `gorm:"size:64;not null;default:'';column:provider_id;uniqueIndex:idx_ai_price_key,priority:1" json:"provider_id"`
	Model      string `gorm:"size:128;not null;default:'';column:model;uniqueIndex:idx_ai_price_key,priority:2" json:"model"`

	// WindowKey tells the standard row and the off-peak row of one
	// (provider, model) apart. See the file comment.
	WindowKey string `gorm:"size:32;not null;default:'standard';column:window_key;uniqueIndex:idx_ai_price_key,priority:3" json:"window_key"`

	// Unit prices per 1M tokens, in Currency. NULL = segment not priced
	// (contributes 0). See the unit convention above.
	InputPrice      *float64 `gorm:"column:input_price" json:"input_price"`
	OutputPrice     *float64 `gorm:"column:output_price" json:"output_price"`
	CacheReadPrice  *float64 `gorm:"column:cache_read_price" json:"cache_read_price"`
	CacheWritePrice *float64 `gorm:"column:cache_write_price" json:"cache_write_price"`

	// Currency the unit prices are quoted in, upper-case ISO 4217. Only
	// USD rows are computable in phase 1 (the ledger column is USD).
	Currency string `gorm:"size:8;not null;default:'USD';column:currency" json:"currency"`

	// Off-peak discount window. All five are NULL/0 on a standard row.
	DiscountMultiplier *float64 `gorm:"column:discount_multiplier" json:"discount_multiplier,omitempty"`
	WindowDays         int      `gorm:"not null;default:0;column:window_days" json:"window_days,omitempty"`
	WindowStartHour    int      `gorm:"not null;default:0;column:window_start_hour" json:"window_start_hour,omitempty"`
	WindowEndHour      int      `gorm:"not null;default:0;column:window_end_hour" json:"window_end_hour,omitempty"`
	WindowTZ           string   `gorm:"size:64;not null;default:'UTC';column:window_tz" json:"window_tz,omitempty"`

	// Effective interval, half-open: [EffectiveFrom, EffectiveTo). At ==
	// EffectiveFrom the row is in effect; at == EffectiveTo it is not and
	// the next row is. EffectiveTo NULL / zero = still in effect.
	EffectiveFrom time.Time  `gorm:"not null;column:effective_from;uniqueIndex:idx_ai_price_key,priority:4" json:"effective_from"`
	EffectiveTo   *time.Time `gorm:"column:effective_to" json:"effective_to"`

	// Enabled takes a row out of resolution without deleting it (the
	// honest way to retire a wrong price: history already priced by it
	// stays as it is, new rows stop using it).
	Enabled bool `gorm:"not null;default:true;column:enabled" json:"enabled"`

	CreatedBy uint64    `gorm:"not null;default:0;column:created_by" json:"created_by"`
	CreatedAt time.Time `gorm:"autoCreateTime;column:created_at" json:"created_at"`
	UpdatedAt time.Time `gorm:"autoUpdateTime;column:updated_at" json:"updated_at"`
}

// TableName pins the schema name.
func (PriceTable) TableName() string { return "ai_price_tables" }
