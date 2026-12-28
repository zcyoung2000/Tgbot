package bot

import (
	"context"
	"fmt"
	"time"

	"tgbot/internal/config"
	"tgbot/internal/store"
)

type UsageCapStatus struct {
	Enabled       bool    `json:"enabled"`
	Stops         string  `json:"stops"`
	DailyUSD      float64 `json:"dailyUsd"`
	DailyUSDLimit float64 `json:"dailyUsdLimit,omitempty"`
	MonthlyUSD    float64 `json:"monthlyUsd"`
	MonthlyUSDLimit float64 `json:"monthlyUsdLimit,omitempty"`
	DailyTokens   int64   `json:"dailyTokens"`
	DailyTokLimit int64   `json:"dailyTokensLimit,omitempty"`
	MonthlyTokens int64   `json:"monthlyTokens"`
	MonthlyTokLimit int64 `json:"monthlyTokensLimit,omitempty"`
	Blocked       bool    `json:"blocked"`
	Warning       bool    `json:"warning"`
	Reason        string  `json:"reason,omitempty"`
	ResetsAt      string  `json:"resetsAt,omitempty"`
}

func (r *Runtime) effectiveUsageCaps() config.UsageCapsConfig {
	return r.globalUsageCaps.Effective(r.config.UsageCaps)
}

func (r *Runtime) effectiveLoopGuard() config.LoopGuardConfig {
	return r.globalLoopGuard.Effective(r.config.LoopGuard)
}

func (r *Runtime) UsageCapStatus(ctx context.Context) UsageCapStatus {
	return r.evaluateUsageCaps(ctx, time.Now().UTC())
}

func (r *Runtime) evaluateUsageCaps(ctx context.Context, now time.Time) UsageCapStatus {
	caps := r.effectiveUsageCaps()
	now = now.UTC()
	status := UsageCapStatus{
		Enabled:         caps.Enabled(),
		Stops:           caps.Stops,
		DailyUSDLimit:   caps.DailyUSD,
		MonthlyUSDLimit: caps.MonthlyUSD,
		DailyTokLimit:   caps.DailyTokens,
		MonthlyTokLimit: caps.MonthlyTokens,
	}
	if r.store == nil || !caps.Enabled() {
		return status
	}
	day, month, err := r.store.UsageDayAndMonth(ctx, now)
	if err != nil {
		return status
	}
	status.DailyUSD = day.Cost
	status.MonthlyUSD = month.Cost
	status.DailyTokens = day.InputTokens + day.OutputTokens
	status.MonthlyTokens = month.InputTokens + month.OutputTokens

	nextDay := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC).Format("2006-01-02 15:04 UTC")
	nextMonth := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC).Format("2006-01-02 15:04 UTC")

	check := func(label string, used, limit float64, reset string) {
		if limit <= 0 {
			return
		}
		if used >= limit && !status.Blocked {
			status.Blocked = true
			status.Warning = true
			status.Reason = fmt.Sprintf("%s usage cap reached (%.4g / %.4g)", label, used, limit)
			status.ResetsAt = reset
		} else if used >= limit*0.8 && !status.Warning {
			status.Warning = true
			status.Reason = fmt.Sprintf("%s usage reached 80%% of cap (%.4g / %.4g)", label, used, limit)
			status.ResetsAt = reset
		}
	}
	check("Daily USD", status.DailyUSD, caps.DailyUSD, nextDay)
	check("Monthly USD", status.MonthlyUSD, caps.MonthlyUSD, nextMonth)
	check("Daily tokens", float64(status.DailyTokens), float64(caps.DailyTokens), nextDay)
	check("Monthly tokens", float64(status.MonthlyTokens), float64(caps.MonthlyTokens), nextMonth)
	return status
}

func (r *Runtime) checkUsageCapBeforeTurn(ctx context.Context, job store.Job) (blocked bool, msg string) {
	status := r.evaluateUsageCaps(ctx, time.Now().UTC())
	if !status.Blocked {
		return false, ""
	}
	unattended := job.Source == "schedule" || job.Source == "webhook"
	if status.Stops != "all" && !unattended {
		return false, ""
	}
	msg = fmt.Sprintf("%s. Resets at %s.", status.Reason, status.ResetsAt)
	periodKey := "usage_cap_block_" + time.Now().UTC().Format("2006-01-02")
	r.notifyOnce(ctx, periodKey, "Usage cap reached: "+msg+" Scheduled/webhook turns are paused until reset (stops="+status.Stops+").")
	return true, msg
}

func (r *Runtime) checkUsageCapAfterTurn(ctx context.Context) {
	status := r.evaluateUsageCaps(ctx, time.Now().UTC())
	if !status.Warning || status.Blocked {
		return
	}
	periodKey := "usage_cap_warn_" + time.Now().UTC().Format("2006-01-02")
	r.notifyOnce(ctx, periodKey, fmt.Sprintf("Usage warning: %s. Resets at %s.", status.Reason, status.ResetsAt))
}

func (r *Runtime) notifyOnce(ctx context.Context, stateKey, text string) {
	if r.store == nil {
		return
	}
	var sent bool
	if found, err := r.store.GetState(ctx, stateKey, &sent); err == nil && found && sent {
		return
	}
	_ = r.store.SetState(ctx, stateKey, true)
	if r.telegram != nil && r.config.OwnerID > 0 {
		_, _ = r.sendRichMessage(ctx, r.config.OwnerID, plainRichMessage(text), nil)
	}
}
