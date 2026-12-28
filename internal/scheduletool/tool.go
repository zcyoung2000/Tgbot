package scheduletool

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"tgbot/internal/schedule"
	"tgbot/internal/store"
	"tgbot/internal/toolserver"
)

const SocketEnvironment = "TGBOT_SCHEDULE_SOCKET"

type CreateInput struct {
	Kind              string `json:"kind"`
	Name              string `json:"name"`
	Payload           string `json:"payload"`
	ScheduleKind      string `json:"scheduleKind"`
	ScheduleSpec      string `json:"scheduleSpec"`
	Timezone          string `json:"timezone,omitempty"`
	MisfirePolicy     string `json:"misfirePolicy,omitempty"`
	Model             string `json:"model,omitempty"`
	PrecheckCmd       string `json:"precheckCmd,omitempty"`
	SilentIfEmpty     bool   `json:"silentIfEmpty,omitempty"`
	NoIsolate         bool   `json:"noIsolate,omitempty"`
	RememberLastRun   bool   `json:"rememberLastRun,omitempty"`
	CatchUpMaxMinutes int    `json:"catchUpMaxMinutes,omitempty"`
}

type request struct {
	Action     string       `json:"action"`
	ScheduleID string       `json:"scheduleId,omitempty"`
	Create     *CreateInput `json:"create,omitempty"`
}

type response struct {
	Message string `json:"message,omitempty"`
	Error   string `json:"error,omitempty"`
}

func Start(
	ctx context.Context,
	st *store.Store,
	defaultTZ string,
	onWake func(),
	onRunNow func(context.Context, string) (store.ScheduledRun, error),
) (string, func(), error) {
	return toolserver.Start(ctx, "tgbot-schedule-", "schedule.sock", func(serveCtx context.Context, conn net.Conn) {
		serve(serveCtx, conn, st, defaultTZ, onWake, onRunNow)
	})
}

func serve(
	ctx context.Context,
	conn net.Conn,
	st *store.Store,
	defaultTZ string,
	onWake func(),
	onRunNow func(context.Context, string) (store.ScheduledRun, error),
) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	var in request
	if err := json.NewDecoder(io.LimitReader(conn, 256*1024)).Decode(&in); err != nil {
		writeResp(conn, response{Error: "invalid schedule request"})
		return
	}
	if ctx.Err() != nil {
		writeResp(conn, response{Error: "the task is no longer active"})
		return
	}
	writeResp(conn, dispatch(ctx, st, defaultTZ, onWake, onRunNow, in))
}

