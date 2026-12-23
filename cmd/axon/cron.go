package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func runCron(args []string) {
	sub := "ls"
	if len(args) > 0 {
		sub = args[0]
		args = args[1:]
	}

	client := &http.Client{Timeout: 15 * time.Second}
	switch sub {
	case "ls", "list":
		resp, err := client.Get(baseAddr() + "/api/v1/schedules")
		if err != nil {
			fatalf("list schedules: %v", err)
		}
		defer resp.Body.Close()
		var ov core.ScheduleOverview
		if err := json.NewDecoder(resp.Body).Decode(&ov); err != nil {
			fatalf("decode schedules: %v", err)
		}
		if len(ov.Tasks) == 0 {
			fmt.Println("No scheduled tasks yet. Create one with:")
			fmt.Println("  axon cron create --name \"每日巡检\" --cron \"0 9 * * 1-5\" --worker pi --prompt \"检查线上状态\"")
			return
		}
		fmt.Printf("%-14s %-8s %-10s %-18s %-16s %s\n", "ID", "STATUS", "WORKER", "SCHEDULE", "NEXT RUN", "NAME")
		for _, t := range ov.Tasks {
			st := "paused"
			if t.Running {
				st = "running"
			} else if t.Enabled {
				st = "enabled"
			}
			nextStr := "-"
			if t.NextRunAt != nil && !t.NextRunAt.IsZero() {
				nextStr = t.NextRunAt.Local().Format("01-02 15:04")
			}
			sched := t.ScheduleDesc
			if sched == "" {
				sched = t.CronExpr
			}
			fmt.Printf("%-14s %-8s %-10s %-18s %-16s %s\n", t.ID, st, t.Worker, sched, nextStr, t.Name)
		}
		fmt.Printf("\nTotal: %d · Enabled: %d · Today runs: %d (errors: %d)\n", ov.TotalCount, ov.EnabledCount, ov.TodayRuns, ov.TodayErrors)

	case "create", "add":
		fs := flag.NewFlagSet("cron create", flag.ExitOnError)
		name := fs.String("name", "", "task name (required)")
		prompt := fs.String("prompt", "", "agent prompt (required)")
		cronExpr := fs.String("cron", "", "5-field cron expression, e.g. '0 9 * * 1-5'")
		runAtStr := fs.String("at", "", "one-shot RFC3339 or '2006-01-02 15:04' local time")
		worker := fs.String("worker", "pi", "engine worker (pi/codex/agy/deepseek/claude)")
		model := fs.String("model", "", "optional model override")
		thinking := fs.String("thinking", "", "optional thinking level")
		projectID := fs.String("project", "", "optional project ID")
		notify := fs.String("notify", "always", "Feishu push mode: always | on_error | none")
		notifyChat := fs.String("chat", "", "optional Feishu chat_id (defaults to Owner DM)")
		tz := fs.String("tz", "Asia/Shanghai", "timezone")
		disabled := fs.Bool("disabled", false, "create in paused state")
		_ = fs.Parse(args)

		task := core.ScheduledTask{
			Name:          *name,
			Prompt:        *prompt,
			ProjectID:     *projectID,
			Worker:        *worker,
			Model:         *model,
			Thinking:      *thinking,
			Kind:          core.ScheduleKindCron,
			CronExpr:      *cronExpr,
			Timezone:      *tz,
			Enabled:       !*disabled,
			SkipIfRunning: true,
			NotifyMode:    core.ScheduleNotifyMode(*notify),
			NotifyChatID:  *notifyChat,
		}
		if strings.TrimSpace(*runAtStr) != "" {
			task.Kind = core.ScheduleKindOnce
			parsed, err := parseCLITime(*runAtStr, *tz)
			if err != nil {
				fatalf("invalid --at time: %v", err)
			}
			task.RunAt = &parsed
		}
		body, _ := json.Marshal(task)
		resp, err := client.Post(baseAddr()+"/api/v1/schedules", "application/json", bytes.NewReader(body))
		if err != nil {
			fatalf("create schedule: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			raw, _ := io.ReadAll(resp.Body)
			fatalf("create schedule failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		var created core.ScheduledTask
		_ = json.NewDecoder(resp.Body).Decode(&created)
		nextStr := "-"
		if created.NextRunAt != nil {
			nextStr = created.NextRunAt.Local().Format("2006-01-02 15:04")
		}
		fmt.Printf("Created %s (%s · %s · next: %s)\n", created.ID, created.Name, created.ScheduleDesc, nextStr)

	case "run":
		if len(args) < 1 {
			fatalf("usage: axon cron run <task-id>")
		}
		body, _ := json.Marshal(map[string]string{"trigger": "cli"})
		resp, err := client.Post(baseAddr()+"/api/v1/schedules/"+args[0]+"/run", "application/json", bytes.NewReader(body))
		if err != nil {
			fatalf("run schedule: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			raw, _ := io.ReadAll(resp.Body)
			fatalf("run schedule failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		var run core.ScheduledTaskRun
		_ = json.NewDecoder(resp.Body).Decode(&run)
		fmt.Printf("Triggered %s (run=%s, status=%s)\n", run.TaskName, run.ID, run.Status)

	case "pause", "disable", "resume", "enable":
		if len(args) < 1 {
			fatalf("usage: axon cron %s <task-id>", sub)
		}
		enabled := sub == "resume" || sub == "enable"
		body, _ := json.Marshal(map[string]bool{"enabled": enabled})
		resp, err := client.Post(baseAddr()+"/api/v1/schedules/"+args[0]+"/toggle", "application/json", bytes.NewReader(body))
		if err != nil {
			fatalf("toggle schedule: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			raw, _ := io.ReadAll(resp.Body)
			fatalf("toggle schedule failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		var updated core.ScheduledTask
		_ = json.NewDecoder(resp.Body).Decode(&updated)
		state := "paused"
		if updated.Enabled {
			state = "enabled"
		}
		fmt.Printf("%s is now %s (%s)\n", updated.ID, state, updated.Name)

	case "rm", "delete":
		if len(args) < 1 {
			fatalf("usage: axon cron rm <task-id>")
		}
		req, _ := http.NewRequest(http.MethodDelete, baseAddr()+"/api/v1/schedules/"+args[0], nil)
		resp, err := client.Do(req)
		if err != nil {
			fatalf("delete schedule: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			raw, _ := io.ReadAll(resp.Body)
			fatalf("delete schedule failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		fmt.Printf("Deleted %s\n", args[0])

	case "runs", "logs":
		if len(args) < 1 {
			fatalf("usage: axon cron runs <task-id>")
		}
		resp, err := client.Get(baseAddr() + "/api/v1/schedules/" + args[0] + "/runs?limit=20")
		if err != nil {
			fatalf("list runs: %v", err)
		}
		defer resp.Body.Close()
		var out struct {
			Runs []core.ScheduledTaskRun `json:"runs"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			fatalf("decode runs: %v", err)
		}
		if len(out.Runs) == 0 {
			fmt.Println("No execution history yet.")
			return
		}
		fmt.Printf("%-14s %-10s %-8s %-8s %-24s %s\n", "RUN ID", "STATUS", "TRIGGER", "DUR", "SESSION", "STARTED")
		for _, r := range out.Runs {
			dur := fmt.Sprintf("%.1fs", float64(r.DurationMs)/1000.0)
			fmt.Printf("%-14s %-10s %-8s %-8s %-24s %s\n", r.ID, r.Status, r.Trigger, dur, r.SessionID, r.StartedAt.Local().Format("01-02 15:04:05"))
		}

	default:
		fatalf("unknown cron subcommand %q (expected: ls | create | run | pause | resume | rm | runs)", sub)
	}
}

func parseCLITime(s, tz string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if ts, err := time.Parse(time.RFC3339, s); err == nil {
		return ts, nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.Local
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02T15:04"} {
		if ts, err := time.ParseInLocation(layout, s, loc); err == nil {
			return ts, nil
		}
	}
	return time.Time{}, fmt.Errorf("expected RFC3339 or 'YYYY-MM-DD HH:MM', got %q", s)
}
