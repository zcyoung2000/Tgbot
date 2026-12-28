package schedule

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

func NewID(prefix string) string {
	var raw [6]byte
	_, _ = rand.Read(raw[:])
	return prefix + "-" + hex.EncodeToString(raw[:])
}

func ParseTimezone(tzName string) (string, *time.Location, error) {
	name := strings.TrimSpace(tzName)
	if name == "" {
		return "UTC", time.UTC, nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return "", nil, fmt.Errorf("invalid timezone %q: %w", name, err)
	}
	return name, loc, nil
}

func ValidateSpec(scheduleKind, spec, tzName string, now time.Time) (nextUTC time.Time, err error) {
	tzName, loc, err := ParseTimezone(tzName)
	if err != nil {
		return time.Time{}, err
	}
	switch scheduleKind {
	case "once":
		at, err := parseOnceTime(spec, loc)
		if err != nil {
			return time.Time{}, err
		}
		if !at.After(now) {
			return time.Time{}, errors.New("one-time schedule must be in the future")
		}
		return at.UTC(), nil
	case "interval":
		d, err := time.ParseDuration(strings.TrimSpace(spec))
		if err != nil || d < time.Minute {
			return time.Time{}, errors.New("interval must be a duration of at least 1m (for example 30m or 2h)")
		}
		return now.UTC().Add(d), nil
	case "calendar":
		if _, _, err := parseCalendarSpec(spec); err != nil {
			return time.Time{}, err
		}
		next, _, ok, err := NextOccurrence("calendar", spec, tzName, now)
		if err != nil || !ok {
			return time.Time{}, fmt.Errorf("compute next calendar run: %v", err)
		}
		return next, nil
	default:
		return time.Time{}, fmt.Errorf("unsupported schedule kind %q", scheduleKind)
	}
}

func parseOnceTime(spec string, loc *time.Location) (time.Time, error) {
	trimmed := strings.TrimSpace(spec)
	if t, err := time.Parse(time.RFC3339, trimmed); err == nil {
		return t, nil
	}
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, trimmed, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid timestamp %q (use RFC3339 or YYYY-MM-DD HH:MM)", spec)
}

var weekdayNames = map[string]time.Weekday{
	"sun": time.Sunday, "sunday": time.Sunday,
	"mon": time.Monday, "monday": time.Monday,
	"tue": time.Tuesday, "tues": time.Tuesday, "tuesday": time.Tuesday,
	"wed": time.Wednesday, "wednesday": time.Wednesday,
	"thu": time.Thursday, "thur": time.Thursday, "thurs": time.Thursday, "thursday": time.Thursday,
	"fri": time.Friday, "friday": time.Friday,
	"sat": time.Saturday, "saturday": time.Saturday,
}

type calendarRule struct {
	days   []time.Weekday // nil means every day
	hour   int
	minute int
}

func parseCalendarSpec(spec string) (calendarRule, string, error) {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(spec)))
	if len(fields) < 2 {
		return calendarRule{}, "", fmt.Errorf("invalid calendar spec %q (expected 'daily HH:MM' or 'weekly Mon,Wed HH:MM')", spec)
	}
	var days []time.Weekday
	var clock string
	switch fields[0] {
	case "daily":
		if len(fields) != 2 {
			return calendarRule{}, "", fmt.Errorf("invalid daily spec %q", spec)
		}
		clock = fields[1]
	case "weekly":
		if len(fields) != 3 {
			return calendarRule{}, "", fmt.Errorf("invalid weekly spec %q", spec)
		}
		for _, part := range strings.Split(fields[1], ",") {
			d, ok := weekdayNames[strings.TrimSpace(part)]
			if !ok {
				return calendarRule{}, "", fmt.Errorf("invalid weekday %q", part)
			}
			if !slices.Contains(days, d) {
				days = append(days, d)
			}
		}
		if len(days) == 0 {
			return calendarRule{}, "", errors.New("weekly schedule requires at least one weekday")
		}
		clock = fields[2]
	default:
		return calendarRule{}, "", fmt.Errorf("unsupported calendar rule %q", fields[0])
	}
	hStr, mStr, ok := strings.Cut(clock, ":")
	if !ok {
		return calendarRule{}, "", fmt.Errorf("invalid time %q (expected HH:MM)", clock)
	}
	hour, err1 := strconv.Atoi(hStr)
	minute, err2 := strconv.Atoi(mStr)
	if err1 != nil || err2 != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return calendarRule{}, "", fmt.Errorf("invalid time %q (expected 00:00..23:59)", clock)
	}
	return calendarRule{days: days, hour: hour, minute: minute}, fmt.Sprintf("%02d:%02d", hour, minute), nil
}

