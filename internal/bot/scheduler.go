package bot

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"tgbot/internal/schedule"
	"tgbot/internal/store"

	"github.com/go-telegram/bot/models"
)

func (r *Runtime) WakeScheduler() {
	r.publishEvent(LiveEvent{Type: "schedule_update"})
	if r.scheduleWake == nil {
		return
	}
	select {
	case r.scheduleWake <- struct{}{}:
	default:
	}
}

func (r *Runtime) botTimezone() string {
	if tz := strings.TrimSpace(r.config.Timezone); tz != "" {
		return tz
	}
	return "UTC"
}

func (r *Runtime) runScheduler(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	r.processDueSchedules(ctx)
	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()

	for {
		nextWake, hasWake, err := r.store.NextScheduledWake(ctx)
		staggerWake, hasStagger := r.nextStaggerWake()
		if hasStagger && (!hasWake || staggerWake.Before(nextWake)) {
			nextWake, hasWake = staggerWake, true
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Warn("read next scheduled wake", "bot", r.config.ID, "error", err)
			timer.Reset(15 * time.Second)
		} else if hasWake {
			wait := time.Until(nextWake)
			if wait < 0 {
				wait = 0
			}
			if wait > 24*time.Hour {
				wait = 24 * time.Hour
			}
			timer.Reset(wait)
		}
		select {
		case <-ctx.Done():
			return
		case <-r.scheduleWake:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			r.processDueSchedules(ctx)
		case <-timer.C:
			r.processDueSchedules(ctx)
		}
	}
}

func (r *Runtime) nextStaggerWake() (time.Time, bool) {
	r.staggerMu.Lock()
	defer r.staggerMu.Unlock()
	var earliest time.Time
	now := time.Now().UTC()
	for id, until := range r.staggerUntil {
		if !until.After(now) {
			delete(r.staggerUntil, id)
			continue
		}
		if earliest.IsZero() || until.Before(earliest) {
			earliest = until
		}
	}
	return earliest, !earliest.IsZero()
}

func (r *Runtime) runPrecheck(ctx context.Context, cmdLine string) (stdout string, err error) {
	checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(checkCtx, "sh", "-c", cmdLine)
	cmd.Dir = r.config.Workspace
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if runErr := cmd.Run(); runErr != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = runErr.Error()
		}
		return "", fmt.Errorf("precheck failed: %s", msg)
	}
	return strings.TrimSpace(out.String()), nil
}

func (r *Runtime) RunScheduledTaskNow(ctx context.Context, taskID string) (store.ScheduledRun, error) {
	task, found, err := r.store.GetScheduledTask(ctx, taskID)
	if err != nil {
		return store.ScheduledRun{}, err
	}
	if !found {
		return store.ScheduledRun{}, fmt.Errorf("schedule %q not found", taskID)
	}
	promptOverride := ""
	if task.Kind == "agent_turn" && strings.TrimSpace(task.PrecheckCmd) != "" {
		preOut, preErr := r.runPrecheck(ctx, task.PrecheckCmd)
		if preErr != nil {
			return store.ScheduledRun{}, preErr
		}
		if preOut != "" {
			promptOverride = "[Precheck output]:\n" + truncateHead(preOut, 4000) + "\n\n" + task.Payload
		}
	}
	runID := schedule.NewID("run")
	run, createdJob, err := r.store.TriggerScheduledTaskNow(ctx, task.ID, r.config.OwnerID, runID, promptOverride)
	if err != nil {
		return store.ScheduledRun{}, err
	}
	r.publishEvent(LiveEvent{Type: "schedule_update", JobID: createdJob.ID, Message: task.Name})
	if createdJob.Kind == "reminder_delivery" {
		if err := r.deliverJob(ctx, *createdJob); err != nil {
			slog.Warn("deliver manual reminder", "bot", r.config.ID, "schedule", task.ID, "run", run.ID, "error", r.redact(err.Error()))
		}
		return run, nil
	}
	select {
	case r.queue <- *createdJob:
	default:
		slog.Warn("manual scheduled job persisted but in-memory queue is full", "bot", r.config.ID, "schedule", task.ID, "job", createdJob.ID)
	}
	return run, nil
}

