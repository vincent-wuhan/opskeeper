package pigruntime

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/runtimemgmt"
)

// memorySinkStore 是 RuntimeMgmtStore 的内存 fake：按本文件断言需要记录
// 注册行与终态结果，并支持注入 GetRuntime 故障。
type memorySinkStore struct {
	runtimes map[string]model.RuntimeRecord
	results  []model.TaskResult
	getErr   error
}

func newMemorySinkStore() *memorySinkStore {
	return &memorySinkStore{runtimes: map[string]model.RuntimeRecord{}}
}

func (s *memorySinkStore) GetRuntime(id string) (model.RuntimeRecord, error) {
	if s.getErr != nil {
		return model.RuntimeRecord{}, s.getErr
	}
	rec, ok := s.runtimes[id]
	if !ok {
		return model.RuntimeRecord{}, ErrRuntimeRecordMissing
	}
	return rec, nil
}

func (s *memorySinkStore) UpsertRuntime(rec model.RuntimeRecord) error {
	s.runtimes[rec.RuntimeID] = rec
	return nil
}

func (s *memorySinkStore) SaveTerminalResult(result model.TaskResult) error {
	s.results = append(s.results, result)
	return nil
}

func sinkFixture(t *testing.T) (*LifecycleSink, *memorySinkStore) {
	t.Helper()
	store := newMemorySinkStore()
	sink, err := NewLifecycleSink(store, RuntimeDescriptor{
		RuntimeID:        "runtime-pig-1",
		Kind:             RuntimeKindPiG,
		Version:          "1.2.3",
		ReleaseDigest:    testDigest,
		CapabilityDigest: testDigest,
		MaxConcurrency:   2,
		SandboxProfile:   validSandbox(),
	})
	if err != nil {
		t.Fatalf("NewLifecycleSink() error = %v", err)
	}
	return sink, store
}

func baseEvent(eventType LifecycleEventType) LifecycleEvent {
	return LifecycleEvent{
		Sequence:   1,
		RuntimeID:  "runtime-pig-1",
		TenantID:   "tenant-1",
		TaskID:     "task-1",
		Type:       eventType,
		OccurredAt: time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC),
	}
}

// TestLifecycleSinkRegistersRuntimeFromDescriptor 钉住注册行只写 Manager
// 侧钉住的事实：digest/版本/并发来自 descriptor，不来自子进程自报。
func TestLifecycleSinkRegistersRuntimeFromDescriptor(t *testing.T) {
	sink, store := sinkFixture(t)
	write, err := sink.ApplyEvent(baseEvent(LifecycleEventRegistered))
	if err != nil {
		t.Fatalf("ApplyEvent(registered) error = %v", err)
	}
	if !write.RuntimeTouched || !write.Heartbeat {
		t.Fatalf("registered write = %+v, want runtime+heartbeat", write)
	}
	rec, ok := store.runtimes["runtime-pig-1"]
	if !ok {
		t.Fatal("registered event did not create a runtime record")
	}
	if rec.Kind != model.RuntimeKindPiG {
		t.Fatalf("record kind = %q, want pig", rec.Kind)
	}
	if rec.ArtifactDigest != testDigest || rec.CapabilityDigest != testDigest {
		t.Fatalf("record digests = %q/%q, want descriptor digests", rec.ArtifactDigest, rec.CapabilityDigest)
	}
	if rec.VersionSource != model.VersionSourceReleaseMetadata || rec.ObservedVersion != "1.2.3" {
		t.Fatalf("record version = %q via %q, want 1.2.3 via release_metadata", rec.ObservedVersion, rec.VersionSource)
	}
	if rec.TotalSlots != 2 {
		t.Fatalf("record TotalSlots = %d, want MaxConcurrency 2", rec.TotalSlots)
	}
	if rec.LastHeartbeatAt == nil || !rec.LastHeartbeatAt.Equal(time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("record LastHeartbeatAt = %v, want event time", rec.LastHeartbeatAt)
	}
	if got := rec.EvaluateHealth(rec.LastHeartbeatAt.Add(time.Second)); got != model.RuntimeHealthOnline {
		t.Fatalf("EvaluateHealth after registration = %q, want online", got)
	}
}

