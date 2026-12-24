package runtimemgmt

import "time"

// RuntimeEventRow 是 PiG 运行时事件流的持久化形状
// （runtimemgmt_pig_events，pig-runtime-adapter 6.2）。
//
// 一行一条 LifecycleEvent，按 ApplyEvent 的调用顺序追加。它是运行时
// 执行事实的第一手记录：注册、心跳（含健康）、进度（含拒绝理由与
// stopReason）、终态（含失败原因）。派生表（runtimemgmt_runtimes 的
// 注册行、runtimemgmt_task_results 的终态行）回答「现在的状态」，
// 本表回答「发生过什么」——注册行被 upsert 覆盖、进度事件此前无处
// 落地，都是它存在的理由。
//
// append-only 的实现与 loop_event_log 的实际做法同形（SQL 参考文件里
// 的 DB 触发器仅供 DBA 复审；Go 侧的保证是 repo 不提供 Update/Delete
// 方法 + 幂等键唯一索引）。修正是追加一条新事件，不是改写旧行。
//
// 幂等键 = (idempotency_key) 唯一索引：消费循环写失败后重试同一条
// 事件（同 run、同 Sequence）不会分叉事件流。
type RuntimeEventRow struct {
	// ID 自增主键：追加顺序即行序。
	ID int64 `gorm:"primaryKey;autoIncrement;column:id"`

	// RuntimeID / TenantID / TaskID 是关联三元组：流按 runtime 追、
	// 按任务与租户查（incident 作用域钉在任务的 TaskScope 上，随
	// TaskID 可达，不单列）。
	RuntimeID string `gorm:"index;size:128;not null;column:runtime_id"`
	TenantID  string `gorm:"index;size:64;not null;column:tenant_id"`
	TaskID    string `gorm:"index;size:64;not null;column:task_id"`

	// Sequence 是驱动事件流里的序号，与 IdempotencyRun 一起构成
	// 幂等键的语义部分。
	Sequence int64 `gorm:"not null;column:sequence"`

	// EventType 是 LifecycleEventType 的字符串（registered /
	// heartbeat / progress / cancelled / failed / completed）。
	EventType string `gorm:"size:32;not null;index;column:event_type"`

	// IdempotencyKey = run:sequence。run 是一次 Launch 的标识
	//（驱动重启后 Sequence 从头计，run 区分两次执行的同序号事件）。
	IdempotencyKey string `gorm:"uniqueIndex;size:96;not null;column:idempotency_key"`

	// HealthStatus / HealthReason / ActiveExecutions 是心跳与注册
	// 事件携带的健康观察（非健康事件为空）。
	HealthStatus     string `gorm:"size:16;not null;default:'';column:health_status"`
	HealthReason     string `gorm:"size:255;not null;default:'';column:health_reason"`
	ActiveExecutions int    `gorm:"not null;default:0;column:active_executions"`

	// CapabilitiesJSON 是注册事件携带的能力观察（漂移证据），原样
	// 序列化，空为 "[]"。
	CapabilitiesJSON string `gorm:"type:text;not null;column:capabilities_json"`

	// TerminalState / FailureReason / Sanitized 是终态事件的事实；
	// 非终态事件为空与 false。
	TerminalState string `gorm:"size:16;not null;default:'';column:terminal_state"`
	FailureReason string `gorm:"size:512;not null;default:'';column:failure_reason"`
	Sanitized     bool   `gorm:"not null;default:false;column:sanitized"`

	// Detail 是进度与终态的说明文本（PiG 的拒绝理由、stopReason、
	// errorMessage）——证据不是契约，读取方不据它决策。
	Detail string `gorm:"size:1024;not null;default:'';column:detail"`

	// OccurredAt 是事件发生时刻（驱动已归一 UTC）；CreatedAt 是落库
	// 时刻，两者分开：重试写入的行 OccurredAt 不变。
	OccurredAt time.Time `gorm:"index;not null;column:occurred_at"`
	CreatedAt  time.Time `gorm:"not null;column:created_at"`
}

// TableName 固定表名。
func (RuntimeEventRow) TableName() string { return "runtimemgmt_pig_events" }
