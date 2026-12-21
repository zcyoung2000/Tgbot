package store

import (
	"context"
	"encoding/json"
	"testing"
)

func TestMessagesPersistInChronologicalOrder(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	messagesToSave := []struct {
		role    string
		content string
	}{
		{role: "user", content: "first"},
		{role: "assistant", content: "reply"},
		{role: "user", content: "second"},
	}
	for _, message := range messagesToSave {
		if err := s.AddMessage(ctx, message.role, message.content); err != nil {
			t.Fatal(err)
		}
	}
	messages, err := s.RecentMessages(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 || messages[0].Content != "reply" || messages[1].Content != "second" {
		t.Fatalf("unexpected messages: %#v", messages)
	}
}

func TestStateRoundTripsJSON(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SetState(context.Background(), "provider", map[string]string{"name": "codex"}); err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	found, err := s.GetState(context.Background(), "provider", &got)
	if err != nil {
		t.Fatal(err)
	}
	if !found || got["name"] != "codex" {
		t.Fatalf("found=%v state=%v", found, got)
	}
}

func TestEnqueueIsIdempotentAndPersistsMessageAtomically(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	_, _, err = s.Enqueue(ctx, 41, 100, 6, "prior task")
	if err != nil {
		t.Fatal(err)
	}
	first, inserted, err := s.Enqueue(ctx, 42, 100, 7, "first task")
	if err != nil {
		t.Fatal(err)
	}
	if !inserted {
		t.Fatal("first enqueue was not inserted")
	}
	second, inserted, err := s.Enqueue(ctx, 42, 100, 7, "first task")
	if err != nil {
		t.Fatal(err)
	}
	if inserted || second.ID != first.ID {
		t.Fatalf("duplicate enqueue created a job: first=%+v second=%+v inserted=%v", first, second, inserted)
	}
	_, messages, err := s.ContextBeforeUpdate(ctx, 42, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || messages[0].Content != "prior task" {
		t.Fatalf("unexpected persisted messages: %+v", messages)
	}
}

func TestRunningJobsBecomeInterruptedAndQueuedJobsSurvive(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	running, _, err := s.Enqueue(ctx, 1, 10, 1, "active")
	if err != nil {
		t.Fatal(err)
	}
	queued, _, err := s.Enqueue(ctx, 2, 10, 2, "waiting")
	if err != nil {
		t.Fatal(err)
	}
	started, err := s.StartJob(ctx, running.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !started {
		t.Fatal("queued job did not start")
	}
	if err := s.SetProgressMessage(ctx, running.ID, 91); err != nil {
		t.Fatal(err)
	}
	interrupted, err := s.MarkInterrupted(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(interrupted) != 1 || interrupted[0].ID != running.ID || interrupted[0].ProgressMessageID != 91 {
		t.Fatalf("unexpected interrupted jobs: %+v", interrupted)
	}
	remaining, err := s.QueuedJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 1 || remaining[0].ID != queued.ID {
		t.Fatalf("queued job was not retained: %+v", remaining)
	}
}

func TestCompletedReplyRemainsInOutboxUntilDelivered(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	job, _, err := s.Enqueue(ctx, 7, 10, 3, "task")
	if err != nil {
		t.Fatal(err)
	}
	started, err := s.StartJob(ctx, job.ID)
	if err != nil || !started {
		t.Fatalf("StartJob = %v, %v", started, err)
	}
	usage := json.RawMessage(`{"inputTokens":12}`)
	if err := s.CompleteJob(ctx, job.ID, "answer", []string{"generated.md"}, usage, "completed", "", "", nil); err != nil {
		t.Fatal(err)
	}
	undelivered, err := s.UndeliveredJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(undelivered) != 1 || undelivered[0].Answer != "answer" || len(undelivered[0].Files) != 1 || undelivered[0].Files[0] != "generated.md" || string(undelivered[0].Usage) != string(usage) {
		t.Fatalf("unexpected outbox: %+v", undelivered)
	}
	if err := s.MarkRichReplyDelivered(ctx, job.ID, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.AdvanceDeliveryFiles(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	undelivered, err = s.UndeliveredJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(undelivered) != 1 || undelivered[0].DeliveryTextParts != 1 || !undelivered[0].DeliveryRichDocumentsSent || undelivered[0].DeliveryFilesSent != 1 {
		t.Fatalf("delivery progress was not persisted: %+v", undelivered)
	}
	if err := s.MarkDelivered(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	undelivered, err = s.UndeliveredJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(undelivered) != 0 {
		t.Fatalf("delivered job remained in outbox: %+v", undelivered)
	}
}

func TestContextCompactsOldMessagesAndKeepsRecentVerbatim(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	var current int64
	for update := int64(1); update <= 25; update++ {
		job, _, err := s.Enqueue(ctx, update, 10, int(update), "message-"+string(rune('a'+update)))
		if err != nil {
			t.Fatal(err)
		}
		if update == 25 {
			current = job.UpdateID
		}
	}
	summary, recent, err := s.ContextBeforeUpdate(ctx, current, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) != 20 {
		t.Fatalf("recent message count = %d", len(recent))
	}
	if summary == "" {
		t.Fatal("old messages were not compacted")
	}
	if recent[0].Content != "message-f" {
		t.Fatalf("first recent message = %q", recent[0].Content)
	}
}

func TestSwitchProviderClearsThatProvidersNativeCursor(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if err := s.SetState(ctx, "provider_cursor_codex", "old-session"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(ctx, "provider_cursor_pi", "pi-session"); err != nil {
		t.Fatal(err)
	}
	if err := s.SwitchProvider(ctx, "codex"); err != nil {
		t.Fatal(err)
	}
	var selected, cursor string
	found, err := s.GetState(ctx, "selected_provider", &selected)
	if err != nil || !found || selected != "codex" {
		t.Fatalf("provider selection = %q, %v, %v", selected, found, err)
	}
	found, err = s.GetState(ctx, "provider_cursor_codex", &cursor)
	if err != nil || found {
		t.Fatalf("old Codex cursor remains: %q, %v, %v", cursor, found, err)
	}
	found, err = s.GetState(ctx, "provider_cursor_pi", &cursor)
	if err != nil || !found || cursor != "pi-session" {
		t.Fatalf("Pi cursor changed: %q, %v, %v", cursor, found, err)
	}
}

func TestSwitchAntigravityAccountStoresSelectionAndPreservesAccountCursors(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	accountID := "8f028003e37a44d6b43b10319ea37f16"
	if err := s.SetState(ctx, "provider_cursor_antigravity_"+accountID, "old-account-session"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(ctx, "provider_cursor_antigravity_other", "other-account-session"); err != nil {
		t.Fatal(err)
	}
	if err := s.SwitchAntigravityAccount(ctx, accountID); err != nil {
		t.Fatal(err)
	}
	var selected, selectedAccount, cursor string
	found, err := s.GetState(ctx, "selected_provider", &selected)
	if err != nil || !found || selected != "antigravity" {
		t.Fatalf("provider selection = %q, %v, %v", selected, found, err)
	}
	found, err = s.GetState(ctx, "selected_antigravity_account", &selectedAccount)
	if err != nil || !found || selectedAccount != accountID {
		t.Fatalf("Antigravity account selection = %q, %v, %v", selectedAccount, found, err)
	}
	found, err = s.GetState(ctx, "provider_cursor_antigravity_"+accountID, &cursor)
	if err != nil || !found || cursor != "old-account-session" {
		t.Fatalf("selected account cursor changed: %q, %v, %v", cursor, found, err)
	}
	found, err = s.GetState(ctx, "provider_cursor_antigravity_other", &cursor)
	if err != nil || !found || cursor != "other-account-session" {
		t.Fatalf("other account cursor changed: %q, %v, %v", cursor, found, err)
	}
	if err := s.ClearProviderSelection(ctx); err != nil {
		t.Fatal(err)
	}
	found, err = s.GetState(ctx, "selected_antigravity_account", &selectedAccount)
	if err != nil || found {
		t.Fatalf("Antigravity account selection remained after resetting provider defaults: %q, %v, %v", selectedAccount, found, err)
	}
}

func TestClearConversationCancelsQueuedJobsAndRemovesTranscript(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	job, _, err := s.Enqueue(ctx, 19, 10, 2, "pending")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(ctx, "conversation_summary", "old summary"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(ctx, "provider_cursor_codex", "thread-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearConversation(ctx); err != nil {
		t.Fatal(err)
	}
	started, err := s.StartJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if started {
		t.Fatal("queued job remained runnable after clear")
	}
	var summary, cursor string
	if found, err := s.GetState(ctx, "conversation_summary", &summary); err != nil || found {
		t.Fatalf("summary remains: %q, %v, %v", summary, found, err)
	}
	if found, err := s.GetState(ctx, "provider_cursor_codex", &cursor); err != nil || found {
		t.Fatalf("provider cursor remains: %q, %v, %v", cursor, found, err)
	}
	messages, err := s.RecentMessages(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 0 {
		t.Fatalf("messages remain: %+v", messages)
	}
}
