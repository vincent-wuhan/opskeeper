//go:build e2e

// Catalog: G7 — delivery retry worker 全链路（HTTP 层）。单测
// core/manager/biz/alert/retry_test.go 已钉死 RetryWorker 语义
// (MaxAttempts=5、per-row 线性退避、resolved 兜底)；这里补 e2e：
// 真 manager 进程里 规则 fire → MaybeNotify 落 delivery 行 →
// webhook 真发 HTTP 到一个恒 500 的 mock 渠道 → retry worker 逐次
// 重试 → attempt_count 耗尽后 status=failed 终态，
// notification_failed 事件逐次入 alert_events。
//
// 触发与断言链路：
//  1. metric_raw 规则 + FakeProm 向量（E1 同款）→ incident fire，
//     第一跳真发到 FakeFailingHook（恒 500）→ delivery 行
//     status=failed, attempt_count=1。
//  2. silence 掉 incident：notify 从不成功 → MarkNotified 不发生 →
//     cooldown 永不生效，若不 silence，每个 evaluator tick 都会新落
//     一条 delivery 行。silence 后 RecordFiring 走 bump 路径且
//     matchSilence 命中 → MaybeNotify 早退，delivery 行集合固定，
//     incident 也不会被 resolve（retryOne 的 resolved 兜底不会把行
//     洗成 success）。
//  3. 驱动重试时钟：worker 的退避基准 BackoffPerAttempt 是硬编码
//     1m（main.go 未接 env 覆盖），自然 5 次耗尽要 ~10 分钟，超出
//     e2e 预算。retryOne 的退避闸门只看 finished_at，所以测试把
//     finished_at 回拨 15 分钟代替真实等待 —— worker 代码、HTTP
//     真发、DB 状态迁移全部照真跑，只有时钟被加速。
//  4. 终态断言：每条 delivery 行 attempt_count=5 且 status=failed
//     （查询侧 attempt_count < maxAttempts 的过滤即终态封顶）；
//     hook 精确收到 5×行数 次 HTTP；事件表 notification_failed =
//     5×行数 且至少一条 reason 带 "retry attempt"（证明是 retry
//     worker 写的，不是首跳）；封顶后静默若干 tick，hook 计数不再
//     增长 —— MaxAttempts 封顶端到端成立。
package e2e

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/tests/e2e/testenv"
)

type g7Delivery struct {
	ID           int64
	Status       string
	AttemptCount int
	ErrorMessage sql.NullString
}