// TestLifecycleSinkHeartbeatRefreshesLiveness 证明心跳推进存活时戳并采纳
// 事件 Health 的活跃数与超期降级。
func TestLifecycleSinkHeartbeatRefreshesLiveness(t *testing.T) {
	sink, store := sinkFixture(t)
	if _, err := sink.ApplyEvent(baseEvent(LifecycleEventRegistered)); err != nil {
		t.Fatalf("registered error = %v", err)
	}
	beat := baseEvent(LifecycleEventHeartbeat)
	beat.Sequence = 2
	beat.OccurredAt = time.Date(2026, 11, 20, 12, 0, 30, 0, time.UTC)
	beat.Health = &HealthReport{Status: HealthHealthy, ActiveExecutions: 1}
	write, err := sink.ApplyEvent(beat)
	if err != nil {
		t.Fatalf("ApplyEvent(heartbeat) error = %v", err)
	}
	if !write.Heartbeat {
		t.Fatalf("heartbeat write = %+v", write)
	}
	rec := store.runtimes["runtime-pig-1"]
	if rec.ActiveTasks != 1 {
		t.Fatalf("ActiveTasks = %d, want 1", rec.ActiveTasks)
	}
	if rec.LastHeartbeatAt == nil || !rec.LastHeartbeatAt.Equal(beat.OccurredAt) {
		t.Fatalf("LastHeartbeatAt = %v, want %v", rec.LastHeartbeatAt, beat.OccurredAt)
	}

	// 超期心跳把行降级为 degraded，恢复心跳把降级解释除。
	late := baseEvent(LifecycleEventHeartbeat)
	late.Sequence = 3
	late.OccurredAt = beat.OccurredAt.Add(time.Minute)
	late.Health = &HealthReport{Status: HealthDegraded, ActiveExecutions: 1, HeartbeatOverdue: true, Reason: "slow beat"}
	if _, err := sink.ApplyEvent(late); err != nil {
		t.Fatalf("overdue heartbeat error = %v", err)
	}
	if got := store.runtimes["runtime-pig-1"].Health; got != model.RuntimeHealthDegraded {
		t.Fatalf("overdue heartbeat health = %q, want degraded", got)
	}
	recovered := late
	recovered.Sequence = 4
	recovered.OccurredAt = late.OccurredAt.Add(time.Second)
	recovered.Health = &HealthReport{Status: HealthHealthy, ActiveExecutions: 0}
	if _, err := sink.ApplyEvent(recovered); err != nil {
		t.Fatalf("recovered heartbeat error = %v", err)
	}
	rec = store.runtimes["runtime-pig-1"]
	if rec.Health != model.RuntimeHealthOnline || rec.HealthReason != "" {
		t.Fatalf("recovered health = %q (%q), want online", rec.Health, rec.HealthReason)
	}
}

// TestLifecycleSinkRejectsHeartbeatBeforeRegistration 钉住乱序拒绝：心跳
// 先于注册到达时不得自造注册行。
func TestLifecycleSinkRejectsHeartbeatBeforeRegistration(t *testing.T) {
	sink, store := sinkFixture(t)
	if _, err := sink.ApplyEvent(baseEvent(LifecycleEventHeartbeat)); err == nil {
		t.Fatal("heartbeat before registration was accepted")
	}
	if len(store.runtimes) != 0 {
		t.Fatalf("heartbeat before registration created rows: %+v", store.runtimes)
	}
}