// resolveLocalDateTime constructs the wall-clock time on (year, month, day) at
// hour:minute in loc.
//   - If the wall-clock time falls in a DST spring-forward gap (does not exist),
//     it advances to the first valid instant after the gap on that date.
//   - If it falls in a DST fall-back overlap (occurs twice), Go's time.Date
//     returns the first occurrence consistently, and the canonical local
//     occurrence key prevents running twice.
func resolveLocalDateTime(year int, month time.Month, day, hour, minute int, loc *time.Location) time.Time {
	candidate := time.Date(year, month, day, hour, minute, 0, 0, loc)
	if candidate.Hour() == hour && candidate.Minute() == minute {
		return candidate
	}
	// Spring-forward gap: find the first minute on this date that moved forward into the new offset.
	start := time.Date(year, month, day, 0, 0, 0, 0, loc)
	for offset := 0; offset < 24*60; offset++ {
		probe := start.Add(time.Duration(offset) * time.Minute)
		if probe.Year() != year || probe.Month() != month || probe.Day() != day {
			continue
		}
		if probe.Hour() > hour || (probe.Hour() == hour && probe.Minute() >= minute) {
			return probe
		}
	}
	return candidate
}

// NextOccurrence returns the next scheduled instant strictly after `after`,
// its canonical occurrence key, and whether a future occurrence exists.
func NextOccurrence(scheduleKind, spec, tzName string, after time.Time) (time.Time, string, bool, error) {
	tzName, loc, err := ParseTimezone(tzName)
	if err != nil {
		return time.Time{}, "", false, err
	}
	switch scheduleKind {
	case "once":
		at, err := parseOnceTime(spec, loc)
		if err != nil {
			return time.Time{}, "", false, err
		}
		if !at.After(after) {
			return time.Time{}, "", false, nil
		}
		key := fmt.Sprintf("once:%s@%s", at.In(loc).Format("2006-01-02T15:04:05"), tzName)
		return at.UTC(), key, true, nil
	case "interval":
		d, err := time.ParseDuration(strings.TrimSpace(spec))
		if err != nil || d < time.Minute {
			return time.Time{}, "", false, errors.New("interval must be at least 1m")
		}
		next := after.UTC().Add(d)
		key := fmt.Sprintf("interval:%s", next.Format(time.RFC3339))
		return next, key, true, nil
	case "calendar":
		rule, _, err := parseCalendarSpec(spec)
		if err != nil {
			return time.Time{}, "", false, err
		}
		localAfter := after.In(loc)
		for dayOffset := 0; dayOffset <= 8; dayOffset++ {
			date := time.Date(localAfter.Year(), localAfter.Month(), localAfter.Day(), 12, 0, 0, 0, loc).AddDate(0, 0, dayOffset)
			if len(rule.days) > 0 && !slices.Contains(rule.days, date.Weekday()) {
				continue
			}
			candidate := resolveLocalDateTime(date.Year(), date.Month(), date.Day(), rule.hour, rule.minute, loc)
			if candidate.After(after) {
				key := fmt.Sprintf("%04d-%02d-%02dT%02d:%02d@%s", date.Year(), date.Month(), date.Day(), rule.hour, rule.minute, tzName)
				return candidate.UTC(), key, true, nil
			}
		}
		return time.Time{}, "", false, errors.New("could not find next calendar occurrence")
	default:
		return time.Time{}, "", false, fmt.Errorf("unsupported schedule kind %q", scheduleKind)
	}
}

