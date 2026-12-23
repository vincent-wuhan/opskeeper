// tool_call_ledger.go 是 biz/pigruntime.ToolCallLedger 的 gorm 适配：
// 起始行 Insert + 按 correlation id 的收尾 Update。端口由消费方声明
// （tool_call_ledger.go），本文件只做翻译——装配根经 NewBizToolCallLedger
// 窄化注入，测试用内存 fake（gateway_fail_closed_test.go）。
package pigruntimedata

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"gorm.io/gorm"

	bizpigruntime "github.com/vincent-wuhan/opskeeper/core/manager/biz/pigruntime"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/runtimemgmt"
)

// ToolCallLedgerStore 是 gorm 实现。
type ToolCallLedgerStore struct {
	db *gorm.DB
}

// NewToolCallLedgerStore 构造。
func NewToolCallLedgerStore(db *gorm.DB) *ToolCallLedgerStore {
	return &ToolCallLedgerStore{db: db}
}

// NewBizToolCallLedger 是装配根用的窄化构造。
func NewBizToolCallLedger(db *gorm.DB) bizpigruntime.ToolCallLedger {
	return NewToolCallLedgerStore(db)
}

var _ bizpigruntime.ToolCallLedger = (*ToolCallLedgerStore)(nil)

// RecordStart 落起始行并返回 correlation id。Status 由 Decision 推导：
// blocked 裁决永不分发，起始行即终态；allowed/proposal_required 起始为
// dispatched，等 RecordEnd 回填。
//
// ID 在这里铸造，而不是等模型的 BeforeCreate 钩子。Validate 要求 ID 非空
// （它是 RecordEnd 回填时按它找行的 correlation token），而钩子要到 Create
// 时才跑——先校验后建行，会让**每一次**起始行都校验失败。这个 store 此前
// 没有测试，所以它一直这样；网关对「起始行写不进去」是 fail closed，于是
// 真实环境里每一次 PiG 工具调用都被拒绝，而用内存 fake 的网关测试全绿。
// 钩子留着兜别的建行路径，本函数不再依赖它。
func (s *ToolCallLedgerStore) RecordStart(ctx context.Context, start bizpigruntime.ToolCallStart) (string, error) {
	rec := model.ToolCallRecord{
		ID:               uuid.NewString(),
		RuntimeID:        start.RuntimeID,
		TaskID:           start.TaskID,
		TenantID:         start.TenantID,
		IncidentID:       start.IncidentID,
		StableToolID:     start.StableToolID,
		ToolClass:        start.ToolClass,
		CallerRole:       start.CallerRole,
		CallerWorker:     start.CallerWorker,
		ReleaseDigest:    start.ReleaseDigest,
		CapabilityDigest: start.CapabilityDigest,
		ParametersSHA256: start.ParametersSHA256,
		TraceID:          start.TraceID,
		StartedAt:        start.StartedAt,
		Decision:         start.Decision,
		DenyReason:       start.DenyReason,
	}
	switch start.Decision {
	case model.ToolCallDecisionBlocked:
		rec.Status = model.ToolCallStatusBlocked
		ended := start.StartedAt
		rec.EndedAt = &ended
	default:
		rec.Status = model.ToolCallStatusDispatched
	}
	if err := rec.Validate(); err != nil {
		return "", err
	}
	if err := s.db.WithContext(ctx).Create(&rec).Error; err != nil {
		return "", err
	}
	return rec.ID, nil
}

// RecordEnd 按 correlation id 回填收尾事实。行不存在视为写失败
// （fail closed 语义由网关处理：起始行写不进就不分发）。
func (s *ToolCallLedgerStore) RecordEnd(ctx context.Context, end bizpigruntime.ToolCallEnd) error {
	if end.ID == "" {
		return errors.New("runtimemgmt: tool call end without correlation id")
	}
	updates := map[string]any{
		"status":        end.Status,
		"result_sha256": end.ResultSHA256,
		"error_message": end.ErrorMessage,
		"ended_at":      end.EndedAt,
	}
	result := s.db.WithContext(ctx).Model(&model.ToolCallRecord{}).
		Where("id = ?", end.ID).
		Updates(updates)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errors.New("runtimemgmt: tool call record not found for end")
	}
	return nil
}

// MigrateToolCallTable 注册 PiG 调用表（pig-runtime-adapter 3.3）。
// 单独成 migrator 供 managerMigrators 计数闸门逐表族可读。
func MigrateToolCallTable(db *gorm.DB) error {
	return db.AutoMigrate(&model.ToolCallRecord{})
}