func dispatch(
	ctx context.Context,
	st *store.Store,
	defaultTZ string,
	onWake func(),
	onRunNow func(context.Context, string) (store.ScheduledRun, error),
	in request,
) response {
	wake := func() {
		if onWake != nil {
			onWake()
		}
	}
	switch in.Action {
	case "list":
		tasks, err := st.ListScheduledTasks(ctx)
		if err != nil {
			return response{Error: err.Error()}
		}
		if len(tasks) == 0 {
			return response{Message: "No scheduled tasks configured."}
		}
		var b strings.Builder
		for _, t := range tasks {
			state := "enabled"
			if !t.Enabled {
				state = "paused"
			}
			extra := ""
			if t.Model != "" {
				extra += " model=" + t.Model
			}
			if t.IsolatedSession {
				extra += " isolated"
			}
			if t.SilentIfEmpty {
				extra += " silent"
			}
			if t.ConsecutiveFailures >= 3 {
				extra += fmt.Sprintf(" backoff(fails=%d)", t.ConsecutiveFailures)
			}
			fmt.Fprintf(&b, "%s\t[%s, %s, %s]%s\t%s\tnext=%s\n", t.ID, t.Kind, state, t.Timezone, extra, t.Name, t.NextRunAt)
		}
		return response{Message: strings.TrimSpace(b.String())}
	case "show":
		task, found, err := st.GetScheduledTask(ctx, in.ScheduleID)
		if err != nil {
			return response{Error: err.Error()}
		}
		if !found {
			return response{Error: fmt.Sprintf("schedule %q not found", in.ScheduleID)}
		}
		data, err := json.MarshalIndent(task, "", "  ")
		if err != nil {
			return response{Error: err.Error()}
		}
		return response{Message: string(data)}
	case "create":
		if in.Create == nil {
			return response{Error: "schedule definition is required"}
		}
		sc := in.Create
		tz := strings.TrimSpace(sc.Timezone)
		if tz == "" {
			tz = defaultTZ
		}
		tz, _, err := schedule.ParseTimezone(tz)
		if err != nil {
			return response{Error: err.Error()}
		}
		misfire := strings.TrimSpace(sc.MisfirePolicy)
		if misfire == "" {
			misfire = "run_once"
		}
		if misfire != "run_once" && misfire != "skip" {
			return response{Error: "misfire policy must be run_once or skip"}
		}
		nextUTC, err := schedule.ValidateSpec(sc.ScheduleKind, sc.ScheduleSpec, tz, time.Now().UTC())
		if err != nil {
			return response{Error: err.Error()}
		}
		catchUp := sc.CatchUpMaxMinutes
		if catchUp <= 0 {
			catchUp = schedule.DefaultCatchUpMaxMinutes
		}
		task := store.ScheduledTask{
			ID:                schedule.NewID("sch"),
			Name:              strings.TrimSpace(sc.Name),
			Kind:              sc.Kind,
			Payload:           strings.TrimSpace(sc.Payload),
			ScheduleKind:      sc.ScheduleKind,
			ScheduleSpec:      strings.TrimSpace(sc.ScheduleSpec),
			Timezone:          tz,
			NextRunAt:         nextUTC.UTC().Format(time.RFC3339Nano),
			Enabled:           true,
			MisfirePolicy:     misfire,
			OverlapPolicy:     "skip",
			Model:             strings.TrimSpace(sc.Model),
			PrecheckCmd:       strings.TrimSpace(sc.PrecheckCmd),
			SilentIfEmpty:     sc.SilentIfEmpty,
			IsolatedSession:   !sc.NoIsolate,
			RememberLastRun:   sc.RememberLastRun,
			CatchUpMaxMinutes: catchUp,
		}
		if err := st.CreateScheduledTask(ctx, task); err != nil {
			return response{Error: err.Error()}
		}
		wake()
		return response{Message: fmt.Sprintf("Schedule %s created (next run UTC: %s)", task.ID, nextUTC.Format(time.RFC3339))}
	case "pause":
		ok, err := st.SetScheduledTaskEnabled(ctx, in.ScheduleID, false, "")
		if err != nil {
			return response{Error: err.Error()}
		}
		if !ok {
			return response{Error: fmt.Sprintf("schedule %q not found", in.ScheduleID)}
		}
		wake()
		return response{Message: "Schedule paused: " + in.ScheduleID}
	case "resume":
		task, found, err := st.GetScheduledTask(ctx, in.ScheduleID)
		if err != nil {
			return response{Error: err.Error()}
		}
		if !found {
			return response{Error: fmt.Sprintf("schedule %q not found", in.ScheduleID)}
		}
		nextUTC, _, hasNext, err := schedule.NextOccurrence(task.ScheduleKind, task.ScheduleSpec, task.Timezone, time.Now().UTC())
		if err != nil || !hasNext {
			return response{Error: "schedule has no future occurrence to resume"}
		}
		ok, err := st.SetScheduledTaskEnabled(ctx, task.ID, true, nextUTC.Format(time.RFC3339Nano))
		if err != nil || !ok {
			return response{Error: "could not resume schedule"}
		}
		wake()
		return response{Message: fmt.Sprintf("Schedule resumed: %s (next run UTC: %s)", task.ID, nextUTC.Format(time.RFC3339))}
	case "delete":
		ok, err := st.DeleteScheduledTask(ctx, in.ScheduleID)
		if err != nil {
			return response{Error: err.Error()}
		}
		if !ok {
			return response{Error: fmt.Sprintf("schedule %q not found", in.ScheduleID)}
		}
		wake()
		return response{Message: "Schedule deleted: " + in.ScheduleID}
	case "run":
		if onRunNow == nil {
			return response{Error: "run-now handler is unavailable"}
		}
		run, err := onRunNow(ctx, in.ScheduleID)
		if err != nil {
			return response{Error: err.Error()}
		}
		return response{Message: fmt.Sprintf("Triggered run %s (status=%s, job=%d)", run.ID, run.Status, run.JobID)}
	case "runs":
		runs, err := st.ListScheduledRuns(ctx, in.ScheduleID, 20)
		if err != nil {
			return response{Error: err.Error()}
		}
		if len(runs) == 0 {
			return response{Message: "No runs recorded for " + in.ScheduleID}
		}
		var b strings.Builder
		for _, r := range runs {
			fmt.Fprintf(&b, "%s\t%s\tdelivery=%s\tscheduled=%s", r.ID, r.Status, r.DeliveryStatus, r.ScheduledAt)
			if r.Error != "" {
				fmt.Fprintf(&b, "\terror=%s", r.Error)
			}
			b.WriteByte('\n')
		}
		return response{Message: strings.TrimSpace(b.String())}
	default:
		return response{Error: "unknown schedule operation"}
	}
}

func writeResp(conn net.Conn, r response) {
	_ = json.NewEncoder(conn).Encode(r)
}

func Execute(arguments []string, stdout io.Writer) error {
	req, err := parseArgs(arguments)
	if err != nil {
		return err
	}
	socket := os.Getenv(SocketEnvironment)
	if socket == "" {
		return errors.New("tgbot-schedule is only available during an active task")
	}
	conn, err := net.DialTimeout("unix", socket, 5*time.Second)
	if err != nil {
		return fmt.Errorf("connect to Tgbot schedule tool: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return err
	}
	var res response
	if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&res); err != nil {
		return err
	}
	if res.Error != "" {
		return errors.New(res.Error)
	}
	_, err = fmt.Fprintln(stdout, res.Message)
	return err
}

