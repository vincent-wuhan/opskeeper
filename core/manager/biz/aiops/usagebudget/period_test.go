package usagebudget

import (
	"testing"
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

func utc(y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// A date and the window that must contain it.
var periodCases = []struct {
	name   string
	period string
	at     time.Time
	start  time.Time
	end    time.Time
}{
	// daily
	{"daily exactly midnight is inside its own day", model.BudgetPeriodDaily,
		utc(2026, 12, 10), utc(2026, 12, 10), utc(2026, 12, 11)},
	{"daily one ns before midnight is the day before", model.BudgetPeriodDaily,
		utc(2026, 12, 11).Add(-time.Nanosecond), utc(2026, 12, 10), utc(2026, 12, 11)},
	{"daily end of year -> Jan 1", model.BudgetPeriodDaily,
		utc(2026, 12, 31).Add(23 * time.Hour), utc(2026, 12, 31), utc(2027, 1, 1)},
	{"daily leap day has its own window", model.BudgetPeriodDaily,
		utc(2028, 2, 29).Add(time.Hour), utc(2028, 2, 29), utc(2028, 3, 1)},

	// weekly
	{"weekly exactly Monday 00:00 starts a new week", model.BudgetPeriodWeekly,
		utc(2026, 12, 7), // a Monday
		utc(2026, 12, 7), utc(2026, 12, 14)},
	{"weekly Sunday end is still the Monday-before window", model.BudgetPeriodWeekly,
		utc(2026, 12, 13).Add(23*time.Hour + 59*time.Minute), // Sunday
		utc(2026, 12, 7), utc(2026, 12, 14)},
	{"weekly Sunday to Monday boundary", model.BudgetPeriodWeekly,
		utc(2026, 12, 14), // Monday
		utc(2026, 12, 14), utc(2026, 12, 21)},
	{"weekly crosses a month boundary inside one window", model.BudgetPeriodWeekly,
		utc(2026, 11, 1), // a Sunday; its Monday is Oct 26
		utc(2026, 10, 26), utc(2026, 11, 2)},
	{"weekly crosses a year boundary", model.BudgetPeriodWeekly,
		utc(2027, 1, 3), // a Sunday; its Monday is Dec 28 2026
		utc(2026, 12, 28), utc(2027, 1, 4)},

	// monthly
	{"monthly exactly the first 00:00 starts a new month", model.BudgetPeriodMonthly,
		utc(2026, 12, 1), utc(2026, 12, 1), utc(2027, 1, 1)},
	{"monthly Dec -> Jan is a year boundary, not a month 13", model.BudgetPeriodMonthly,
		utc(2026, 12, 31).Add(23 * time.Hour), utc(2026, 12, 1), utc(2027, 1, 1)},
	{"monthly February in a leap year is 29 days", model.BudgetPeriodMonthly,
		utc(2028, 2, 10), utc(2028, 2, 1), utc(2028, 3, 1)},
	{"monthly February in a common year is 28 days", model.BudgetPeriodMonthly,
		utc(2027, 2, 10), utc(2027, 2, 1), utc(2027, 3, 1)},
}

func TestPeriodStart(t *testing.T) {
	for _, c := range periodCases {
		t.Run(c.name, func(t *testing.T) {
			start, end := PeriodStart(c.period, c.at)
			if !start.Equal(c.start) {
				t.Errorf("start = %s, want %s", start, c.start)
			}
			if !end.Equal(c.end) {
				t.Errorf("end = %s, want %s", end, c.end)
			}
			if !c.at.Before(end) || c.at.Before(start) {
				t.Errorf("at %s not inside [%s, %s)", c.at, start, end)
			}
		})
	}
}

// The window is a property of the instant, not of the observer: the same
// moment expressed in another zone gets the same UTC window. A local-cut
// window would put 07:00 Asia/Shanghai on the next day.
func TestPeriodStart_IsUTCNotLocal(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skipf("no tzdata: %v", err)
	}
	// 2026-12-10 07:00 +08:00 == 2026-12-09 23:00 UTC.
	local := time.Date(2026, 12, 10, 7, 0, 0, 0, shanghai)
	asUTC := local.UTC()

	start, end := PeriodStart(model.BudgetPeriodDaily, local)
	if want := utc(2026, 12, 9); !start.Equal(want) {
		t.Errorf("start = %s, want the UTC day %s", start, want)
	}
	if want := utc(2026, 12, 10); !end.Equal(want) {
		t.Errorf("end = %s, want %s", end, want)
	}
	s2, e2 := PeriodStart(model.BudgetPeriodDaily, asUTC)
	if !s2.Equal(start) || !e2.Equal(end) {
		t.Errorf("local and UTC readings disagree: [%s,%s) vs [%s,%s)", start, end, s2, e2)
	}
}

// The next window starts exactly where this one ends: no gap an attempt
// could fall through, no overlap where one would be counted twice.
func TestPeriodStart_WindowsTile(t *testing.T) {
	at := utc(2026, 1, 1)
	for i := 0; i < 800; i++ {
		for _, p := range []string{model.BudgetPeriodDaily, model.BudgetPeriodWeekly, model.BudgetPeriodMonthly} {
			_, e := PeriodStart(p, at)
			s2, e2 := PeriodStart(p, e)
			if !s2.Equal(e) {
				t.Fatalf("%s: window of %s starts at %s, want %s", p, e, s2, e)
			}
			if !e2.After(s2) {
				t.Fatalf("%s: empty window at %s", p, e)
			}
		}
		at = at.Add(29 * time.Hour)
	}
}

func TestPeriodStart_UndeclaredPeriodIsZero(t *testing.T) {
	s, e := PeriodStart("yearly", utc(2026, 12, 10))
	if !s.IsZero() || !e.IsZero() {
		t.Errorf("undeclared period = [%s, %s), want zero", s, e)
	}
	if ValidPeriod("yearly") || ValidPeriod("") {
		t.Error("ValidPeriod accepted an undeclared period")
	}
	for _, p := range []string{"daily", "weekly", "monthly"} {
		if !ValidPeriod(p) {
			t.Errorf("ValidPeriod(%q) = false", p)
		}
	}
}