// TestLifecycleSinkRejectsRegressedHeartbeat 钉住心跳时戳回退拒绝。
func TestLifecycleSinkRejectsRegressedHeartbeat(t *testing.T) {
	sink, _ := sinkFixture(t)
	if _, err := sink.ApplyEvent(baseEvent(LifecycleEventRegistered)); err != nil {
		t.Fatalf("registered error = %v", err)
	}
	regressed := baseEvent(LifecycleEventHeartbeat)
	regressed.Sequence = 2
	regressed.OccurredAt = time.Date(2026, 11, 20, 11, 0, 0, 0, time.UTC)
	if _, err := sink.ApplyEvent(regressed); !errors.Is(err, ErrEventStreamInvalid) {
		t.Fatalf("regressed heartbeat error = %v, want ErrEventStreamInvalid", err)
	}
}

// TestLifecycleSinkProgressWritesNothing 钉住进度事件只校验不落库。
func TestLifecycleSinkProgressWritesNothing(t *testing.T) {
	sink, store := sinkFixture(t)
	write, err := sink.ApplyEvent(baseEvent(LifecycleEventProgress))
	if err != nil {
		t.Fatalf("ApplyEvent(progress) error = %v", err)
	}
	if write != (SinkWrite{}) {
		t.Fatalf("progress write = %+v, want zero", write)
	}
	if len(store.runtimes) != 0 || len(store.results) != 0 {
		t.Fatalf("progress wrote rows: %+v %+v", store.runtimes, store.results)
	}
}

// TestLifecycleSinkSanitizerThreeStateMapping 是 issue 2.2 的核心断言：
// TerminalResult 脱敏布尔对 → TaskResult.SanitizerStatus 的保守三态映射。
func TestLifecycleSinkSanitizerThreeStateMapping(t *testing.T) {
	sink, store := sinkFixture(t)
	cases := []struct {
		name        string
		sanitized   bool
		skipped     bool
		wantStatus  model.SanitizerStatus
		wantPersist bool
		wantNotes   bool
	}{
		{
			name:        "sanitized maps to applied",
			sanitized:   true,
			wantStatus:  model.SanitizerStatusApplied,
			wantPersist: true,
		},
		{
			name:        "explicit skip maps to skipped with notes",
			skipped:     true,
			wantStatus:  model.SanitizerStatusSkipped,
			wantPersist: true,
			wantNotes:   true,
		},
		{
			name:        "no decision is rejected",
			wantPersist: false,
		}, // 事件先在 LifecycleEvent.Validate（驱动同款闸门）被拒为
		// ErrInvalidContract；归一层自身的 ErrTerminalRejected 对
		// bypass 驱动的输入兜底，两个哨兵都 fail closed。
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := len(store.results)
			event := baseEvent(LifecycleEventCompleted)
			terminal := validTerminal()
			terminal.Sanitized = tc.sanitized
			terminal.SkippedSanitizer = tc.skipped
			event.Terminal = &terminal
			write, err := sink.ApplyEvent(event)
			if !tc.wantPersist {
				if !errors.Is(err, ErrTerminalRejected) && !errors.Is(err, ErrInvalidContract) {
					t.Fatalf("ApplyEvent() error = %v, want a fail-closed sentinel", err)
				}
				if len(store.results) != before {
					t.Fatalf("rejected terminal persisted a result: %+v", store.results)
				}
				return
			}
			if err != nil {
				t.Fatalf("ApplyEvent() error = %v", err)
			}
			if !write.TaskResult {
				t.Fatalf("write = %+v, want TaskResult", write)
			}
			got := store.results[len(store.results)-1]
			if got.SanitizerStatus != tc.wantStatus {
				t.Fatalf("SanitizerStatus = %q, want %q", got.SanitizerStatus, tc.wantStatus)
			}
			if tc.wantNotes && got.SanitizerNotes == "" {
				t.Fatal("skipped status persisted without notes")
			}
		})
	}
}