func (r *Runtime) processDueSchedules(ctx context.Context) {
	now := time.Now().UTC()
	due, err := r.store.DueScheduledTasks(ctx, now)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("load due scheduled tasks", "bot", r.config.ID, "error", err)
		}
		return
	}
	staggerStep := r.catchUpStagger
	if staggerStep <= 0 {
		staggerStep = 15 * time.Second
	}
	staggerIdx := 0
	for _, task := range due {
		if ctx.Err() != nil {
			return
		}
		dueAt, err := time.Parse(time.RFC3339Nano, task.NextRunAt)
		if err != nil {
			slog.Error("parse scheduled next_run_at", "bot", r.config.ID, "schedule", task.ID, "error", err)
			continue
		}
		plan, err := schedule.PlanDueTaskWithWindow(task.ScheduleKind, task.ScheduleSpec, task.Timezone, task.MisfirePolicy, dueAt, now, task.CatchUpMaxMinutes)
		if err != nil {
			slog.Error("plan due scheduled task", "bot", r.config.ID, "schedule", task.ID, "error", err)
			continue
		}
		if plan.Missed {
			runID := schedule.NewID("run")
			if err := r.store.RecordMissedScheduledRun(ctx, task.ID, plan.OccurrenceKey, plan.ScheduledAt, plan.NextRunAt, plan.DisableAfter, runID, fmt.Sprintf("missed catch-up window (%dm)", task.CatchUpMaxMinutes)); err != nil {
				slog.Error("record missed scheduled run", "bot", r.config.ID, "schedule", task.ID, "error", err)
			}
			continue
		}
		if task.Kind == "agent_turn" && plan.IsMisfire && plan.ShouldRun {
			r.staggerMu.Lock()
			if r.staggerUntil == nil {
				r.staggerUntil = make(map[string]time.Time)
			}
			until, exists := r.staggerUntil[task.ID]
			if exists && now.Before(until) {
				r.staggerMu.Unlock()
				continue
			}
			if !exists && staggerIdx > 0 {
				r.staggerUntil[task.ID] = now.Add(time.Duration(staggerIdx) * staggerStep)
				staggerIdx++
				r.staggerMu.Unlock()
				continue
			}
			delete(r.staggerUntil, task.ID)
			staggerIdx++
			r.staggerMu.Unlock()
		}
		promptOverride := ""
		if task.Kind == "agent_turn" && plan.ShouldRun && strings.TrimSpace(task.PrecheckCmd) != "" {
			preOut, preErr := r.runPrecheck(ctx, task.PrecheckCmd)
			runID := schedule.NewID("run")
			if preErr != nil {
				_ = r.store.RecordFailedPrecheckRun(ctx, task.ID, plan.OccurrenceKey, plan.ScheduledAt, plan.NextRunAt, plan.DisableAfter, runID, preErr.Error())
				n, until, shouldAlert, _ := r.store.RecordScheduledTaskOutcome(ctx, task.ID, false, "", now)
				if shouldAlert && r.telegram != nil && r.config.OwnerID > 0 {
					_, _ = r.sendRichMessage(ctx, r.config.OwnerID, plainRichMessage(fmt.Sprintf("Schedule %q (%s) failed precheck %d consecutive times and entered backoff until %s.", task.Name, task.ID, n, until)), nil)
				}
				continue
			}
			if preOut == "" {
				_ = r.store.RecordSilentScheduledRun(ctx, task.ID, plan.OccurrenceKey, plan.ScheduledAt, plan.NextRunAt, plan.DisableAfter, runID, "precheck produced no output")
				r.publishEvent(LiveEvent{Type: "schedule_update", Message: task.Name + " (silent precheck)"})
				continue
			}
			promptOverride = "[Precheck output]:\n" + truncateHead(preOut, 4000) + "\n\n" + task.Payload
		}
		reminderPrefix := ""
		if task.Kind == "reminder" && plan.IsMisfire && plan.ShouldRun {
			_, loc, _ := schedule.ParseTimezone(task.Timezone)
			reminderPrefix = fmt.Sprintf("[Delayed reminder, originally scheduled for %s]\n\n", plan.ScheduledAt.In(loc).Format("2006-01-02 15:04 MST"))
		}
		runID := schedule.NewID("run")
		run, createdJob, skipped, err := r.store.TriggerDueScheduledTask(ctx, task.ID, plan.OccurrenceKey, plan.ScheduledAt, r.config.OwnerID, plan.NextRunAt, plan.DisableAfter, reminderPrefix, runID, promptOverride)
		if err != nil {
			slog.Error("trigger scheduled task", "bot", r.config.ID, "schedule", task.ID, "error", err)
			continue
		}
		if skipped || createdJob == nil {
			slog.Info("scheduled task occurrence skipped", "bot", r.config.ID, "schedule", task.ID, "run", run.ID)
			continue
		}
		slog.Info("scheduled task triggered", "bot", r.config.ID, "schedule", task.ID, "run", run.ID, "kind", task.Kind, "job", createdJob.ID)
		r.publishEvent(LiveEvent{Type: "schedule_update", JobID: createdJob.ID, Message: task.Name})
		if createdJob.Kind == "reminder_delivery" {
			if err := r.deliverJob(ctx, *createdJob); err != nil {
				slog.Warn("deliver scheduled reminder", "bot", r.config.ID, "schedule", task.ID, "run", run.ID, "job", createdJob.ID, "error", r.redact(err.Error()))
			}
			continue
		}
		select {
		case r.queue <- *createdJob:
		default:
			slog.Warn("scheduled agent job persisted but in-memory queue is full", "bot", r.config.ID, "schedule", task.ID, "job", createdJob.ID)
		}
	}
}

