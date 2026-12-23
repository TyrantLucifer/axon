package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/TyrantLucifer/axon/internal/config"
	"github.com/TyrantLucifer/axon/internal/configstore"
	"github.com/TyrantLucifer/axon/internal/core"
)

type WatchdogNotifier func(ctx context.Context, alert core.StalledSessionAlert)

func (m *Manager) SetWatchdogNotifier(fn WatchdogNotifier) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.watchdogNotifier = fn
}

func (m *Manager) GetWatchdogConfig() core.WatchdogConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cfg := m.watchdogCfg
	if cfg.StallMinutes <= 0 {
		cfg.StallMinutes = 12
	}
	return cfg
}

func (m *Manager) UpdateWatchdogConfig(next core.WatchdogConfig) (core.WatchdogConfig, error) {
	if next.StallMinutes < 2 {
		next.StallMinutes = 2
	}
	if next.StallMinutes > 180 {
		next.StallMinutes = 180
	}
	m.mu.Lock()
	m.watchdogCfg = next
	cfgPath := m.configPath
	m.mu.Unlock()

	if cfgPath != "" {
		if err := configstore.Update(cfgPath, func(diskCfg *config.Config) error {
			diskCfg.Watchdog = next
			return nil
		}); err != nil {
			return next, fmt.Errorf("persist watchdog config: %w", err)
		}
	}
	return next, nil
}

// watchdogStallThreshold computes exponential backoff thresholds for repeated alerts
// within the same uninterrupted silent stretch: base (e.g. 12m) -> 2.5x (30m) -> 5x (60m).
func watchdogStallThreshold(base time.Duration, alerts int) time.Duration {
	if base <= 0 {
		return 0
	}
	switch {
	case alerts <= 0:
		return base
	case alerts == 1:
		return base * 5 / 2
	default:
		return base * 5
	}
}

// StartWatchdog periodically inspects all running worker slots for silent stalls and
// triggers non-intrusive Web/Feishu recovery alerts with exponential backoff.
func (m *Manager) StartWatchdog(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				m.checkStalledWorkersAt(ctx, now)
				// Durable work recovery is independent of optional silence alerts.
				if m.recoveryAllowed() {
					m.ScheduleDeferredReplay(0)
				}
			}
		}
	}()
}

// ListStalledAlerts returns all currently stalled active sessions for Notebook and status views.
func (m *Manager) ListStalledAlerts() []core.StalledSessionAlert {
	m.mu.RLock()
	slots := make(map[string]*runtimeSlot, len(m.slots))
	for id, sl := range m.slots {
		slots[id] = sl
	}
	m.mu.RUnlock()

	now := time.Now()
	out := make([]core.StalledSessionAlert, 0)
	for sid, slot := range slots {
		if slot == nil {
			continue
		}
		slot.mu.Lock()
		running := slot.running
		stalled := slot.stalled
		phase := slot.phase
		tool := slot.activeTool
		adapter := slot.adapter
		diag := slot.stallDiagnosis
		alertCount := slot.stallAlerts
		lastAct := slot.lastActivity
		if lastAct.IsZero() {
			lastAct = slot.startedAt
		}
		detectedAt := slot.stallAlertAt
		slot.mu.Unlock()

		if !running || !stalled {
			continue
		}
		title := sid
		if m.store != nil {
			if sess, err := m.store.GetSession(context.Background(), sid); err == nil && sess.Title != "" {
				title = sess.Title
			}
		}
		silentSec := int64(now.Sub(lastAct).Seconds())
		if silentSec < 0 {
			silentSec = 0
		}
		out = append(out, core.StalledSessionAlert{
			SessionID:    sid,
			SessionTitle: title,
			Worker:       adapter,
			Phase:        phase,
			ActiveTool:   tool,
			SilentSec:    silentSec,
			AlertCount:   alertCount,
			Diagnosis:    diag,
			DetectedAt:   detectedAt,
		})
	}
	return out
}

