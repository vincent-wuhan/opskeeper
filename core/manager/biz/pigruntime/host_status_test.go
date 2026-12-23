// host_status_test.go 是首切片唯一生产工具 opskeeper.host.status 的测试：
// 只读（连续调用状态不变）、输出是合法 JSON、不依赖节点面。
package pigruntime

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/runtimemgmt"
)

// fakeRuntimeStatusReader 是 RuntimeStatusReader 的内存 fake：返回一份
// 能代表真实注册行的记录。
type fakeRuntimeStatusReader struct {
	record model.RuntimeRecord
	err    error
	reads  int
}

func (r *fakeRuntimeStatusReader) GetRuntime(string) (model.RuntimeRecord, error) {
	r.reads++
	return r.record, r.err
}

func newHostStatusFixture(t *testing.T) (*HostStatusDispatcher, *fakeRuntimeStatusReader) {
	t.Helper()
	at := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	reader := &fakeRuntimeStatusReader{record: model.RuntimeRecord{
		RuntimeID:          "runtime-pig-1",
		Kind:               model.RuntimeKindPiG,
		Profile:            "investigator",
		Owner:              "manager",
		DeploymentLocation: "subprocess",
		LabelsJSON:         "{}",
		ObservedVersion:    "1.2.3",
		VersionSource:      model.VersionSourceReleaseMetadata,
		ArtifactDigest:     "aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111aaaa1111",
		CapabilityDigest:   "bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222bbbb2222",
		CapabilitiesJSON:   `{"opskeeper.host.status":"read"}`,
		Health:             model.RuntimeHealthOnline,
		LastHeartbeatAt:    &at,
		TotalSlots:         2,
		FreeSlots:          1,
		ActiveTasks:        1,
		RegisteredAt:       at,
		UpdatedAt:          at,
	}}
	dispatcher, err := NewHostStatusDispatcher(reader, "runtime-pig-1")
	if err != nil {
		t.Fatalf("NewHostStatusDispatcher() error = %v", err)
	}
	return dispatcher, reader
}

func hostStatusTool() ResolvedTool {
	return ResolvedTool{
		StableToolID:  HostStatusToolID,
		Name:          "Host Status",
		Class:         "read",
		ResourceScope: "host",
	}
}

func hostStatusRequest() ToolCallRequest {
	return ToolCallRequest{
		RuntimeToolID: "pig.host.status",
		ReportedClass: ToolClassReadOnly,
		Scope: RuntimeSemantics{
			TenantID: "tenant-1", IncidentID: "inc-1", Role: "investigator",
			ConversationID: "conversation-1", TaskID: "task-1", ReadOnly: true,
		},
		Worker:     "task-1",
		IncidentID: "inc-1",
		CalledAt:   time.Now(),
	}
}

