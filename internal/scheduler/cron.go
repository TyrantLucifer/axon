package scheduler

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

const DefaultTimezone = "Asia/Shanghai"

// CronSpec represents a parsed standard 5-field cron expression:
// minute (0-59), hour (0-23), day-of-month (1-31), month (1-12), day-of-week (0-6, 0=Sunday).
type CronSpec struct {
	Raw     string
	Minute  [60]bool
	Hour    [24]bool
	DOM     [32]bool
	Month   [13]bool
	DOW     [7]bool
	domWild bool
	dowWild bool
}

var monthAliases = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var dowAliases = map[string]int{
	"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
}

// LoadLocation resolves an IANA timezone name, defaulting to Asia/Shanghai (UTC+8 fallback).
func LoadLocation(tz string) *time.Location {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		tz = DefaultTimezone
	}
	if loc, err := time.LoadLocation(tz); err == nil {
		return loc
	}
	return time.FixedZone("CST", 8*3600)
}

// ParseCron parses a standard 5-field cron expression or common @macro.
func ParseCron(expr string) (*CronSpec, error) {
	raw := strings.TrimSpace(expr)
	if raw == "" {
		return nil, fmt.Errorf("Cron 表达式不能为空")
	}
	expanded := raw
	switch strings.ToLower(raw) {
	case "@hourly":
		expanded = "0 * * * *"
	case "@daily", "@midnight":
		expanded = "0 0 * * *"
	case "@weekly":
		expanded = "0 0 * * 0"
	case "@monthly":
		expanded = "0 0 1 * *"
	}

	fields := strings.Fields(expanded)
	if len(fields) != 5 {
		return nil, fmt.Errorf("Cron 表达式必须包含 5 个字段（分 时 日 月 周），例如 \"0 9 * * 1-5\"")
	}

	spec := &CronSpec{
		Raw:     raw,
		domWild: fields[2] == "*" || fields[2] == "?",
		dowWild: fields[4] == "*" || fields[4] == "?",
	}

	if err := parseCronField(fields[0], 0, 59, nil, spec.Minute[:]); err != nil {
		return nil, fmt.Errorf("分钟字段无效 (%s): %w", fields[0], err)
	}
	if err := parseCronField(fields[1], 0, 23, nil, spec.Hour[:]); err != nil {
		return nil, fmt.Errorf("小时字段无效 (%s): %w", fields[1], err)
	}
	if err := parseCronField(fields[2], 1, 31, nil, spec.DOM[:]); err != nil {
		return nil, fmt.Errorf("日期字段无效 (%s): %w", fields[2], err)
	}
	if err := parseCronField(fields[3], 1, 12, monthAliases, spec.Month[:]); err != nil {
		return nil, fmt.Errorf("月份字段无效 (%s): %w", fields[3], err)
	}
	if err := parseCronDOW(fields[4], spec.DOW[:]); err != nil {
		return nil, fmt.Errorf("星期字段无效 (%s): %w", fields[4], err)
	}
	return spec, nil
}

func parseCronField(field string, minVal, maxVal int, aliases map[string]int, bits []bool) error {
	field = strings.TrimSpace(field)
	if field == "*" || field == "?" {
		for i := minVal; i <= maxVal; i++ {
			bits[i] = true
		}
		return nil
	}
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return fmt.Errorf("空分段")
		}
		step := 1
		rangePart := part
		if idx := strings.IndexByte(part, '/'); idx >= 0 {
			rangePart = part[:idx]
			st, err := strconv.Atoi(part[idx+1:])
			if err != nil || st <= 0 {
				return fmt.Errorf("步长必须是正整数")
			}
			step = st
		}

		var start, end int
		if rangePart == "*" || rangePart == "?" {
			start, end = minVal, maxVal
		} else if dash := strings.IndexByte(rangePart, '-'); dash >= 0 {
			a, err := parseCronAtom(rangePart[:dash], aliases)
			if err != nil {
				return err
			}
			b, err := parseCronAtom(rangePart[dash+1:], aliases)
			if err != nil {
				return err
			}
			start, end = a, b
		} else {
			v, err := parseCronAtom(rangePart, aliases)
			if err != nil {
				return err
			}
			start = v
			if strings.Contains(part, "/") {
				end = maxVal
			} else {
				end = v
			}
		}

		if start < minVal || end > maxVal || start > end {
			return fmt.Errorf("取值范围需在 %d-%d 之间", minVal, maxVal)
		}
		for i := start; i <= end; i += step {
			bits[i] = true
		}
	}
	return nil
}

// parseCronDOW parses day-of-week where both 0 and 7 mean Sunday.
func parseCronDOW(field string, bits []bool) error {
	var tmp [8]bool
	if err := parseCronField(field, 0, 7, dowAliases, tmp[:]); err != nil {
		return err
	}
	for i := 0; i < 7; i++ {
		bits[i] = tmp[i]
	}
	if tmp[7] {
		bits[0] = true
	}
	return nil
}

func parseCronAtom(s string, aliases map[string]int) (int, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if aliases != nil {
		if v, ok := aliases[s]; ok {
			return v, nil
		}
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("无法解析 %q", s)
	}
	return v, nil
}