func (r *Runtime) formatStatus(ctx context.Context) string {
	selected, model := r.selection(ctx)
	r.activeMu.Lock()
	activeID := r.activeJob
	startedAt := r.activeStartedAt
	r.activeMu.Unlock()
	stateText := "idle"
	if activeID != 0 {
		elapsed := int64(time.Since(startedAt).Seconds())
		if elapsed < 0 {
			elapsed = 0
		}
		stateText = fmt.Sprintf("running job #%d (%ds)", activeID, elapsed)
	}
	metrics, _ := r.store.Metrics(ctx)
	return fmt.Sprintf(
		"Bot: %s\nProvider: %s\nModel: %s\nWorkspace: %s\nState: %s\nQueue: %d pending\nOutbox: %d undelivered\nSchedules: %d enabled\nTurn timeout: %s\nTimezone: %s",
		r.config.Name,
		r.providerDisplayName(ctx, selected),
		modelLabel(model),
		r.config.Workspace,
		stateText,
		metrics.QueuedCount,
		metrics.UndeliveredCount,
		metrics.EnabledSchedulesCount,
		r.turnTimeout(),
		r.botTimezone(),
	)
}

func (r *Runtime) queueView(ctx context.Context) (string, models.InlineKeyboardMarkup) {
	r.activeMu.Lock()
	activeID := r.activeJob
	startedAt := r.activeStartedAt
	r.activeMu.Unlock()

	queued, err := r.store.QueuedJobs(ctx)
	if err != nil {
		return "Could not load queue: " + err.Error(), r.mainKeyboard(ctx)
	}
	var b strings.Builder
	if activeID != 0 {
		fmt.Fprintf(&b, "Active: job #%d (%ds elapsed)\n", activeID, max(int64(time.Since(startedAt).Seconds()), 0))
	} else {
		b.WriteString("Active: none\n")
	}
	var rows [][]models.InlineKeyboardButton
	if activeID != 0 {
		rows = append(rows, []models.InlineKeyboardButton{{Text: fmt.Sprintf("Stop #%d", activeID), CallbackData: cbStopJob + strconv.FormatInt(activeID, 10)}})
	}
	if len(queued) == 0 {
		b.WriteString("Queued: none")
	} else {
		fmt.Fprintf(&b, "Queued (%d):\n", len(queued))
		for i, job := range queued {
			if i >= 10 {
				fmt.Fprintf(&b, "…and %d more", len(queued)-i)
				break
			}
			preview := shortLabel(strings.Join(strings.Fields(job.Text), " "), 48)
			source := ""
			if job.Source == "schedule" {
				source = " [schedule]"
			}
			fmt.Fprintf(&b, "- #%d%s: %s\n", job.ID, source, preview)
			rows = append(rows, []models.InlineKeyboardButton{{Text: fmt.Sprintf("Cancel #%d", job.ID), CallbackData: cbQueueCancel + strconv.FormatInt(job.ID, 10)}})
		}
	}
	rows = append(rows, []models.InlineKeyboardButton{{Text: "Refresh", CallbackData: cbQueue}, {Text: "← Back", CallbackData: cbMenu}})
	return strings.TrimSpace(b.String()), models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func (r *Runtime) formatUsage(ctx context.Context, period string) string {
	now := time.Now().UTC()
	var sections []struct {
		label string
		since time.Time
	}
	switch strings.ToLower(strings.TrimSpace(period)) {
	case "today":
		sections = append(sections, struct {
			label string
			since time.Time
		}{"Today (UTC)", time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)})
	case "week", "7d":
		sections = append(sections, struct {
			label string
			since time.Time
		}{"Last 7 days", now.Add(-7 * 24 * time.Hour)})
	case "month", "30d":
		sections = append(sections, struct {
			label string
			since time.Time
		}{"Last 30 days", now.Add(-30 * 24 * time.Hour)})
	case "all":
		sections = append(sections, struct {
			label string
			since time.Time
		}{"All time", time.Time{}})
	default:
		sections = []struct {
			label string
			since time.Time
		}{
			{"Today (UTC)", time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)},
			{"Last 7 days", now.Add(-7 * 24 * time.Hour)},
			{"All time", time.Time{}},
		}
	}
	var b strings.Builder
	for i, sec := range sections {
		if i > 0 {
			b.WriteString("\n\n")
		}
		report, err := r.store.UsageSummary(ctx, sec.since)
		if err != nil {
			fmt.Fprintf(&b, "%s: error reading usage", sec.label)
			continue
		}
		fmt.Fprintf(&b, "%s: %d turns · in=%d (cached=%d) · out=%d", sec.label, report.Total.Turns, report.Total.InputTokens, report.Total.CachedInputTokens, report.Total.OutputTokens)
		if report.Total.ReasoningTokens > 0 {
			fmt.Fprintf(&b, " · reasoning=%d", report.Total.ReasoningTokens)
		}
		if report.Total.Cost > 0 {
			cur := report.Total.Currency
			if cur == "" {
				cur = "USD"
			}
			fmt.Fprintf(&b, " · cost=%.4f %s", report.Total.Cost, cur)
		}
		if len(sections) == 1 || sec.label == "All time" {
			for _, p := range report.ByProvider {
				fmt.Fprintf(&b, "\n  - %s: %d turns · in=%d out=%d", p.Provider, p.Turns, p.InputTokens, p.OutputTokens)
				if p.Cost > 0 {
					cur := p.Currency
					if cur == "" {
						cur = "USD"
					}
					fmt.Fprintf(&b, " · %.4f %s", p.Cost, cur)
				}
			}
		}
	}
	return b.String()
}