// TestLifecycleSinkRejectsConflictingSanitizerFlags 钉住布尔互斥：同时
// 声明已脱敏与跳过即拒绝。
func TestLifecycleSinkRejectsConflictingSanitizerFlags(t *testing.T) {
	sink, store := sinkFixture(t)
	event := baseEvent(LifecycleEventCompleted)
	terminal := validTerminal()
	terminal.Sanitized = true
	terminal.SkippedSanitizer = true
	event.Terminal = &terminal
	if _, err := sink.ApplyEvent(event); !errors.Is(err, ErrTerminalRejected) {
		t.Fatalf("conflicting flags error = %v, want ErrTerminalRejected", err)
	}
	if len(store.results) != 0 {
		t.Fatalf("conflicting flags persisted: %+v", store.results)
	}
}

// TestLifecycleSinkTerminalStateMapping 钉住三类终态事件 → TaskState 与
// 失败分类。
func TestLifecycleSinkTerminalStateMapping(t *testing.T) {
	sink, store := sinkFixture(t)
	cases := []struct {
		eventType  LifecycleEventType
		terminal   TerminalState
		wantStatus model.TaskState
		wantFailed bool
	}{
		{LifecycleEventCompleted, TerminalSucceeded, model.TaskStateSucceeded, false},
		{LifecycleEventCancelled, TerminalCancelled, model.TaskStateCancelled, false},
		{LifecycleEventFailed, TerminalFailed, model.TaskStateFailed, true},
	}
	for _, tc := range cases {
		t.Run(string(tc.eventType), func(t *testing.T) {
			event := baseEvent(tc.eventType)
			terminal := validTerminal()
			terminal.State = tc.terminal
			if tc.terminal == TerminalFailed {
				terminal.FailureReason = "pig worker crashed"
			}
			event.Terminal = &terminal
			if _, err := sink.ApplyEvent(event); err != nil {
				t.Fatalf("ApplyEvent(%s) error = %v", tc.eventType, err)
			}
			got := store.results[len(store.results)-1]
			if got.Status != tc.wantStatus {
				t.Fatalf("Status = %q, want %q", got.Status, tc.wantStatus)
			}
			if tc.wantFailed && got.FailureClass != model.FailureClassWorkerError {
				t.Fatalf("FailureClass = %q, want worker_error", got.FailureClass)
			}
			if got.CompletedBy != "runtime-pig-1" || got.TenantID != "tenant-1" || got.TaskID != "task-1" {
				t.Fatalf("terminal identity = %+v", got)
			}
		})
	}
}

// TestLifecycleSinkRejectsMissingTerminal 钉住缺终态载荷的终态事件被拒。
func TestLifecycleSinkRejectsMissingTerminal(t *testing.T) {
	sink, store := sinkFixture(t)
	if _, err := sink.ApplyEvent(baseEvent(LifecycleEventCompleted)); !errors.Is(err, ErrTerminalRequired) {
		t.Fatalf("missing terminal error = %v, want ErrTerminalRequired", err)
	}
	if len(store.results) != 0 {
		t.Fatalf("missing terminal persisted: %+v", store.results)
	}
}

// TestLifecycleSinkRejectsForeignRuntimeEvent 钉住事件身份必须与 descriptor
// 一致：别的 runtime 的事件不得写进本注册行。
func TestLifecycleSinkRejectsForeignRuntimeEvent(t *testing.T) {
	sink, store := sinkFixture(t)
	foreign := baseEvent(LifecycleEventRegistered)
	foreign.RuntimeID = "runtime-other"
	if _, err := sink.ApplyEvent(foreign); !errors.Is(err, ErrInvalidContract) {
		t.Fatalf("foreign runtime error = %v, want ErrInvalidContract", err)
	}
	if len(store.runtimes) != 0 {
		t.Fatalf("foreign runtime wrote rows: %+v", store.runtimes)
	}
}

// TestLifecycleSinkRejectsInvalidEvent 钉住契约校验失败的事件被拒。
func TestLifecycleSinkRejectsInvalidEvent(t *testing.T) {
	sink, _ := sinkFixture(t)
	bad := baseEvent(LifecycleEventRegistered)
	bad.Sequence = 0
	if _, err := sink.ApplyEvent(bad); !errors.Is(err, ErrInvalidContract) {
		t.Fatalf("invalid event error = %v, want ErrInvalidContract", err)
	}
}