// Next returns the first timestamp strictly after `from` that matches the CronSpec.
func (c *CronSpec) Next(from time.Time) (time.Time, error) {
	loc := from.Location()
	// Start at the next whole minute boundary.
	t := from.Truncate(time.Minute).Add(time.Minute)
	limit := t.AddDate(5, 0, 0)

	for t.Before(limit) {
		if !c.Month[int(t.Month())] {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		if !c.matchDay(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		if !c.Hour[t.Hour()] {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, loc)
			continue
		}
		if !c.Minute[t.Minute()] {
			t = t.Add(time.Minute)
			continue
		}
		return t, nil
	}
	return time.Time{}, fmt.Errorf("未来 5 年内没有符合 %q 的触发时间", c.Raw)
}

func (c *CronSpec) matchDay(t time.Time) bool {
	domMatch := c.DOM[t.Day()]
	dowMatch := c.DOW[int(t.Weekday())]
	// Standard Vixie cron semantics: when both DOM and DOW are restricted, either match suffices.
	if !c.domWild && !c.dowWild {
		return domMatch || dowMatch
	}
	return domMatch && dowMatch
}

// NextN returns up to n upcoming fire timestamps after `from`.
func (c *CronSpec) NextN(from time.Time, n int) ([]time.Time, error) {
	if n <= 0 {
		return nil, nil
	}
	out := make([]time.Time, 0, n)
	cur := from
	for i := 0; i < n; i++ {
		next, err := c.Next(cur)
		if err != nil {
			if len(out) > 0 {
				return out, nil
			}
			return nil, err
		}
		out = append(out, next)
		cur = next
	}
	return out, nil
}

// ComputeNextRun computes the next trigger time for a ScheduledTask.
func ComputeNextRun(kind core.ScheduleKind, cronExpr string, runAt *time.Time, tz string, now time.Time) (*time.Time, error) {
	loc := LoadLocation(tz)
	localNow := now.In(loc)
	switch kind {
	case core.ScheduleKindOnce:
		if runAt == nil || runAt.IsZero() {
			return nil, fmt.Errorf("一次性定时任务必须指定执行时间")
		}
		target := runAt.In(loc)
		if !target.After(localNow) {
			return nil, nil
		}
		utc := target.UTC()
		return &utc, nil
	default:
		spec, err := ParseCron(cronExpr)
		if err != nil {
			return nil, err
		}
		next, err := spec.Next(localNow)
		if err != nil {
			return nil, err
		}
		utc := next.UTC()
		return &utc, nil
	}
}

// DescribeSchedule produces a concise Chinese human-readable schedule summary.
func DescribeSchedule(kind core.ScheduleKind, cronExpr string, runAt *time.Time, tz string) string {
	loc := LoadLocation(tz)
	if kind == core.ScheduleKindOnce {
		if runAt == nil || runAt.IsZero() {
			return "一次性定时（未设置时间）"
		}
		return "单次 · " + runAt.In(loc).Format("2006-01-02 15:04")
	}

	expr := strings.TrimSpace(cronExpr)
	switch strings.ToLower(expr) {
	case "@hourly":
		return "每小时整点"
	case "@daily", "@midnight":
		return "每天 00:00"
	case "@weekly":
		return "每周日 00:00"
	case "@monthly":
		return "每月 1 日 00:00"
	}

	parts := strings.Fields(expr)
	if len(parts) != 5 {
		return expr
	}
	minF, hourF, domF, monF, dowF := parts[0], parts[1], parts[2], parts[3], parts[4]

	if strings.HasPrefix(minF, "*/") && hourF == "*" && domF == "*" && monF == "*" && dowF == "*" {
		return fmt.Sprintf("每 %s 分钟", strings.TrimPrefix(minF, "*/"))
	}
	if minF == "0" && strings.HasPrefix(hourF, "*/") && domF == "*" && monF == "*" && dowF == "*" {
		return fmt.Sprintf("每 %s 小时", strings.TrimPrefix(hourF, "*/"))
	}
	if m, errM := strconv.Atoi(minF); errM == nil && hourF == "*" && domF == "*" && monF == "*" && dowF == "*" {
		return fmt.Sprintf("每小时 %02d 分", m)
	}
	if m, errM := strconv.Atoi(minF); errM == nil {
		if h, errH := strconv.Atoi(hourF); errH == nil && domF == "*" && monF == "*" {
			hm := fmt.Sprintf("%02d:%02d", h, m)
			switch dowF {
			case "*":
				return "每天 " + hm
			case "1-5":
				return "工作日 " + hm
			case "0,6", "6,0":
				return "周末 " + hm
			case "1":
				return "每周一 " + hm
			case "2":
				return "每周二 " + hm
			case "3":
				return "每周三 " + hm
			case "4":
				return "每周四 " + hm
			case "5":
				return "每周五 " + hm
			case "6":
				return "每周六 " + hm
			case "0", "7":
				return "每周日 " + hm
			}
		}
	}
	if m, errM := strconv.Atoi(minF); errM == nil && domF == "*" && monF == "*" && (dowF == "*" || dowF == "1-5") && strings.Contains(hourF, ",") {
		prefix := "每天 "
		if dowF == "1-5" {
			prefix = "工作日 "
		}
		hours := strings.Split(hourF, ",")
		formatted := make([]string, 0, len(hours))
		for _, hs := range hours {
			if hv, err := strconv.Atoi(strings.TrimSpace(hs)); err == nil {
				formatted = append(formatted, fmt.Sprintf("%02d:%02d", hv, m))
			}
		}
		if len(formatted) > 0 {
			return prefix + strings.Join(formatted, " / ")
		}
	}
	return "Cron · " + expr
}