// TestHostStatusReturnsValidJSON 输出是模型能读的合法 JSON，且带的是注册行
// 里的字段——排障要的是「哪个运行时、什么版本、健康如何、还能接几个任务」。
func TestHostStatusReturnsValidJSON(t *testing.T) {
	dispatcher, _ := newHostStatusFixture(t)
	out, err := dispatcher.Dispatch(context.Background(), hostStatusTool(), hostStatusRequest())
	if err != nil {
		t.Fatalf("Dispatch() error = %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	for _, key := range []string{
		"runtime_id", "kind", "profile", "version", "artifact_digest",
		"capability_digest", "health", "last_heartbeat_at",
		"deployment_location", "owner", "total_slots", "free_slots", "active_tasks",
	} {
		if _, ok := payload[key]; !ok {
			t.Errorf("payload lacks %q; the operator needs it to answer \"how is this runtime\"", key)
		}
	}
	if payload["runtime_id"] != "runtime-pig-1" || payload["kind"] != "pig" {
		t.Errorf("identity = %v/%v, want runtime-pig-1/pig", payload["runtime_id"], payload["kind"])
	}
	if payload["version"] != "1.2.3" {
		t.Errorf("version = %v, want the record's ObservedVersion", payload["version"])
	}
	if payload["total_slots"] != float64(2) || payload["free_slots"] != float64(1) {
		t.Errorf("slots = %v/%v, want 2/1", payload["total_slots"], payload["free_slots"])
	}
}

// TestHostStatusIsReadOnly 连续调用状态不变：工具不写任何东西——注册行
// 读回来的次数随调用增加（它是查询），行内容不变。
func TestHostStatusIsReadOnly(t *testing.T) {
	dispatcher, reader := newHostStatusFixture(t)
	before, err := dispatcher.Dispatch(context.Background(), hostStatusTool(), hostStatusRequest())
	if err != nil {
		t.Fatalf("first Dispatch() error = %v", err)
	}
	after, err := dispatcher.Dispatch(context.Background(), hostStatusTool(), hostStatusRequest())
	if err != nil {
		t.Fatalf("second Dispatch() error = %v", err)
	}
	if before != after {
		t.Fatalf("two consecutive calls differ:\n%s\n%s", before, after)
	}
	if reader.reads != 2 {
		t.Fatalf("reads = %d, want 2 (a query, not a cache)", reader.reads)
	}
}

// TestHostStatusDerivesHealthLazily 健康按 now 惰性推导（EvaluateHealth），
// 不读行内快照——行内值只作离线回放参考，一个过期心跳必须在工具输出里
// 说出来。
func TestHostStatusDerivesHealthLazily(t *testing.T) {
	dispatcher, reader := newHostStatusFixture(t)
	old := time.Now().Add(-48 * time.Hour).UTC()
	record := reader.record
	record.LastHeartbeatAt = &old
	record.Health = model.RuntimeHealthOnline
	reader.record = record
	out, err := dispatcher.Dispatch(context.Background(), hostStatusTool(), hostStatusRequest())
	if err != nil {
		t.Fatalf("Dispatch() error = %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if payload["health"] != string(model.RuntimeHealthOffline) {
		t.Fatalf("health = %v, want offline (the heartbeat is 48h old)", payload["health"])
	}
}

// TestHostStatusFailsWhenTheRecordIsMissing 注册行读不出来是一个错误，不
// 是一份空报告——把「查不到」说成「一切正常」是这个工具最不该犯的错。
func TestHostStatusFailsWhenTheRecordIsMissing(t *testing.T) {
	dispatcher, reader := newHostStatusFixture(t)
	reader.err = ErrRuntimeRecordMissing
	_, err := dispatcher.Dispatch(context.Background(), hostStatusTool(), hostStatusRequest())
	if err == nil {
		t.Fatal("a missing registry row produced a status report")
	}
	if !errors.Is(err, ErrHostStatusUnavailable) {
		t.Fatalf("error = %v, want ErrHostStatusUnavailable", err)
	}
}

// TestHostStatusRefusesAnotherToolsIdentity 分发器按稳定身份找自己：
// 被叫去跑别的工具是装配错，不是它的事。
func TestHostStatusRefusesAnotherToolsIdentity(t *testing.T) {
	dispatcher, _ := newHostStatusFixture(t)
	tool := hostStatusTool()
	tool.StableToolID = "opskeeper.logs.tail"
	if _, err := dispatcher.Dispatch(context.Background(), tool, hostStatusRequest()); !errors.Is(err, ErrHostStatusUnknownTool) {
		t.Fatalf("error = %v, want ErrHostStatusUnknownTool", err)
	}
}

// TestNewHostStatusDispatcherRequiresItsInputs 构造期拒绝空端口与空
// runtime id。
func TestNewHostStatusDispatcherRequiresItsInputs(t *testing.T) {
	if _, err := NewHostStatusDispatcher(nil, "rt-1"); !errors.Is(err, ErrInvalidContract) {
		t.Fatalf("nil store error = %v, want ErrInvalidContract", err)
	}
	if _, err := NewHostStatusDispatcher(&fakeRuntimeStatusReader{}, ""); !errors.Is(err, ErrInvalidContract) {
		t.Fatalf("empty runtime id error = %v, want ErrInvalidContract", err)
	}
}
