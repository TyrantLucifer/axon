package scheduler

import (
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func TestParseCronAndNext(t *testing.T) {
	loc := LoadLocation("Asia/Shanghai")

	spec, err := ParseCron("30 9 * * 1-5")
	if err != nil {
		t.Fatalf("ParseCron failed: %v", err)
	}
	// Friday 2026-12-18 09:30 -> next should be Monday 2026-12-21 09:30
	from := time.Date(2026, 12, 18, 9, 30, 0, 0, loc)
	next, err := spec.Next(from)
	if err != nil {
		t.Fatalf("Next failed: %v", err)
	}
	want := time.Date(2026, 12, 21, 9, 30, 0, 0, loc)
	if !next.Equal(want) {
		t.Fatalf("got %v, want %v", next, want)
	}

	// Step interval */15
	spec15, err := ParseCron("*/15 * * * *")
	if err != nil {
		t.Fatalf("ParseCron */15 failed: %v", err)
	}
	times, err := spec15.NextN(time.Date(2026, 12, 14, 19, 10, 0, 0, loc), 3)
	if err != nil || len(times) != 3 {
		t.Fatalf("NextN failed: times=%v err=%v", times, err)
	}
	if times[0].Minute() != 15 || times[1].Minute() != 30 || times[2].Minute() != 45 {
		t.Fatalf("unexpected minutes: %v", times)
	}

	// Named weekdays & Sunday=7
	specSun, err := ParseCron("0 10 * * 7")
	if err != nil {
		t.Fatalf("ParseCron dow=7 failed: %v", err)
	}
	nextSun, err := specSun.Next(time.Date(2026, 12, 14, 12, 0, 0, 0, loc)) // Monday
	if err != nil {
		t.Fatalf("Next sunday failed: %v", err)
	}
	if nextSun.Weekday() != time.Sunday || nextSun.Hour() != 10 {
		t.Fatalf("expected Sunday 10:00, got %v", nextSun)
	}

	if _, err := ParseCron("61 * * * *"); err == nil {
		t.Fatalf("expected error for minute 61")
	}
	if _, err := ParseCron("* * *"); err == nil {
		t.Fatalf("expected error for 3 fields")
	}
}

func TestDescribeSchedule(t *testing.T) {
	if got := DescribeSchedule(core.ScheduleKindCron, "0 9 * * 1-5", nil, DefaultTimezone); got != "工作日 09:00" {
		t.Fatalf("unexpected desc: %q", got)
	}
	if got := DescribeSchedule(core.ScheduleKindCron, "*/30 * * * *", nil, DefaultTimezone); got != "每 30 分钟" {
		t.Fatalf("unexpected desc: %q", got)
	}
	if got := DescribeSchedule(core.ScheduleKindCron, "0 9,18 * * 1-5", nil, DefaultTimezone); got != "工作日 09:00 / 18:00" {
		t.Fatalf("unexpected desc: %q", got)
	}
}
