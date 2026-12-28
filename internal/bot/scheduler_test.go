package bot

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/go-telegram/bot/models"
	"tgbot/internal/schedule"
	"tgbot/internal/store"
)

type fakeTranscriber struct {
	text string
	err  error
}

func (*fakeTranscriber) Name() string { return "fake" }
func (f *fakeTranscriber) Transcribe(context.Context, string) (string, error) {
	return f.text, f.err
}

func TestFinalWaitingDoesNotLeakOnDeliveryFailure(t *testing.T) {
	fixture := newMenuTestRuntime(t)
	runtime := fixture.runtime
	ctx := context.Background()
	job, _, err := runtime.store.Enqueue(ctx, 501, 42, 1, "work")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = runtime.store.StartJobWithRecovery(ctx, job.ID, "codex", "", "", nil)
	_ = runtime.store.CompleteJob(ctx, job.ID, "answer", nil, nil, "completed", "", "", nil)
	job.Answer = "answer"
	job.Status = "completed"
	job.DeliveryRichParts = 999 // Forces deliverRichReply error.
	if err := runtime.deliverJob(ctx, job); err == nil {
		t.Fatal("expected delivery error")
	}
	if got := runtime.rateState(42).finalWaiting.Load(); got != 0 {
		t.Fatalf("finalWaiting leaked = %d, want 0", got)
	}
}

func TestScheduleCommandsCreateListPauseResumeAndDelete(t *testing.T) {
	fixture := newMenuTestRuntime(t)
	runtime := fixture.runtime
	runtime.scheduleWake = make(chan struct{}, 1)
	ctx := context.Background()

	runtime.handleScheduleCommand(ctx, 42, `/schedule add reminder --name "Standup" --daily 09:00 --timezone UTC --text "Time for standup"`)
	tasks, err := runtime.store.ListScheduledTasks(ctx)
	if err != nil || len(tasks) != 1 || tasks[0].Kind != "reminder" || tasks[0].Name != "Standup" {
		t.Fatalf("created tasks = %+v, err = %v", tasks, err)
	}
	id := tasks[0].ID
	runtime.handleScheduleCommand(ctx, 42, "/schedule list")
	if !strings.Contains((*fixture.sent)[len(*fixture.sent)-1], id) {
		t.Fatalf("list output missing ID %s: %q", id, (*fixture.sent)[len(*fixture.sent)-1])
	}
	runtime.handleScheduleCommand(ctx, 42, "/schedule pause "+id)
	task, found, err := runtime.store.GetScheduledTask(ctx, id)
	if err != nil || !found || task.Enabled {
		t.Fatalf("expected paused task, got %+v", task)
	}
	runtime.handleScheduleCommand(ctx, 42, "/schedule resume "+id)
	task, found, err = runtime.store.GetScheduledTask(ctx, id)
	if err != nil || !found || !task.Enabled {
		t.Fatalf("expected resumed task, got %+v", task)
	}
	runtime.handleScheduleCommand(ctx, 42, "/schedule delete "+id)
	tasks, _ = runtime.store.ListScheduledTasks(ctx)
	if len(tasks) != 0 {
		t.Fatalf("expected deleted task, got %+v", tasks)
	}
}

func TestProcessDueSchedulesDeliversReminderAndQueuesAgentTurn(t *testing.T) {
	fixture := newMenuTestRuntime(t)
	runtime := fixture.runtime
	runtime.queue = make(chan store.Job, 4)
	ctx := context.Background()

	past := time.Now().UTC().Add(-5 * time.Minute).Format(time.RFC3339Nano)
	rem := store.ScheduledTask{
		ID: schedule.NewID("sch"), Name: "Ping", Kind: "reminder", Payload: "Drink water",
		ScheduleKind: "interval", ScheduleSpec: "1h", Timezone: "UTC",
		NextRunAt: past, Enabled: true, MisfirePolicy: "run_once", OverlapPolicy: "skip",
	}
	agent := store.ScheduledTask{
		ID: schedule.NewID("sch"), Name: "Audit", Kind: "agent_turn", Payload: "Run health check",
		ScheduleKind: "interval", ScheduleSpec: "1h", Timezone: "UTC",
		NextRunAt: past, Enabled: true, MisfirePolicy: "run_once", OverlapPolicy: "skip",
	}
	if err := runtime.store.CreateScheduledTask(ctx, rem); err != nil {
		t.Fatal(err)
	}
	if err := runtime.store.CreateScheduledTask(ctx, agent); err != nil {
		t.Fatal(err)
	}
	runtime.processDueSchedules(ctx)
	// Reminder should have been delivered immediately with delayed prefix.
	joined := strings.Join(*fixture.sent, "\n")
	if !strings.Contains(joined, "Drink water") || !strings.Contains(joined, "Delayed reminder") {
		t.Fatalf("reminder not delivered: %#v", *fixture.sent)
	}
	runs, err := runtime.store.ListScheduledRuns(ctx, rem.ID, 5)
	if err != nil || len(runs) != 1 || runs[0].Status != "completed" || runs[0].DeliveryStatus != "delivered" {
		t.Fatalf("reminder run state = %+v, err = %v", runs, err)
	}
	// Agent turn should be pushed into FIFO queue.
	select {
	case job := <-runtime.queue:
		if job.Kind != "provider_turn" || job.Source != "schedule" || job.Text != "Run health check" {
			t.Fatalf("queued scheduled job = %+v", job)
		}
	default:
		t.Fatal("scheduled agent turn was not queued")
	}
}

func TestHandleUpdateTranscribesVoiceMessageWhenConfigured(t *testing.T) {
	runtime, capture := newCommandRuntime(t)
	runtime.transcriber = &fakeTranscriber{text: "check the build"}
	runtime.handleUpdate(context.Background(), runtime.telegram, &models.Update{
		ID: 88,
		Message: &models.Message{
			ID:   88,
			From: &models.User{ID: 42},
			Chat: models.Chat{ID: 42, Type: "private"},
			Voice: &models.Voice{
				FileID:   "doc",
				FileSize: int64(len("downloaded file")),
				MimeType: "audio/ogg",
			},
		},
	})
	select {
	case job := <-runtime.queue:
		if !strings.Contains(job.Text, "check the build") {
			t.Fatalf("transcribed job text = %q", job.Text)
		}
	default:
		t.Fatal("transcribed voice message was not queued")
	}
	capture.mu.Lock()
	defer capture.mu.Unlock()
	if !strings.Contains(strings.Join(capture.texts, "\n"), "Transcribed voice message: check the build") {
		t.Fatalf("missing transcript echo: %#v", capture.texts)
	}
	if !strings.Contains(strings.Join(capture.replyParams, "\n"), `"message_id":88`) {
		t.Fatalf("expected voice transcript reply anchored to message 88, got %#v", capture.replyParams)
	}
}