// OccurrenceKeyFor returns the canonical occurrence key for a known scheduled instant.
func OccurrenceKeyFor(scheduleKind, spec, tzName string, scheduledAt time.Time) string {
	tzName, loc, err := ParseTimezone(tzName)
	if err != nil {
		return scheduledAt.UTC().Format(time.RFC3339)
	}
	local := scheduledAt.In(loc)
	switch scheduleKind {
	case "once":
		return fmt.Sprintf("once:%s@%s", local.Format("2006-01-02T15:04:05"), tzName)
	case "interval":
		return fmt.Sprintf("interval:%s", scheduledAt.UTC().Format(time.RFC3339))
	default:
		rule, _, err := parseCalendarSpec(spec)
		if err == nil {
			return fmt.Sprintf("%04d-%02d-%02dT%02d:%02d@%s", local.Year(), local.Month(), local.Day(), rule.hour, rule.minute, tzName)
		}
		return fmt.Sprintf("%s@%s", local.Format("2006-01-02T15:04"), tzName)
	}
}

// MisfirePlan describes how to execute or advance a due task at `now`.
type MisfirePlan struct {
	ShouldRun     bool
	Missed        bool
	OccurrenceKey string
	ScheduledAt   time.Time
	NextRunAt     string
	DisableAfter  bool
	IsMisfire     bool
}

const DefaultCatchUpMaxMinutes = 720

// PlanDueTask computes the occurrence to fire (if any) and the next next_run_at
// for a task whose scheduled next_run_at <= now, using the default 12h catch-up window.
func PlanDueTask(scheduleKind, spec, tzName, misfirePolicy string, dueAt, now time.Time) (MisfirePlan, error) {
	return PlanDueTaskWithWindow(scheduleKind, spec, tzName, misfirePolicy, dueAt, now, DefaultCatchUpMaxMinutes)
}

// PlanDueTaskWithWindow computes the occurrence to fire (if any) and the next next_run_at
// using catchUpMaxMinutes (<= 0 disables the window limit; otherwise overdue occurrences
// older than the window are marked Missed).
func PlanDueTaskWithWindow(scheduleKind, spec, tzName, misfirePolicy string, dueAt, now time.Time, catchUpMaxMinutes int) (MisfirePlan, error) {
	if dueAt.After(now) {
		return MisfirePlan{}, nil
	}
	isMisfire := now.Sub(dueAt) > 2*time.Minute
	nextUTC, _, hasNext, err := NextOccurrence(scheduleKind, spec, tzName, now)
	if err != nil {
		return MisfirePlan{}, err
	}
	nextStr := ""
	disableAfter := false
	if hasNext {
		nextStr = nextUTC.UTC().Format(time.RFC3339Nano)
	} else {
		disableAfter = true
	}
	if misfirePolicy == "skip" && isMisfire {
		return MisfirePlan{ShouldRun: false, NextRunAt: nextStr, DisableAfter: disableAfter, IsMisfire: true}, nil
	}

	chosen := dueAt
	// For run_once, collapse multiple missed cycles to the latest due occurrence <= now.
	if scheduleKind == "interval" && isMisfire {
		d, parseErr := time.ParseDuration(strings.TrimSpace(spec))
		if parseErr == nil && d >= time.Minute {
			steps := now.Sub(dueAt) / d
			chosen = dueAt.Add(steps * d)
		}
	} else if scheduleKind != "once" && isMisfire {
		cursor := dueAt
		for step := 0; step < 10000; step++ {
			nextCandidate, _, ok, nextErr := NextOccurrence(scheduleKind, spec, tzName, cursor)
			if nextErr != nil || !ok || nextCandidate.After(now) {
				break
			}
			chosen = nextCandidate
			cursor = nextCandidate
		}
	}
	if isMisfire && catchUpMaxMinutes > 0 && now.Sub(chosen) > time.Duration(catchUpMaxMinutes)*time.Minute {
		return MisfirePlan{
			ShouldRun:     false,
			Missed:        true,
			OccurrenceKey: OccurrenceKeyFor(scheduleKind, spec, tzName, chosen),
			ScheduledAt:   chosen.UTC(),
			NextRunAt:     nextStr,
			DisableAfter:  disableAfter,
			IsMisfire:     true,
		}, nil
	}
	return MisfirePlan{
		ShouldRun:     true,
		OccurrenceKey: OccurrenceKeyFor(scheduleKind, spec, tzName, chosen),
		ScheduledAt:   chosen.UTC(),
		NextRunAt:     nextStr,
		DisableAfter:  disableAfter,
		IsMisfire:     isMisfire,
	}, nil
}
