//go:build e2e

// Catalog: G2 — 测试通道按钮端到端。POST /v1/notification-channels/{id}/test
// 是 SPA /settings/notifications 上「Test」按钮的后端。断言两件事：
//
//  1. 真发一条到目标 — handler 用 BuildSenderFromChannel 直发
//     (core/manager/service/alert/service.go TestChannel)，不经
//     OPSKEEPER_NOTIFY_ENABLED 总开关。给一个指向 FakeSlack 的渠道，
//     断言 fake 收到恰好一条 payload，且 body 里的探测文案带着我们的
//     渠道名（证明发的是这条测试消息本身，不是别的流量）。
//  2. 响应含送达结果 — ChannelTestResult{accepted, message}。成功侧
//     accepted=true；失败侧（指向一个恒 500 的 endpoint）accepted=false
//     且 message 原样携带上游错误，HTTP 仍是 200 —— 按钮把失败报告
//     给操作者，而不是把 500 抛给 SPA。
//
// G3 (notify_slack_test.go) 已覆盖 testChannel 路径的 Slack 富格式
// payload 断言；这里只断言「按钮语义」本身，不重复 payload 形状。
package e2e

import (
	"strings"
	"testing"

	"github.com/vincent-wuhan/opskeeper/tests/e2e/testenv"
)

func TestNotify_ChannelTestButton_G2(t *testing.T) {
	env := testenv.Start(t)
	pair := env.LoginAdmin()

	// 1. 成功侧：channel 指向 fake Slack → test → accepted=true + 一条真投递。
	createStatus, body, err := env.DoJSON("POST", "/api/v1/notification-channels", map[string]any{
		"name":     "e2e-g2-ok",
		"type":     "slack",
		"endpoint": env.FakeSlack().WebhookURL(),
		"enabled":  true,
	}, pair.AccessToken)
	if err != nil {
		t.Fatalf("create ok-channel: %v", err)
	}
	if createStatus != 200 && createStatus != 201 {
		t.Fatalf("create ok-channel: status=%d body=%v", createStatus, body)
	}
	okID := numberToString(body["id"])
	if okID == "" || okID == "0" {
		t.Fatalf("create ok-channel: id was not a non-zero number-like (got %T %v)", body["id"], body["id"])
	}

	testStatus, testBody, err := env.DoJSON("POST", "/api/v1/notification-channels/"+okID+"/test", nil, pair.AccessToken)
	if err != nil {
		t.Fatalf("test ok-channel: %v", err)
	}
	if testStatus != 200 {
		t.Fatalf("test ok-channel: status=%d body=%v", testStatus, testBody)
	}
	if got, _ := testBody["accepted"].(bool); got != true {
		t.Errorf("test response accepted = %v, want true (body=%v)", got, testBody)
	}
	if msg, _ := testBody["message"].(string); strings.TrimSpace(msg) == "" {
		t.Errorf("test response message empty — the button must report the delivery outcome (body=%v)", testBody)
	}

	caps := env.FakeSlack().Captures()
	if len(caps) != 1 {
		t.Fatalf("expected exactly 1 Slack POST from the test button, got %d", len(caps))
	}
	text, _ := caps[0].Body["text"].(string)
	if !strings.Contains(text, "e2e-g2-ok") {
		t.Errorf("Slack probe payload text = %q, want it to carry the channel name", text)
	}

	// 2. 失败侧：channel 指向恒 500 的 endpoint → test → accepted=false，
	//    message 带上游错误；按钮路径本身仍 200。
	failStatus, failBody, err := env.DoJSON("POST", "/api/v1/notification-channels", map[string]any{
		"name":     "e2e-g2-fail",
		"type":     "slack",
		"endpoint": env.FailHook().URL(),
		"enabled":  true,
	}, pair.AccessToken)
	if err != nil {
		t.Fatalf("create fail-channel: %v", err)
	}
	if failStatus != 200 && failStatus != 201 {
		t.Fatalf("create fail-channel: status=%d body=%v", failStatus, failBody)
	}
	failID := numberToString(failBody["id"])
	if failID == "" || failID == "0" {
		t.Fatalf("create fail-channel: id was not a non-zero number-like (got %T %v)", failBody["id"], failBody["id"])
	}

	failTestStatus, failTestBody, err := env.DoJSON("POST", "/api/v1/notification-channels/"+failID+"/test", nil, pair.AccessToken)
	if err != nil {
		t.Fatalf("test fail-channel: %v", err)
	}
	if failTestStatus != 200 {
		t.Fatalf("test fail-channel must report the upstream failure in the 200 body, got status=%d body=%v", failTestStatus, failTestBody)
	}
	if got, _ := failTestBody["accepted"].(bool); got != false {
		t.Errorf("fail-channel test response accepted = %v, want false (body=%v)", got, failTestBody)
	}
	msg, _ := failTestBody["message"].(string)
	if strings.TrimSpace(msg) == "" {
		t.Errorf("fail-channel test response message empty — operator needs the upstream error verbatim (body=%v)", failTestBody)
	}
	if !strings.Contains(msg, "unexpected status") {
		t.Errorf("fail-channel test response message = %q, want it to carry the upstream 500 (webhook.go: %q)", msg, "unexpected status: ...")
	}
	if got := env.FailHook().Count(); got != 1 {
		t.Errorf("failing hook received %d POSTs, want exactly 1 (the button's real send attempt)", got)
	}
}
