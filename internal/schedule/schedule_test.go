package schedule

import (
	"strings"
	"testing"
	"time"
)

func TestCalendarNextOccurrenceRespectsTimezoneAndDST(t *testing.T) {
	// Spring forward in America/New_York: 2026-03-08 02:30 does not exist; advances to 03:00 EDT.
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	beforeGap := time.Date(2026, 3, 8, 1, 0, 0, 0, loc)
	next, key, ok, err := NextOccurrence("calendar", "daily 02:30", "America/New_York", beforeGap)
	if err != nil || !ok {
		t.Fatalf("NextOccurrence DST gap: ok=%v err=%v", ok, err)
	}
	localNext := next.In(loc)
	if localNext.Hour() != 3 || localNext.Minute() != 0 {
		t.Fatalf("expected DST gap shift to 03:00, got %s", localNext)
	}
	if key != "2026-03-08T02:30@America/New_York" {
		t.Fatalf("key = %q", key)
	}

	// Weekly schedule picks next matching weekday.
	mondayMorning := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC) // Monday
	nextWeekly, _, ok, err := NextOccurrence("calendar", "weekly Mon,Wed,Fri 09:00", "UTC", mondayMorning)
	if err != nil || !ok {
		t.Fatalf("NextOccurrence weekly: ok=%v err=%v", ok, err)
	}
	if nextWeekly.Weekday() != time.Wednesday || nextWeekly.Hour() != 9 {
		t.Fatalf("next weekly = %s, want Wednesday 09:00", nextWeekly)
	}
}

func TestPlanDueTaskCollapsesMisfiresForRunOnceAndSkipsForSkip(t *testing.T) {
	due := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	plan, err := PlanDueTask("calendar", "daily 09:00", "UTC", "run_once", due, now)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.ShouldRun || !plan.IsMisfire {
		t.Fatalf("expected misfire run_once plan, got %+v", plan)
	}
	if !strings.HasPrefix(plan.OccurrenceKey, "2026-12-28T09:00@UTC") {
		t.Fatalf("expected latest collapsed occurrence 2026-12-28T09:00@UTC, got %q", plan.OccurrenceKey)
	}
	if plan.DisableAfter || !strings.HasPrefix(plan.NextRunAt, "2026-12-29T09:00:00") {
		t.Fatalf("unexpected next run = %+v", plan)
	}

	skipped, err := PlanDueTask("calendar", "daily 09:00", "UTC", "skip", due, now)
	if err != nil {
		t.Fatal(err)
	}
	if skipped.ShouldRun || skipped.DisableAfter || !strings.HasPrefix(skipped.NextRunAt, "2026-12-29T09:00:00") {
		t.Fatalf("unexpected skip plan = %+v", skipped)
	}

	oncePlan, err := PlanDueTask("once", "2026-12-25T09:00:00Z", "UTC", "run_once", due, now)
	if err != nil {
		t.Fatal(err)
	}
	if !oncePlan.ShouldRun || !oncePlan.DisableAfter || oncePlan.NextRunAt != "" {
		t.Fatalf("unexpected once plan = %+v", oncePlan)
	}
}