// TestLifecycleSinkRequiresPiGDescriptor 钉住归一层只接受 pig 描述符。
func TestLifecycleSinkRequiresPiGDescriptor(t *testing.T) {
	descriptor := RuntimeDescriptor{
		RuntimeID:        "runtime-chat-1",
		Kind:             RuntimeKindChat,
		Version:          "1.2.3",
		ReleaseDigest:    testDigest,
		CapabilityDigest: testDigest,
		MaxConcurrency:   2,
		SandboxProfile:   validSandbox(),
	}
	if _, err := NewLifecycleSink(newMemorySinkStore(), descriptor); !errors.Is(err, ErrInvalidContract) {
		t.Fatalf("chat descriptor error = %v, want ErrInvalidContract", err)
	}
}

// TestLifecycleSinkSurfacesStoreFailure 钉住底层存储错误不被吞掉。
func TestLifecycleSinkSurfacesStoreFailure(t *testing.T) {
	store := newMemorySinkStore()
	store.getErr = fmt.Errorf("db down")
	sink, err := NewLifecycleSink(store, RuntimeDescriptor{
		RuntimeID:        "runtime-pig-1",
		Kind:             RuntimeKindPiG,
		Version:          "1.2.3",
		ReleaseDigest:    testDigest,
		CapabilityDigest: testDigest,
		MaxConcurrency:   2,
		SandboxProfile:   validSandbox(),
	})
	if err != nil {
		t.Fatalf("NewLifecycleSink() error = %v", err)
	}
	if _, err := sink.ApplyEvent(baseEvent(LifecycleEventRegistered)); err == nil ||
		errors.Is(err, ErrRuntimeRecordMissing) {
		t.Fatalf("store failure error = %v, want propagated db error", err)
	}
}

// ---- 事件流（6.2）：sink 先流后归一 ----

// streamRecorder 是 EventAppend 的内存 fake：记录追加，可注入错误。
type streamRecorder struct {
	appended []LifecycleEvent
	runs     []string
	err      error
}

func (r *streamRecorder) AppendEvent(event LifecycleEvent, run string) (int64, error) {
	if r.err != nil {
		return 0, r.err
	}
	r.appended = append(r.appended, event)
	r.runs = append(r.runs, run)
	return int64(len(r.appended)), nil
}

// 每条事件先落流：progress 事件（归一层不写任何派生行）也在流里。
func TestApplyEventStreamsEveryEventIncludingProgress(t *testing.T) {
	stream := &streamRecorder{}
	sink, _ := sinkFixture(t)
	sink = sink.WithEventStream(stream, "run-1")

	at := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	done := baseEvent(LifecycleEventCompleted)
	done.Sequence = 4
	done.Terminal = &TerminalResult{State: TerminalSucceeded, Sanitized: true, CompletedAt: at}
	events := []LifecycleEvent{
		baseEvent(LifecycleEventRegistered),
		baseEvent(LifecycleEventHeartbeat),
		baseEvent(LifecycleEventProgress),
		done,
	}
	for i := range events {
		events[i].Sequence = int64(i + 1)
		events[i].OccurredAt = at.Add(time.Duration(i) * time.Minute)
	}
	for _, e := range events {
		if _, err := sink.ApplyEvent(e); err != nil {
			t.Fatalf("ApplyEvent(%s): %v", e.Type, err)
		}
	}
	if len(stream.appended) != len(events) {
		t.Fatalf("streamed = %d, want %d — progress 事件此前无处落地，流里必须有它", len(stream.appended), len(events))
	}
	for _, r := range stream.runs {
		if r != "run-1" {
			t.Fatalf("run = %q, want run-1 — 幂等键的另一半", r)
		}
	}
}