func (r *Runtime) handleScheduleCommand(ctx context.Context, chatID int64, raw string) {
	tokens, err := tokenizeArgs(raw)
	if err != nil {
		_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Invalid /schedule arguments: "+err.Error()), nil)
		return
	}
	if len(tokens) < 2 || tokens[1] == "help" {
		usage := "Usage:\n" +
			"/schedule list\n" +
			"/schedule show <id>\n" +
			"/schedule pause <id>\n" +
			"/schedule resume <id>\n" +
			"/schedule run <id>\n" +
			"/schedule delete <id>\n" +
			"/schedule runs <id>\n" +
			"/schedule cancel-run <run-id>\n" +
			"/schedule add reminder --name <name> (--at <time> | --daily <HH:MM> | --weekly <Mon,Wed> --time <HH:MM> | --every <dur>) [--timezone <IANA>] [--misfire run_once|skip] --text <message>\n" +
			"/schedule add agent --name <name> (...same schedule flags...) [--model <id>] [--precheck <cmd>] [--silent-if-empty] [--no-isolate] [--remember-last-run] [--catch-up-max <min>] --prompt <prompt>"
		_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage(usage), nil)
		return
	}
	sub := strings.ToLower(tokens[1])
	switch sub {
	case "list":
		tasks, err := r.store.ListScheduledTasks(ctx)
		if err != nil {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Could not list schedules: "+err.Error()), nil)
			return
		}
		if len(tasks) == 0 {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("No scheduled tasks configured."), nil)
			return
		}
		var b strings.Builder
		for _, task := range tasks {
			state := "enabled"
			if !task.Enabled {
				state = "paused"
			}
			nextDisplay := task.NextRunAt
			if t, err := time.Parse(time.RFC3339Nano, task.NextRunAt); err == nil {
				if _, loc, locErr := schedule.ParseTimezone(task.Timezone); locErr == nil {
					nextDisplay = t.In(loc).Format("2006-01-02 15:04 MST")
				}
			}
			if nextDisplay == "" {
				nextDisplay = "none"
			}
			if task.ConsecutiveFailures >= 3 {
				state += fmt.Sprintf(", backoff=%d fails", task.ConsecutiveFailures)
			}
			fmt.Fprintf(&b, "- %s (%s, %s, %s) · %s · next: %s\n", task.ID, task.Kind, state, task.Timezone, task.Name, nextDisplay)
		}
		_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage(strings.TrimSpace(b.String())), nil)

	case "show":
		if len(tokens) != 3 {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Usage: /schedule show <id>"), nil)
			return
		}
		task, found, err := r.store.GetScheduledTask(ctx, tokens[2])
		if err != nil || !found {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Schedule not found."), nil)
			return
		}
		text := fmt.Sprintf("ID: %s\nName: %s\nKind: %s\nEnabled: %t\nSchedule: %s (%s)\nTimezone: %s\nNext run (UTC): %s\nMisfire: %s\nOverlap: %s\nIsolated: %t\nModel: %s\nPrecheck: %s\nSilent if empty: %t\nRemember last run: %t\nFailures: %d\nBackoff until: %s",
			task.ID, task.Name, task.Kind, task.Enabled, task.ScheduleKind, task.ScheduleSpec, task.Timezone, task.NextRunAt, task.MisfirePolicy, task.OverlapPolicy,
			task.IsolatedSession, modelLabel(task.Model), task.PrecheckCmd, task.SilentIfEmpty, task.RememberLastRun, task.ConsecutiveFailures, task.BackoffUntil)
		_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage(text), nil)

	case "pause":
		if len(tokens) != 3 {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Usage: /schedule pause <id>"), nil)
			return
		}
		ok, err := r.store.SetScheduledTaskEnabled(ctx, tokens[2], false, "")
		if err != nil || !ok {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Schedule not found or could not be paused."), nil)
			return
		}
		r.WakeScheduler()
		_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Paused schedule "+tokens[2]+"."), nil)

	case "run":
		if len(tokens) != 3 {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Usage: /schedule run <id>"), nil)
			return
		}
		run, err := r.RunScheduledTaskNow(ctx, tokens[2])
		if err != nil {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Could not run schedule: "+err.Error()), nil)
			return
		}
		_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage(fmt.Sprintf("Triggered %s (run %s, job #%d).", tokens[2], run.ID, run.JobID)), nil)

	case "resume":
		if len(tokens) != 3 {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Usage: /schedule resume <id>"), nil)
			return
		}
		task, found, err := r.store.GetScheduledTask(ctx, tokens[2])
		if err != nil || !found {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Schedule not found."), nil)
			return
		}
		nextUTC, _, hasNext, err := schedule.NextOccurrence(task.ScheduleKind, task.ScheduleSpec, task.Timezone, time.Now().UTC())
		if err != nil || !hasNext {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Schedule has no future occurrence to resume."), nil)
			return
		}
		ok, err := r.store.SetScheduledTaskEnabled(ctx, task.ID, true, nextUTC.Format(time.RFC3339Nano))
		if err != nil || !ok {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Could not resume schedule."), nil)
			return
		}
		r.WakeScheduler()
		_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage(fmt.Sprintf("Resumed schedule %s. Next run (UTC): %s", task.ID, nextUTC.Format(time.RFC3339))), nil)

	case "delete":
		if len(tokens) != 3 {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Usage: /schedule delete <id>"), nil)
			return
		}
		ok, err := r.store.DeleteScheduledTask(ctx, tokens[2])
		if err != nil || !ok {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Schedule not found."), nil)
			return
		}
		r.WakeScheduler()
		_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Deleted schedule "+tokens[2]+". Run history was preserved."), nil)

	case "runs":
		if len(tokens) != 3 {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Usage: /schedule runs <id>"), nil)
			return
		}
		runs, err := r.store.ListScheduledRuns(ctx, tokens[2], 15)
		if err != nil {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Could not load runs: "+err.Error()), nil)
			return
		}
		if len(runs) == 0 {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("No runs recorded for "+tokens[2]+"."), nil)
			return
		}
		var b strings.Builder
		for _, run := range runs {
			fmt.Fprintf(&b, "- %s · %s · delivery=%s · scheduled=%s", run.ID, run.Status, run.DeliveryStatus, run.ScheduledAt)
			if run.Error != "" {
				fmt.Fprintf(&b, " (%s)", shortLabel(run.Error, 60))
			}
			b.WriteByte('\n')
		}
		_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage(strings.TrimSpace(b.String())), nil)

	case "cancel-run":
		if len(tokens) != 3 {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Usage: /schedule cancel-run <run-id>"), nil)
			return
		}
		jobID, status, cancelled, err := r.store.CancelScheduledRun(ctx, tokens[2])
		if err != nil {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Could not cancel run: "+err.Error()), nil)
			return
		}
		if cancelled {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Cancelled queued run "+tokens[2]+"."), nil)
			return
		}
		if status == "running" && jobID > 0 && r.requestStopJob(jobID) {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Stop requested for active run "+tokens[2]+"."), nil)
			return
		}
		_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Run not found or no longer cancellable."), nil)

	case "add":
		task, err := parseScheduleAdd(tokens[2:], r.botTimezone(), time.Now().UTC())
		if err != nil {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Could not create schedule: "+err.Error()), nil)
			return
		}
		if err := r.store.CreateScheduledTask(ctx, task); err != nil {
			_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Could not save schedule: "+err.Error()), nil)
			return
		}
		r.WakeScheduler()
		note := ""
		if task.Kind == "agent_turn" {
			note = "\nNote: this prompt will run automatically with this Bot owner's authorization."
		}
		_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage(fmt.Sprintf("Created %s schedule %s\nTimezone: %s\nNext run (UTC): %s\nMisfire policy: %s%s",
			task.Kind, task.ID, task.Timezone, task.NextRunAt, task.MisfirePolicy, note)), nil)

	default:
		_, _ = r.sendRichMessage(ctx, chatID, plainRichMessage("Unknown /schedule subcommand. Use /schedule help."), nil)
	}
}