func (m *Manager) checkStalledWorkersAt(ctx context.Context, now time.Time) []core.StalledSessionAlert {
	cfg := m.GetWatchdogConfig()
	if !cfg.Enabled {
		return nil
	}
	base := time.Duration(cfg.StallMinutes) * time.Minute

	m.mu.RLock()
	slots := make(map[string]*runtimeSlot, len(m.slots))
	for id, sl := range m.slots {
		slots[id] = sl
	}
	notifier := m.watchdogNotifier
	m.mu.RUnlock()

	var fired []core.StalledSessionAlert
	for sid, slot := range slots {
		if slot == nil {
			continue
		}
		slot.mu.Lock()
		if !slot.running {
			slot.stalled = false
			slot.stallAlerts = 0
			slot.stallDiagnosis = ""
			slot.mu.Unlock()
			continue
		}
		ref := slot.lastActivity
		if ref.IsZero() {
			ref = slot.startedAt
		}
		if ref.IsZero() {
			slot.mu.Unlock()
			continue
		}
		silent := now.Sub(ref)
		threshold := watchdogStallThreshold(base, slot.stallAlerts)
		if silent < threshold {
			slot.mu.Unlock()
			continue
		}
		slot.stallAlerts++
		slot.stalled = true
		slot.stallAlertAt = now
		silentMin := int(silent.Minutes())
		if silentMin < 1 {
			silentMin = 1
		}
		diag := buildStallDiagnosis(slot.phase, slot.activeTool, silentMin)
		slot.stallDiagnosis = diag
		alert := core.StalledSessionAlert{
			SessionID:  sid,
			Worker:     slot.adapter,
			Phase:      slot.phase,
			ActiveTool: slot.activeTool,
			SilentSec:  int64(silent.Seconds()),
			AlertCount: slot.stallAlerts,
			Diagnosis:  diag,
			DetectedAt: now,
		}
		slot.mu.Unlock()

		if m.store != nil {
			if sess, err := m.store.GetSession(ctx, sid); err == nil && sess.Title != "" {
				alert.SessionTitle = sess.Title
			}
		}
		if alert.SessionTitle == "" {
			alert.SessionTitle = sid
		}

		// Record a quiet diagnostic notice into the session event stream.
		noticePayload, _ := json.Marshal(map[string]any{
			"message": fmt.Sprintf("⚠️ 守护巡检提醒：%s（可点击停止或重试续跑）", alert.Diagnosis),
		})
		if stored, err := slot.log.Append(core.CanonicalEvent{
			SessionID:     sid,
			Type:          core.EventSystemNotice,
			SourceSurface: "watchdog",
			Worker:        alert.Worker,
			Payload:       noticePayload,
		}); err == nil && m.bus != nil {
			m.bus.Publish(stored)
		}

		log.Printf("watchdog stall alert #%d on session %s (%s): %s", alert.AlertCount, sid, alert.Worker, alert.Diagnosis)
		fired = append(fired, alert)

		if notifier != nil && cfg.NotifyFeishu {
			go notifier(context.Background(), alert)
		}
	}
	return fired
}

func buildStallDiagnosis(phase, activeTool string, silentMin int) string {
	if activeTool != "" {
		return fmt.Sprintf("工具 `%s` 已静默 %d 分钟无新输出（可能卡在网络/交互等待或子进程挂起）", activeTool, silentMin)
	}
	switch phase {
	case "responding":
		return fmt.Sprintf("回复流已静默 %d 分钟未继续输出（可能遇到上游流中断）", silentMin)
	case "tool_running":
		return fmt.Sprintf("工具执行阶段已静默 %d 分钟无返回", silentMin)
	default:
		return fmt.Sprintf("深度思考阶段已静默 %d 分钟无新事件（可能进程僵死或等待确认）", silentMin)
	}
}

const watchdogRetryPrompt = "上一轮执行疑似长时间无响应已被守护巡检中断，请检查当前工作区进度并继续完成未完成的工作。"

// RetryStalledSession cleanly interrupts a stalled turn and immediately dispatches a continuation
// prompt so the agent inspects current state and finishes remaining work.
func (m *Manager) RetryStalledSession(ctx context.Context, sessionID, surfaceName string) error {
	if surfaceName == "" {
		surfaceName = "watchdog"
	}
	m.mu.RLock()
	slot := m.slots[sessionID]
	m.mu.RUnlock()
	if slot != nil {
		slot.mu.Lock()
		slot.stalled = false
		slot.stallAlerts = 0
		slot.stallDiagnosis = ""
		slot.stopRequested = false
		slot.mu.Unlock()
	}

	_, err := m.SendPromptWithMode(ctx, sessionID, surfaceName, watchdogRetryPrompt, "interrupt")
	return err
}
