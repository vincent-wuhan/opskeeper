// Package usagebudget is the budget evaluator for ai_budgets
// (ai-observability D6, tasks 4.3-4.5): the periodStart arithmetic, the
// over-limit decision over the usage ledger, and the two things D6 lets
// an over-limit budget do.
//
// It enforces nothing by itself, and that is the design (D6: "超限动作不
// 新建拦截执行器"):
//
//	alert  one warning incident through alert.Usecase.RecordFiring — the
//	       same path RecordSchedulerMissedRun takes — so the existing
//	       notify / acknowledge / resolve / silence loop owns it.
//	block  one proposal through approval.Usecase.Propose. A human decides
//	       whether the flow is cut. Only an APPROVED proposal sets
//	       Blocked, and only Blocked makes Allow refuse.
//
// It owns no goroutine, ticker or scheduler. EvaluateAll is a pure
// entry point the composition root's cron calls.
//
// The two collaborators are narrow interfaces this package declares
// (the same shape alert.Investigator and approval.Gate take), because
// importing biz/alert or biz/approval from here would make two subsystems
// of one module depend on each other's usecase types for the sake of one
// method each.
package usagebudget

import (
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// PeriodStart returns the half-open window [start, end) of the period
// that contains at, in UTC.
//
//	daily    [00:00 UTC of at's date, next midnight)
//	weekly   [Monday 00:00 UTC, next Monday 00:00 UTC)
//	monthly  [00:00 UTC on the 1st, 00:00 UTC on the 1st of next month)
//
// Why UTC and fixed: the ledger's ts is UTC, so a UTC window makes a
// row's membership a property of the row. A window cut on a local
// timezone would make it a property of the observer — the same attempt
// would fall on Tuesday for one operator and on Wednesday for another,
// and the same budget would total differently depending on who asked. A
// deployment-local timezone would additionally move the boundary when
// the server's TZ changes, silently re-partitioning history.
//
// Both ends are returned rather than a length, because the periods are
// not a fixed number of hours: a month is 28-31 days, and a weekly
// window crosses a month boundary without caring.
//
// An unknown period yields the zero time for both ends. The signature is
// the one the task names — two times and nothing else — so the failure
// is a value rather than an error; every caller reaches this through
// Validate or the evaluator, both of which refuse an undeclared period
// before asking for a window. ValidPeriod is the predicate for a caller
// that does not have that guarantee.
//
// at is normalised to UTC, so a caller holding a local time gets the
// same answer as one holding the same instant in UTC.
func PeriodStart(period string, at time.Time) (time.Time, time.Time) {
	at = at.UTC()
	day := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC)
	switch period {
	case model.BudgetPeriodDaily:
		return day, day.AddDate(0, 0, 1)
	case model.BudgetPeriodWeekly:
		// time.Weekday: Sunday = 0. Monday-based offset, so Monday maps
		// to 0 days back and Sunday to 6.
		monday := day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
		return monday, monday.AddDate(0, 0, 7)
	case model.BudgetPeriodMonthly:
		first := time.Date(at.Year(), at.Month(), 1, 0, 0, 0, 0, time.UTC)
		return first, first.AddDate(0, 1, 0)
	}
	return time.Time{}, time.Time{}
}

// ValidPeriod reports whether period is a declared one.
func ValidPeriod(period string) bool {
	switch period {
	case model.BudgetPeriodDaily, model.BudgetPeriodWeekly, model.BudgetPeriodMonthly:
		return true
	}
	return false
}
