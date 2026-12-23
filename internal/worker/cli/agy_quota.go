package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

const agyQuotaFetchTimeout = 15 * time.Second

type agyUsageCommandJSON struct {
	Status  string `json:"status"`
	Error   string `json:"error"`
	Command struct {
		Name string `json:"name"`
		Data struct {
			Description string `json:"description"`
			Groups      []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Buckets     []struct {
					ID                string  `json:"id"`
					Name              string  `json:"name"`
					Description       string  `json:"description"`
					Window            string  `json:"window"`
					RemainingFraction float64 `json:"remaining_fraction"`
					ResetTime         string  `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

// FetchQuota queries Antigravity/Gemini subscription quota via the official unmodified
// `agy usage --json` CLI subcommand (since `agy acp` exposes tier metadata and context
// window `usage_update`, but does not implement `quota/status`).
func (d *AgyDriver) FetchQuota(ctx context.Context, adapter *Adapter) (core.SubscriptionQuotaSnapshot, error) {
	now := time.Now().UTC()
	snap := core.SubscriptionQuotaSnapshot{
		Adapter:   d.Name(),
		Protocol:  "agy-cli",
		Source:    "cli",
		FetchedAt: now,
	}
	if adapter != nil && adapter.acpPool != nil {
		snap.PlanType = adapter.acpPool.TierName()
	}

	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, agyQuotaFetchTimeout)
		defer cancel()
	}

	bin := strings.TrimSpace(d.Binary)
	if bin == "" {
		bin = "agy"
	}

	cmd := exec.CommandContext(ctx, bin, "usage", "--json")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
	if env := buildCommandEnv(bin, nil); env != nil {
		cmd.Env = env
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		snap.Error = classifyQuotaError(err, detail)
		return snap, fmt.Errorf("agy usage failed: %w", err)
	}

	parsed, err := parseAgyUsageJSON(stdout.Bytes(), snap.PlanType, time.Now().UTC())
	if err != nil {
		if strings.TrimSpace(parsed.Error) != "" {
			snap.Error = parsed.Error
		} else {
			snap.Error = classifyQuotaError(err, err.Error())
		}
		return snap, err
	}
	return parsed, nil
}

func parseAgyUsageJSON(raw []byte, tierName string, now time.Time) (core.SubscriptionQuotaSnapshot, error) {
	snap := core.SubscriptionQuotaSnapshot{
		Adapter:   "agy",
		Protocol:  "agy-cli",
		Source:    "cli",
		PlanType:  strings.TrimSpace(tierName),
		FetchedAt: now,
		Note:      "经由官方 agy usage --json 获取（agy acp 当前仅返回订阅档位与上下文用量）",
	}

	trimmed := bytes.TrimSpace(raw)
	if idx := bytes.IndexByte(trimmed, '{'); idx > 0 {
		trimmed = trimmed[idx:]
	}
	if idx := bytes.LastIndexByte(trimmed, '}'); idx >= 0 && idx < len(trimmed)-1 {
		trimmed = trimmed[:idx+1]
	}
	if len(trimmed) == 0 {
		return snap, fmt.Errorf("agy usage returned empty output")
	}

	var out agyUsageCommandJSON
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return snap, fmt.Errorf("decode agy usage json: %w", err)
	}
	if out.Status != "" && !strings.EqualFold(out.Status, "SUCCESS") {
		snap.Error = classifyQuotaError(nil, out.Error+" "+out.Status)
		return snap, fmt.Errorf("agy usage returned status=%s", out.Status)
	}

	for _, grp := range out.Command.Data.Groups {
		groupName := strings.TrimSpace(grp.Name)
		for _, b := range grp.Buckets {
			frac := b.RemainingFraction
			if math.IsNaN(frac) || math.IsInf(frac, 0) {
				frac = 0
			}
			if frac < 0 {
				frac = 0
			}
			if frac > 1 {
				frac = 1
			}
			remaining := math.Round(frac*1000.0) / 10.0
			used := math.Round((100.0-remaining)*10.0) / 10.0

			winKey := strings.ToLower(strings.TrimSpace(b.Window))
			winMins := agyWindowMinutes(winKey)
			label := agyWindowLabel(winKey, b.Name)

			var resetsAt *time.Time
			if rt := strings.TrimSpace(b.ResetTime); rt != "" {
				if parsedTime, err := time.Parse(time.RFC3339, rt); err == nil {
					utc := parsedTime.UTC()
					resetsAt = &utc
				}
			}

			snap.Windows = append(snap.Windows, core.QuotaWindow{
				ID:           strings.TrimSpace(b.ID),
				Group:        groupName,
				Label:        label,
				Window:       winKey,
				WindowMins:   winMins,
				UsedPercent:  used,
				RemainingPct: remaining,
				ResetsAt:     resetsAt,
				Description:  strings.TrimSpace(b.Description),
			})
		}
	}

	snap.Available = len(snap.Windows) > 0
	if !snap.Available {
		snap.Error = "暂未获取到额度数据，请确认对应 CLI 已登录"
	}
	return snap, nil
}

func agyWindowMinutes(win string) int {
	switch strings.ToLower(strings.TrimSpace(win)) {
	case "5h":
		return 300
	case "weekly", "7d":
		return 10080
	default:
		return 0
	}
}

func agyWindowLabel(win, rawName string) string {
	switch strings.ToLower(strings.TrimSpace(win)) {
	case "5h":
		return "5 小时窗口"
	case "weekly", "7d":
		return "周额度窗口"
	default:
		if s := strings.TrimSpace(rawName); s != "" {
			return s
		}
		return "额度窗口"
	}
}