func TestNotify_RetryWorkerExhaustsRetries_G7(t *testing.T) {
	env := testenv.Start(t,
		testenv.WithEnv("OPSKEEPER_ALERT_EVAL_INTERVAL", "2s"),
		testenv.WithEnv("OPSKEEPER_ALERT_ENABLED", "true"),
	)
	pair := env.LoginAdmin()

	// 1. 失败渠道：唯一的 enabled 渠道，指向恒 500 的 mock。
	createStatus, body, err := env.DoJSON("POST", "/api/v1/notification-channels", map[string]any{
		"name":     "e2e-g7-failing",
		"type":     "webhook",
		"endpoint": env.FailHook().URL(),
		"enabled":  true,
	}, pair.AccessToken)
	if err != nil {
		t.Fatalf("create failing channel: %v", err)
	}
	if createStatus != 200 && createStatus != 201 {
		t.Fatalf("create failing channel: status=%d body=%v", createStatus, body)
	}
	channelID := numberToString(body["id"])
	if channelID == "" || channelID == "0" {
		t.Fatalf("create failing channel: id was not a non-zero number-like (got %T %v)", body["id"], body["id"])
	}

	// 2. 触发规则（E1 同款 metric_raw + FakeProm 向量）。
	const (
		ruleKey = "e2e_g7_retry_worker"
		expr    = "fake_g7_retry_metric > 50"
	)
	createRuleStatus, ruleBody, err := env.DoJSON("POST", "/api/v1/alert-rules", map[string]any{
		"rule_key":   ruleKey,
		"kind":       "metric_raw",
		"name":       "E2E G7 retry worker rule",
		"scope_type": "global",
		"join_mode":  "all",
		"severity":   "warning",
		"enabled":    true,
		"spec":       map[string]any{"expr": expr},
	}, pair.AccessToken)
	if err != nil {
		t.Fatalf("create rule: %v", err)
	}
	if createRuleStatus != 200 && createRuleStatus != 201 {
		t.Fatalf("create rule: status=%d body=%v", createRuleStatus, ruleBody)
	}
	env.FakeProm().SetInstant(expr, []testenv.InstantEntry{
		{Labels: map[string]string{}, Value: 95.0},
	})

	// 3. 等 incident fire（首次 fire 会同步走 MaybeNotify → 首跳真发 500）。
	incidentID := ""
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		status, list, err := env.DoJSON("GET", "/api/v1/alerts/incidents", nil, pair.AccessToken)
		if err != nil {
			t.Fatalf("list incidents: %v", err)
		}
		if status != 200 {
			t.Fatalf("list incidents: status=%d body=%v", status, list)
		}
		items, _ := list["items"].([]any)
		for _, it := range items {
			m, _ := it.(map[string]any)
			if m == nil {
				continue
			}
			if r, _ := m["rule_key"].(string); r == ruleKey {
				incidentID = numberToString(m["id"])
				break
			}
		}
		if incidentID != "" && incidentID != "0" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if incidentID == "" {
		_, list, _ := env.DoJSON("GET", "/api/v1/alerts/incidents", nil, pair.AccessToken)
		t.Fatalf("no incident with rule_key=%q within 45s (hook got %d POSTs); list=%v", ruleKey, env.FailHook().Count(), list)
	}

	// 4. Silence 掉 incident，冻结 delivery 行集合（见文件头注释）。
	silStatus, silBody, err := env.DoJSON("POST", "/api/v1/alerts/incidents/"+incidentID+"/silence", map[string]any{
		"until":  "45m",
		"reason": "e2e g7: freeze deliveries while the retry worker drains",
	}, pair.AccessToken)
	if err != nil {
		t.Fatalf("silence incident: %v", err)
	}
	if silStatus != 200 {
		t.Fatalf("silence incident: status=%d body=%v", silStatus, silBody)
	}
	if got, _ := silBody["status"].(string); got != "silenced" {
		t.Errorf("incident status after silence = %q, want silenced (body=%v)", got, silBody)
	}

	// 5. 驱动重试时钟直到每条 delivery 行 attempt_count 耗尽。
	db, dbErr := env.DB()
	if dbErr != nil {
		t.Fatalf("explore db: %v", dbErr)
	}
	backdated := time.Now().Add(-15 * time.Minute)
	driveDeadline := time.Now().Add(120 * time.Second)
	var rows []g7Delivery
	for {
		rows, err = loadG7Deliveries(db, incidentID)
		if err != nil {
			t.Fatalf("load deliveries: %v", err)
		}
		allDone := len(rows) > 0
		for _, d := range rows {
			switch {
			case d.AttemptCount >= 5:
				if d.Status != "failed" {
					t.Fatalf("delivery %d hit attempt cap with status=%q, want failed", d.ID, d.Status)
				}
			case d.Status == "failed":
				// 回拨 finished_at，让下一次 worker tick 立刻够到
				// 退避闸门（真实等待是 attempt_count×1m）。
				if _, err := db.Exec(
					"UPDATE notification_deliveries SET finished_at = ? WHERE id = ? AND status = 'failed' AND attempt_count < 5 AND deleted_at IS NULL",
					backdated, d.ID,
				); err != nil {
					t.Fatalf("backdate finished_at for delivery %d: %v", d.ID, err)
				}
				allDone = false
			default:
				// pending（首跳仍在途）——等下一轮。
				allDone = false
			}
		}
		if allDone {
			break
		}
		if time.Now().After(driveDeadline) {
			t.Fatalf("deliveries did not exhaust retries in 120s; rows=%v hook=%d", rows, env.FailHook().Count())
		}
		time.Sleep(300 * time.Millisecond)
	}

	// 6. 终态断言：每条行 5 次尝试、failed、错误消息带上游 500。
	for _, d := range rows {
		if d.AttemptCount != 5 {
			t.Errorf("delivery %d attempt_count = %d, want 5 (exactly MaxAttempts)", d.ID, d.AttemptCount)
		}
		if d.Status != "failed" {
			t.Errorf("delivery %d status = %q, want failed after exhaustion", d.ID, d.Status)
		}
		if !d.ErrorMessage.Valid || !strings.Contains(d.ErrorMessage.String, "unexpected status") {
			t.Errorf("delivery %d error_message = %v, want the upstream 500 propagated", d.ID, d.ErrorMessage)
		}
	}

	// 7. hook 精确收到 5×行数 次真发。
	wantSends := 5 * len(rows)
	if got := env.FailHook().Count(); got != wantSends {
		t.Errorf("failing hook received %d POSTs, want %d (5 attempts × %d delivery rows)", got, wantSends, len(rows))
	}
	for i, b := range env.FailHook().Bodies() {
		if len(b) == 0 {
			t.Errorf("hook POST #%d carried an empty body — retries must re-send the real payload", i)
		}
	}

	// 8. 封顶静默：再等 3 个 worker tick，hook 计数与行状态不再变化。
	quietBefore := env.FailHook().Count()
	time.Sleep(7 * time.Second)
	if got := env.FailHook().Count(); got != quietBefore {
		t.Errorf("hook kept receiving POSTs after MaxAttempts exhaustion: %d → %d — the cap is not terminal", quietBefore, got)
	}
	after, err := loadG7Deliveries(db, incidentID)
	if err != nil {
		t.Fatalf("reload deliveries: %v", err)
	}
	if len(after) != len(rows) {
		t.Errorf("delivery row count changed after silence: %d → %d", len(rows), len(after))
	}

	// 9. alert_events：notification_failed 逐次入表，且 retry worker
	//    的条目可辨认；全程无 notification_sent。
	evStatus, evBody, err := env.DoJSON("GET", "/api/v1/alerts/incidents/"+incidentID+"/events?limit=200", nil, pair.AccessToken)
	if err != nil {
		t.Fatalf("list incident events: %v", err)
	}
	if evStatus != 200 {
		t.Fatalf("list incident events: status=%d body=%v", evStatus, evBody)
	}
	items, _ := evBody["items"].([]any)
	failedEvents, sentEvents, retryMarked := 0, 0, 0
	for _, it := range items {
		m, _ := it.(map[string]any)
		if m == nil {
			continue
		}
		switch et, _ := m["event_type"].(string); et {
		case "notification_failed":
			failedEvents++
			if reason, _ := m["reason"].(string); strings.Contains(reason, "retry attempt") {
				retryMarked++
			}
		case "notification_sent":
			sentEvents++
		}
	}
	if failedEvents != wantSends {
		t.Errorf("notification_failed events = %d, want %d (one per attempt)", failedEvents, wantSends)
	}
	if sentEvents != 0 {
		t.Errorf("notification_sent events = %d, want 0 (every attempt failed)", sentEvents)
	}
	if retryMarked == 0 {
		t.Errorf("no notification_failed event carries a 'retry attempt' reason — retry-worker path never wrote the timeline")
	}
}

// loadG7Deliveries reads the incident's delivery rows straight from the
// shared e2e MySQL schema. The retry backoff guard lives in
// finished_at (retry.go), which no API exposes — this is the one place
// the e2e leaves the HTTP surface, and it reads the same columns the
// worker does.
func loadG7Deliveries(db *sql.DB, incidentID string) ([]g7Delivery, error) {
	rs, err := db.Query(
		"SELECT id, status, attempt_count, error_message FROM notification_deliveries WHERE incident_id = ? AND deleted_at IS NULL ORDER BY id ASC",
		incidentID,
	)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []g7Delivery{}
	for rs.Next() {
		var d g7Delivery
		if err := rs.Scan(&d.ID, &d.Status, &d.AttemptCount, &d.ErrorMessage); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rs.Err()
}
