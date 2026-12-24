// event_log.go 是 biz/pigruntime.LifecycleEvent 的 append-only 事件流
// store（pig-runtime-adapter 6.2）：一行一条事件，按 ApplyEvent 的调用
// 顺序追加，幂等键让消费循环的重试不重写。
package pigruntimedata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"gorm.io/gorm"

	bizpigruntime "github.com/vincent-wuhan/opskeeper/core/manager/biz/pigruntime"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/runtimemgmt"
)

// ErrEventConflict 表示同幂等键的事件已存在且内容不同——正常重试
// （同一条事件重放）不算冲突，静默跳过；同一序号换了内容才是冲突，
// 那是驱动的序号复用，值得大声报。
var ErrEventConflict = errors.New("pigruntime: event stream conflict on idempotency key")

// RuntimeEventStore 把归一后的 LifecycleEvent 追加进事件流。
//
// 它不提供 Update / Delete：append-only 是本 store 的纪律（与
// loop_event_log 的 repo 同一契约——DB 触发器在参考 SQL 文件里供
// DBA 复审，Go 侧的保证是方法集 + 幂等键唯一索引）。修正 = 追加。
type RuntimeEventStore struct {
	db *gorm.DB
}

// NewRuntimeEventStore 构造。
func NewRuntimeEventStore(db *gorm.DB) *RuntimeEventStore {
	return &RuntimeEventStore{db: db}
}

// Append 落一条事件。同幂等键的完全重放是 no-op（返回已存在的行 id）；
// 同键不同内容返回 ErrEventConflict。
//
// run 是一次 Launch 的标识，与 Sequence 一起构成幂等语义：驱动重启后
// 序号从头计，两个 run 的同序号是两条不同的事件。
func (s *RuntimeEventStore) Append(ctx context.Context, event bizpigruntime.LifecycleEvent, run string) (int64, error) {
	if s == nil || s.db == nil {
		return 0, errors.New("pigruntime: event store not wired")
	}
	if err := event.Validate(); err != nil {
		return 0, err
	}
	if run == "" {
		return 0, fmt.Errorf("pigruntime: event append needs a run id (Launch identifier)")
	}

	row := rowOf(event, run)
	var existing model.RuntimeEventRow
	err := s.db.WithContext(ctx).
		Where("idempotency_key = ?", row.IdempotencyKey).
		First(&existing).Error
	if err == nil {
		// 完全重放（消费循环写失败后重试）→ no-op。内容漂移（同序号
		// 不同事实）→ 冲突：静默吞掉会让流里留着一条不代表实际发生的行。
		if sameEvent(existing, row) {
			return existing.ID, nil
		}
		return existing.ID, fmt.Errorf("%w: %s", ErrEventConflict, row.IdempotencyKey)
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, err
	}
	if err := s.db.WithContext(ctx).Create(&row).Error; err != nil {
		// 并发写同键：MySQL 唯一索引冲突返回错误，重读一次分辨重放
		// 与冲突（单进程消费循环下这是防御分支）。
		var retry model.RuntimeEventRow
		if rerr := s.db.WithContext(ctx).Where("idempotency_key = ?", row.IdempotencyKey).First(&retry).Error; rerr == nil {
			if sameEvent(retry, row) {
				return retry.ID, nil
			}
			return retry.ID, fmt.Errorf("%w: %s", ErrEventConflict, row.IdempotencyKey)
		}
		return 0, err
	}
	return row.ID, nil
}

// List 按事件流顺序（ID 升序）返回一个 runtime 的事件，最多 limit 条。
func (s *RuntimeEventStore) List(ctx context.Context, runtimeID string, limit int) ([]model.RuntimeEventRow, error) {
	if limit <= 0 {
		limit = 100
	}
	var rows []model.RuntimeEventRow
	err := s.db.WithContext(ctx).
		Where("runtime_id = ?", runtimeID).
		Order("id ASC").Limit(limit).
		Find(&rows).Error
	return rows, err
}

// ListByTask 按任务查事件（终态与进度的关联轴）。
func (s *RuntimeEventStore) ListByTask(ctx context.Context, taskID string, limit int) ([]model.RuntimeEventRow, error) {
	if limit <= 0 {
		limit = 100
	}
	var rows []model.RuntimeEventRow
	err := s.db.WithContext(ctx).
		Where("task_id = ?", taskID).
		Order("id ASC").Limit(limit).
		Find(&rows).Error
	return rows, err
}

// MigrateRuntimeEventTable 注册事件流表。单独成 migrator，与
// MigrateToolCallTable 同形：按表族可读，供 manager migrators 计数闸门。
func MigrateRuntimeEventTable(db *gorm.DB) error {
	return db.AutoMigrate(&model.RuntimeEventRow{})
}

func rowOf(event bizpigruntime.LifecycleEvent, run string) model.RuntimeEventRow {
	row := model.RuntimeEventRow{
		RuntimeID:        event.RuntimeID,
		TenantID:         event.TenantID,
		TaskID:           event.TaskID,
		Sequence:         event.Sequence,
		EventType:        string(event.Type),
		IdempotencyKey:   fmt.Sprintf("%s:%d", run, event.Sequence),
		CapabilitiesJSON: "[]",
		OccurredAt:       event.OccurredAt.UTC(),
		Detail:           event.Detail,
	}
	if event.Health != nil {
		row.HealthStatus = string(event.Health.Status)
		row.HealthReason = event.Health.Reason
		row.ActiveExecutions = event.Health.ActiveExecutions
	}
	if len(event.Capabilities) > 0 {
		if raw, err := json.Marshal(event.Capabilities); err == nil {
			row.CapabilitiesJSON = string(raw)
		}
	}
	if event.Terminal != nil {
		row.TerminalState = string(event.Terminal.State)
		row.FailureReason = event.Terminal.FailureReason
		row.Sanitized = event.Terminal.Sanitized
	}
	return row
}

// sameEvent 判断同幂等键的两行是否是同一条事实的重放。比较语义字段
// 而不是整行：CreatedAt 与 ID 不参与（重试的落库时刻必然不同）。
func sameEvent(a, b model.RuntimeEventRow) bool {
	return a.RuntimeID == b.RuntimeID &&
		a.TenantID == b.TenantID &&
		a.TaskID == b.TaskID &&
		a.EventType == b.EventType &&
		a.HealthStatus == b.HealthStatus &&
		a.HealthReason == b.HealthReason &&
		a.TerminalState == b.TerminalState &&
		a.FailureReason == b.FailureReason &&
		a.Sanitized == b.Sanitized &&
		a.Detail == b.Detail &&
		a.OccurredAt.Equal(b.OccurredAt)
}