func parseArgs(arguments []string) (request, error) {
	var parsed request
	matched := false
	root := &cobra.Command{Use: "tgbot-schedule", SilenceUsage: true, SilenceErrors: true}
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)

	root.AddCommand(&cobra.Command{
		Use: "list", Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			parsed = request{Action: "list"}
			matched = true
			return nil
		},
	})
	for _, verb := range []string{"show", "pause", "resume", "delete", "run", "runs"} {
		v := verb
		root.AddCommand(&cobra.Command{
			Use: v + " <id>", Args: cobra.ExactArgs(1),
			RunE: func(_ *cobra.Command, args []string) error {
				parsed = request{Action: v, ScheduleID: args[0]}
				matched = true
				return nil
			},
		})
	}

	var kind, name, at, daily, weekly, clock, every, tz, misfire, text, prompt, model, precheck string
	var silentIfEmpty, noIsolate, rememberLastRun bool
	var catchUpMax int
	createCmd := &cobra.Command{
		Use: "create", Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			switch strings.ToLower(strings.TrimSpace(kind)) {
			case "reminder":
				kind = "reminder"
			case "agent", "agent_turn":
				kind = "agent_turn"
			default:
				return errors.New("--kind must be reminder or agent")
			}
			if strings.TrimSpace(name) == "" {
				return errors.New("--name is required")
			}
			payload := strings.TrimSpace(text)
			if kind == "agent_turn" {
				payload = strings.TrimSpace(prompt)
				if payload == "" {
					payload = strings.TrimSpace(text)
				}
			}
			if payload == "" {
				return errors.New("--text or --prompt is required")
			}
			var scheduleKind, scheduleSpec string
			switch {
			case strings.TrimSpace(at) != "":
				scheduleKind, scheduleSpec = "once", strings.TrimSpace(at)
			case strings.TrimSpace(daily) != "":
				scheduleKind, scheduleSpec = "calendar", "daily "+strings.TrimSpace(daily)
			case strings.TrimSpace(weekly) != "":
				if strings.TrimSpace(clock) == "" {
					return errors.New("--time HH:MM is required with --weekly")
				}
				scheduleKind, scheduleSpec = "calendar", "weekly "+strings.TrimSpace(weekly)+" "+strings.TrimSpace(clock)
			case strings.TrimSpace(every) != "":
				scheduleKind, scheduleSpec = "interval", strings.TrimSpace(every)
			default:
				return errors.New("specify one of --at, --daily, --weekly --time, or --every")
			}
			parsed = request{
				Action: "create",
				Create: &CreateInput{
					Kind:              kind,
					Name:              strings.TrimSpace(name),
					Payload:           payload,
					ScheduleKind:      scheduleKind,
					ScheduleSpec:      scheduleSpec,
					Timezone:          strings.TrimSpace(tz),
					MisfirePolicy:     strings.TrimSpace(misfire),
					Model:             strings.TrimSpace(model),
					PrecheckCmd:       strings.TrimSpace(precheck),
					SilentIfEmpty:     silentIfEmpty,
					NoIsolate:         noIsolate,
					RememberLastRun:   rememberLastRun,
					CatchUpMaxMinutes: catchUpMax,
				},
			}
			matched = true
			return nil
		},
	}
	createCmd.Flags().StringVar(&kind, "kind", "", "reminder or agent")
	createCmd.Flags().StringVar(&name, "name", "", "schedule name")
	createCmd.Flags().StringVar(&at, "at", "", "one-time timestamp")
	createCmd.Flags().StringVar(&daily, "daily", "", "daily time HH:MM")
	createCmd.Flags().StringVar(&weekly, "weekly", "", "weekdays e.g. Mon,Wed")
	createCmd.Flags().StringVar(&clock, "time", "", "time HH:MM for --weekly")
	createCmd.Flags().StringVar(&every, "every", "", "interval duration e.g. 30m, 2h")
	createCmd.Flags().StringVar(&tz, "timezone", "", "IANA timezone")
	createCmd.Flags().StringVar(&misfire, "misfire", "run_once", "run_once or skip")
	createCmd.Flags().StringVar(&text, "text", "", "reminder text")
	createCmd.Flags().StringVar(&prompt, "prompt", "", "agent prompt")
	createCmd.Flags().StringVar(&model, "model", "", "optional model override for agent tasks")
	createCmd.Flags().StringVar(&precheck, "precheck", "", "optional 0-token shell precheck command")
	createCmd.Flags().BoolVar(&silentIfEmpty, "silent-if-empty", false, "suppress delivery on [SILENT] or NOTHING_NEW")
	createCmd.Flags().BoolVar(&noIsolate, "no-isolate", false, "run inside the main conversation session")
	createCmd.Flags().BoolVar(&rememberLastRun, "remember-last-run", false, "include previous run report summary")
	createCmd.Flags().IntVar(&catchUpMax, "catch-up-max", 0, "max catch-up window in minutes (default 720)")
	root.AddCommand(createCmd)

	root.SetArgs(arguments)
	if err := root.Execute(); err != nil {
		return request{}, err
	}
	if !matched {
		return request{}, errors.New("usage: tgbot-schedule list|show|create|pause|resume|delete|run|runs")
	}
	return parsed, nil
}
