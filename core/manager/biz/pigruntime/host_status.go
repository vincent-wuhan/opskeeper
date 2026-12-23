// host_status.go 是首切片唯一的生产工具实现：opskeeper.host.status。
//
// 它回答的是「这个 PiG 运行时现在怎么样」，读的是 Manager 自己的运行时
// 注册行（runtimemgmt_runtimes）。三条边界写在前面，因为它们是这个工具
// 存在的全部理由：
//
//  1. **只读。** 它只调 GetRuntime，不写任何东西。一个查询工具顺手改了
//     状态，就不再是查询工具。
//  2. **不碰文件系统。** 它不读磁盘、不读环境、不读进程表——它连 Manager
//     自己的目录都不看。节点面那 23 个主机工具（dmesg、strace、…）全都
//     在 core/edge 里，manager 不能链接节点面，也不需要为了回答「这个
//     运行时怎么样」去重新实现它们。
//  3. **不依赖节点面。** 这个工具的全部输入是 Manager 自己写下的注册行。
//
// 返回的是一个小的 JSON：排障时要的是「哪个运行时、什么版本、健康如何、
// 还能接几个任务」，不是整张注册行。
package pigruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/runtimemgmt"
)

// HostStatusToolID 是首切片工具的稳定身份。它与首切片清单里的
// StableToolID 同名——清单声明的是稳定身份，实现按稳定身份找自己。
const HostStatusToolID = "opskeeper.host.status"

// ErrHostStatusUnknownTool 表示分发器被叫去跑一个不是自己的工具。
var ErrHostStatusUnknownTool = errors.New("pigruntime: host status dispatcher got an unknown tool")

// ErrHostStatusUnavailable 表示注册行读不出来（运行时还没注册，或已被
// 删掉）。它是一个错误而不是一份空报告：把「查不到」说成「一切正常」
// 是这个工具最不该犯的错。
var ErrHostStatusUnavailable = errors.New("pigruntime: runtime record is not available")

// RuntimeStatusReader 是这个只读工具需要的最小注册表读端口。
//
// 它比 RuntimeMgmtStore 窄：写端口对这个工具没有意义，而端口越宽，
// 「这个工具能碰到什么」这个问题就越难回答。
type RuntimeStatusReader interface {
	// GetRuntime 按 RuntimeID 取注册行；不存在时返回
	// ErrRuntimeRecordMissing。
	GetRuntime(runtimeID string) (model.RuntimeRecord, error)
}

// HostStatusDispatcher 是 opskeeper.host.status 的生产实现。
type HostStatusDispatcher struct {
	store     RuntimeStatusReader
	runtimeID string
}

var _ ToolDispatcher = (*HostStatusDispatcher)(nil)

// NewHostStatusDispatcher 构造只读工具。store 为 nil 或 runtimeID 为空
// 都是装配错误：没有注册行的工具回答不了任何问题。
func NewHostStatusDispatcher(store RuntimeStatusReader, runtimeID string) (*HostStatusDispatcher, error) {
	if store == nil || runtimeID == "" {
		return nil, ErrInvalidContract
	}
	return &HostStatusDispatcher{store: store, runtimeID: runtimeID}, nil
}

// hostStatusPayload 是工具返回的 JSON 形状。字段都是 Manager 自己写下的
// 注册事实，没有一个来自子进程。
type hostStatusPayload struct {
	RuntimeID          string `json:"runtime_id"`
	Kind               string `json:"kind"`
	Profile            string `json:"profile"`
	Version            string `json:"version"`
	ArtifactDigest     string `json:"artifact_digest"`
	CapabilityDigest   string `json:"capability_digest"`
	Health             string `json:"health"`
	HealthReason       string `json:"health_reason,omitempty"`
	LastHeartbeatAt    string `json:"last_heartbeat_at,omitempty"`
	DeploymentLocation string `json:"deployment_location"`
	Owner              string `json:"owner"`
	TotalSlots         int    `json:"total_slots"`
	FreeSlots          int    `json:"free_slots"`
	ActiveTasks        int    `json:"active_tasks"`
}

// Dispatch 执行一次查询，返回一段 JSON 文本。
//
// 工具身份先对一次：分发器按稳定身份找自己，而不是按调用方说的名字跑
// 任何实现——调用方的说法是它自己的主张，不是授权。
func (d *HostStatusDispatcher) Dispatch(
	_ context.Context,
	tool ResolvedTool,
	_ ToolCallRequest,
) (string, error) {
	if tool.StableToolID != HostStatusToolID {
		return "", fmt.Errorf("%w: %q", ErrHostStatusUnknownTool, tool.StableToolID)
	}
	record, err := d.store.GetRuntime(d.runtimeID)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrHostStatusUnavailable, err)
	}
	payload := hostStatusPayload{
		RuntimeID:          record.RuntimeID,
		Kind:               string(record.Kind),
		Profile:            record.Profile,
		Version:            record.ObservedVersion,
		ArtifactDigest:     record.ArtifactDigest,
		CapabilityDigest:   record.CapabilityDigest,
		Health:             string(record.EvaluateHealth(time.Now().UTC())),
		HealthReason:       record.HealthReason,
		DeploymentLocation: record.DeploymentLocation,
		Owner:              record.Owner,
		TotalSlots:         record.TotalSlots,
		FreeSlots:          record.FreeSlots,
		ActiveTasks:        record.ActiveTasks,
	}
	if record.LastHeartbeatAt != nil {
		payload.LastHeartbeatAt = record.LastHeartbeatAt.UTC().Format(time.RFC3339)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("pigruntime: encode host status: %w", err)
	}
	return string(encoded), nil
}