func parseScheduleAdd(args []string, defaultTZ string, now time.Time) (store.ScheduledTask, error) {
	if len(args) < 1 {
		return store.ScheduledTask{}, fmt.Errorf("specify 'reminder' or 'agent'")
	}
	rawKind := strings.ToLower(args[0])
	kind := ""
	switch rawKind {
	case "reminder":
		kind = "reminder"
	case "agent", "agent_turn":
		kind = "agent_turn"
	default:
		return store.ScheduledTask{}, fmt.Errorf("kind must be 'reminder' or 'agent'")
	}
	flags := make(map[string]string)
	for i := 1; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "--") {
			return store.ScheduledTask{}, fmt.Errorf("unexpected argument %q", args[i])
		}
		name, inline, hasInline := strings.Cut(strings.TrimPrefix(args[i], "--"), "=")
		if hasInline {
			flags[name] = inline
			continue
		}
		if name == "silent-if-empty" || name == "no-isolate" || name == "remember-last-run" {
			flags[name] = "true"
			continue
		}
		if i+1 >= len(args) {
			return store.ScheduledTask{}, fmt.Errorf("missing value for --%s", name)
		}
		i++
		flags[name] = args[i]
	}
	name := strings.TrimSpace(flags["name"])
	if name == "" {
		return store.ScheduledTask{}, fmt.Errorf("--name is required")
	}
	payload := strings.TrimSpace(flags["text"])
	if kind == "agent_turn" {
		payload = strings.TrimSpace(flags["prompt"])
		if payload == "" {
			payload = strings.TrimSpace(flags["text"])
		}
	}
	if payload == "" {
		if kind == "reminder" {
			return store.ScheduledTask{}, fmt.Errorf("--text is required for reminders")
		}
		return store.ScheduledTask{}, fmt.Errorf("--prompt is required for agent tasks")
	}
	tz := strings.TrimSpace(flags["timezone"])
	if tz == "" {
		tz = defaultTZ
	}
	tz, _, err := schedule.ParseTimezone(tz)
	if err != nil {
		return store.ScheduledTask{}, err
	}
	misfire := strings.TrimSpace(flags["misfire"])
	if misfire == "" {
		misfire = "run_once"
	}
	if misfire != "run_once" && misfire != "skip" {
		return store.ScheduledTask{}, fmt.Errorf("--misfire must be run_once or skip")
	}
	var scheduleKind, scheduleSpec string
	switch {
	case flags["at"] != "":
		scheduleKind, scheduleSpec = "once", strings.TrimSpace(flags["at"])
	case flags["daily"] != "":
		scheduleKind, scheduleSpec = "calendar", "daily "+strings.TrimSpace(flags["daily"])
	case flags["weekly"] != "":
		t := strings.TrimSpace(flags["time"])
		if t == "" {
			return store.ScheduledTask{}, fmt.Errorf("--time HH:MM is required with --weekly")
		}
		scheduleKind, scheduleSpec = "calendar", "weekly "+strings.TrimSpace(flags["weekly"])+" "+t
	case flags["every"] != "":
		scheduleKind, scheduleSpec = "interval", strings.TrimSpace(flags["every"])
	default:
		return store.ScheduledTask{}, fmt.Errorf("specify one of --at, --daily, --weekly --time, or --every")
	}
	nextUTC, err := schedule.ValidateSpec(scheduleKind, scheduleSpec, tz, now)
	if err != nil {
		return store.ScheduledTask{}, err
	}
	catchUpMax := schedule.DefaultCatchUpMaxMinutes
	if rawCatchUp := strings.TrimSpace(flags["catch-up-max"]); rawCatchUp != "" {
		v, convErr := strconv.Atoi(rawCatchUp)
		if convErr != nil || v < 0 {
			return store.ScheduledTask{}, fmt.Errorf("--catch-up-max must be a non-negative integer")
		}
		catchUpMax = v
	}
	return store.ScheduledTask{
		ID:                schedule.NewID("sch"),
		Name:              name,
		Kind:              kind,
		Payload:           payload,
		ScheduleKind:      scheduleKind,
		ScheduleSpec:      scheduleSpec,
		Timezone:          tz,
		NextRunAt:         nextUTC.UTC().Format(time.RFC3339Nano),
		Enabled:           true,
		MisfirePolicy:     misfire,
		OverlapPolicy:     "skip",
		Model:             strings.TrimSpace(flags["model"]),
		PrecheckCmd:       strings.TrimSpace(flags["precheck"]),
		SilentIfEmpty:     strings.EqualFold(flags["silent-if-empty"], "true"),
		IsolatedSession:   !strings.EqualFold(flags["no-isolate"], "true"),
		RememberLastRun:   strings.EqualFold(flags["remember-last-run"], "true"),
		CatchUpMaxMinutes: catchUpMax,
	}, nil
}

func tokenizeArgs(input string) ([]string, error) {
	var args []string
	var current strings.Builder
	inToken := false
	quote := byte(0)
	for i := 0; i < len(input); i++ {
		ch := input[i]
		if quote != 0 {
			if ch == '\\' && i+1 < len(input) && quote == '"' {
				i++
				current.WriteByte(input[i])
				continue
			}
			if ch == quote {
				quote = 0
				continue
			}
			current.WriteByte(ch)
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			inToken = true
			continue
		}
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			if inToken {
				args = append(args, current.String())
				current.Reset()
				inToken = false
			}
			continue
		}
		inToken = true
		current.WriteByte(ch)
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote")
	}
	if inToken {
		args = append(args, current.String())
	}
	return args, nil
}