// 流的追加失败挡住归一：调用方拿到错误（观察循环记日志），派生行不写
// ——静默吞掉会让流缺一条而没有人知道。
func TestStreamAppendFailureStopsTheWrite(t *testing.T) {
	stream := &streamRecorder{err: errors.New("stream down")}
	sink, _ := sinkFixture(t)
	sink = sink.WithEventStream(stream, "run-1")

	if _, err := sink.ApplyEvent(baseEvent(LifecycleEventRegistered)); err == nil {
		t.Fatal("the stream append error was swallowed")
	}
}

// 未接线（nil）时行为与 6.2 之前完全一致——既有构造点不需要改。
func TestWithoutEventStreamTheSinkBehavesAsBefore(t *testing.T) {
	sink, _ := sinkFixture(t)
	if w, err := sink.ApplyEvent(baseEvent(LifecycleEventRegistered)); err != nil || !w.RuntimeTouched {
		t.Fatalf("ApplyEvent without stream = (%+v, %v), want the pre-6.2 behaviour", w, err)
	}
}

// ---- 终态内容脱敏（D 组收尾）：FailureReason 是唯一进库的自由文本 ----
//
// sanitize 包（rmg 4.5）交付后一直没有生产调用方：SanitizerStatus 闸门
// 是实的，门后没有流水线。本切片把门后接上——终态的 FailureReason 是
// 进 TaskResult 的唯一自由文本字段（OutputRef 恒空见切片 A 注记；
// SanitizerNotes 由本层生成），它过 sanitize.Text。
//
// 「Sanitized=true 恒真」的现状因此改写：不是驱动声称了什么，而是本层
// 真跑了流水线（scrubbed 计数进 notes，审计可查）。

func terminalEvent(t *testing.T, reason string) LifecycleEvent {
	t.Helper()
	e := baseEvent(LifecycleEventFailed)
	e.Terminal = &TerminalResult{
		State:         TerminalFailed,
		FailureReason: reason,
		Sanitized:     true, // 驱动声明；本层仍然重跑流水线（见测试断言）
		CompletedAt:   e.OccurredAt,
	}
	return e
}

func TestTerminalFailureReasonIsSanitizedBeforePersist(t *testing.T) {
	// 一条 provider 错误消息里带 key 形状的串（decoy，与审计豁免表登记
	// 的同款），持久化后必须不再是原样。
	const dirty = "pig turn error: anthropic: HTTP 401: invalid sk-decoy-sanitizer-must-not-reach-evidence"
	sink, store := sinkFixture(t)
	if _, err := sink.ApplyEvent(terminalEvent(t, dirty)); err != nil {
		t.Fatalf("ApplyEvent: %v", err)
	}
	if len(store.results) != 1 {
		t.Fatalf("results = %d, want 1", len(store.results))
	}
	got := store.results[0]
	if strings.Contains(got.ErrorMessage, "sk-decoy-sanitizer-must-not-reach-evidence") {
		t.Fatal("failure reason reached the task result unsanitized")
	}
	if got.SanitizerStatus != model.SanitizerStatusApplied {
		t.Fatalf("status = %q, want applied — the pipeline ran here, not the driver's claim", got.SanitizerStatus)
	}
	if !strings.Contains(got.SanitizerNotes, "scrubbed") {
		t.Fatalf("notes = %q, want the scrub count recorded for audit", got.SanitizerNotes)
	}
}

func TestTerminalSanitizeKeepsTheReasonText(t *testing.T) {
	// 脱敏不是删除：错误文本里「排障要用的部分」必须在。
	sink, store := sinkFixture(t)
	if _, err := sink.ApplyEvent(terminalEvent(t, "pig turn error: anthropic: HTTP 429: rate limit exceeded")); err != nil {
		t.Fatalf("ApplyEvent: %v", err)
	}
	got := store.results[0]
	if !strings.Contains(got.ErrorMessage, "HTTP 429: rate limit exceeded") {
		t.Errorf("the reason lost its diagnostic text: %q", got.ErrorMessage)
	}
}
