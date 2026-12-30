package store

import (
	"gorm.io/gorm"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// Migrate registers the aiops chat tables (sessions, messages, tool calls,
// mutating proposals, query templates) with gorm (sessions, messages, tool calls,
// mutating proposals) with gorm's AutoMigrate. CHECK constraints on Role /
// Status / Decision are carried in the model tags and reproduced on both
// MySQL and SQLite.
//
// chat_mutating_proposals (added PR-7 of / reviewer
// reality-check) is the audit source of truth for
// Migrate registers the aiops chat tables (sessions, messages, tool calls,
// mutating proposals, query templates) with gorm's AutoMigrate. CHECK
// constraints on Role / Status / Decision are carried in the model tags
// and reproduced on both MySQL and SQLite.
//
// chat_mutating_proposals (added PR-7 of / reviewer
// reality-check) is the audit source of truth for
// — every mutating tool_call leaves one row regardless of approve /
// reject. See model.MutatingProposal for the schema rationale.
//
// aiops_query_templates (c1-nl-query) caches successful NL→query
// translations so repeated questions skip the LLM round-trip. See
// model.QueryTemplate for the LRU thresholds and tenant-scoping.
//
// ai_call_dumps (ai-session-audit D3 / tasks 2.2) holds captured LLM
// wire payloads behind the admin-only capture flag. See
// model.CallDump for the inline-1MB / truncated-metadata size policy
// and the TTL column the hourly sweeper deletes on.
//
// ai_usage_records (ai-observability D1 / tasks 1.1) is the AI usage and
// cost ledger — one row per provider attempt, cross-consumer (session
// views, provider health, budgets). It rides this aiops Migrate rather
// than a new store: its writer (biz/aiops/usagewriter) and first producer
// (the PiG completer behind chat) are both aiops, and ai_price_tables /
// ai_budgets are slated for the same migration. See model.UsageRecord.
//
// ai_price_tables (ai-observability D4 / tasks 4.1-4.2) is the price table
// cost_computed_usd is calculated against at write time. Same table, same
// reason. See model.PriceTable for the unit convention.
//
// ai_budgets (ai-observability D6 / tasks 4.3-4.5) is the spending-ceiling
// table the budget evaluator reads against the ledger. See model.AIBudget
// for why windows are UTC and which columns are the evaluator's.
//
// Per-call audit columns (ai-session-audit D1: cache_read_tokens,
// cache_write_tokens, reported_total_tokens, cost_usd, duration_ms,
// request_id) ride the same AutoMigrate on model.Message. Adding
// nullable columns is replay-safe: AutoMigrate adds missing columns and
// leaves existing rows NULL, so re-running Migrate on an upgraded or a
// fresh database converges to the same schema with no backfill step.
func Migrate(db *gorm.DB) error {
	return db.AutoMigrate(
		&model.Session{},
		&model.Message{},
		&model.ToolCall{},
		&model.MutatingProposal{},
		&model.UserAgent{},
		&model.QueryTemplate{},
		&model.CallDump{},
		&model.UsageRecord{},
		&model.PriceTable{},
		// ai_provider_health_states (ai-observability task 3.1 / D5) — the
		// per-provider "last classified state" anchor the health query
		// diffs against to detect transitions. See model.ProviderHealthState
		// for why a table beats a settings key.
		&model.ProviderHealthState{},
		// ai_budgets (ai-observability D6 / tasks 4.3-4.5) — scope × period
		// × token/cost ceiling × action. Same table, same reason: its only
		// reader is the evaluator that aggregates ai_usage_records. See
		// model.AIBudget.
		&model.AIBudget{},
		// ai_usage_daily (ai-observability 8.3) — the downsampled daily
		// archive of ai_usage_records, keeping the cost trend after the
		// per-attempt rows age out of the retention window.
		&model.UsageDaily{},
	)
	// ai_usage_records.source 的 CHECK 约束加 'flow'（ai-usage-identity
	// A.7）。AutoMigrate 不改既有表的 CHECK——老部署带着四值约束，flow 行会
	// 整批 INSERT 失败。drop + recreate 幂等：全新部署本来就没有旧约束，
	// 结构体标签已带新值；MySQL 上 DROP 成功、SQLite 的 CHECK 内联在列
	// 定义里没有具名约束可 drop（与 iam 的 chk_users_role 同一做法与理由）。
	_ = db.Exec("ALTER TABLE ai_usage_records DROP CONSTRAINT chk_ai_usage_records_source").Error
	_ = db.Exec("ALTER TABLE ai_usage_records ADD CONSTRAINT chk_ai_usage_records_source CHECK (source IN ('chat','investigator','loop','higress','flow'))").Error
	return nil
}
