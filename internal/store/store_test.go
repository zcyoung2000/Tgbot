package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

func TestOpenMigratesLegacySQLiteSchemaAndRejectsBlockedPaths(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "conversation.sqlite"), []byte("blocked"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(root); err == nil {
		t.Fatal("opened a non-SQLite conversation file")
	}
	blockedRoot := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blockedRoot, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(filepath.Join(blockedRoot, "data")); err == nil {
		t.Fatal("created SQLite below a regular file")
	}

	legacyRoot := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(legacyRoot, "conversation.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	legacySchema := "CREATE TABLE messages (id INTEGER PRIMARY KEY AUTOINCREMENT, role TEXT NOT NULL, content TEXT NOT NULL, created_at TEXT NOT NULL);" +
		"CREATE TABLE state (key TEXT PRIMARY KEY, value TEXT NOT NULL);" +
		"CREATE TABLE jobs (id INTEGER PRIMARY KEY AUTOINCREMENT, update_id INTEGER NOT NULL UNIQUE, chat_id INTEGER NOT NULL, message_id INTEGER NOT NULL, text TEXT NOT NULL, answer TEXT NOT NULL DEFAULT '', files TEXT NOT NULL DEFAULT '[]', usage TEXT NOT NULL DEFAULT 'null', progress_message_id INTEGER NOT NULL DEFAULT 0, delivered INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL, error TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL);"
	if _, err := db.Exec(legacySchema); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	migrated, err := Open(legacyRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	job, inserted, err := migrated.Enqueue(context.Background(), 8, 42, 9, "after migration")
	if err != nil || !inserted || job.Text != "after migration" {
		t.Fatalf("enqueue after legacy migration = %#v, %v, %v", job, inserted, err)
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

func TestSteerReservationsReturnToQueueOnlyWhenRefused(t *testing.T) {
	db, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	accepted, _, err := db.Enqueue(ctx, 301, 10, 1, "accepted")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := db.BeginSteer(ctx, accepted.ID); err != nil || !ok {
		t.Fatalf("BeginSteer accepted = %v, %v", ok, err)
	}
	if err := db.ResolveSteer(ctx, accepted.ID, "steered"); err != nil {
		t.Fatal(err)
	}
	queued, _, err := db.Enqueue(ctx, 302, 10, 2, "refused")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := db.BeginSteer(ctx, queued.ID); err != nil || !ok {
		t.Fatalf("BeginSteer refused = %v, %v", ok, err)
	}
	if err := db.ResolveSteer(ctx, queued.ID, "refused"); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.StartJob(ctx, accepted.ID); err != nil || ok {
		t.Fatalf("accepted steer became runnable: %v, %v", ok, err)
	}
	if ok, err := db.StartJob(ctx, queued.ID); err != nil || !ok {
		t.Fatalf("refused steer did not return to queue: %v, %v", ok, err)
	}
	uncertain, _, err := db.Enqueue(ctx, 303, 10, 3, "uncertain")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := db.BeginSteer(ctx, uncertain.ID); err != nil || !ok {
		t.Fatalf("BeginSteer uncertain = %v, %v", ok, err)
	}
	if err := db.ResolveSteer(ctx, uncertain.ID, "indeterminate"); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.StartJob(ctx, uncertain.ID); err != nil || ok {
		t.Fatalf("uncertain steer was replayed: %v, %v", ok, err)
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
	recovered, interrupted, err := s.RecoverInterrupted(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(recovered) != 0 || len(interrupted) != 1 || interrupted[0].ID != running.ID || interrupted[0].ProgressMessageID != 91 {
		t.Fatalf("unexpected interrupted jobs: recovered=%+v skipped=%+v", recovered, interrupted)
	}
	remaining, err := s.QueuedJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 1 || remaining[0].ID != queued.ID {
		t.Fatalf("queued job was not retained: %+v", remaining)
	}
}

func TestRecoverInterruptedJobsRequireCheckpointAndRespectAttemptLimit(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	resumable, _, err := s.Enqueue(ctx, 101, 10, 1, "resume me")
	if err != nil {
		t.Fatal(err)
	}
	if started, err := s.StartJobWithRecovery(ctx, resumable.ID, "codebuddy", "deepseek-v4.1-flash", "", json.RawMessage(`"session-1"`)); err != nil || !started {
		t.Fatalf("start resumable job = %v, %v", started, err)
	}
	if err := s.SetProgressMessage(ctx, resumable.ID, 44); err != nil {
		t.Fatal(err)
	}
	withoutCursor, _, err := s.Enqueue(ctx, 102, 10, 2, "do not replay blindly")
	if err != nil {
		t.Fatal(err)
	}
	if started, err := s.StartJobWithRecovery(ctx, withoutCursor.ID, "codex", "", "", nil); err != nil || !started {
		t.Fatalf("start no-cursor job = %v, %v", started, err)
	}
	limited, _, err := s.Enqueue(ctx, 103, 10, 3, "stop retrying")
	if err != nil {
		t.Fatal(err)
	}
	if started, err := s.StartJobWithRecovery(ctx, limited.ID, "pi", "", "", json.RawMessage(`"sessions/pi.jsonl"`)); err != nil || !started {
		t.Fatalf("start limited job = %v, %v", started, err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE jobs SET recovery_count=? WHERE id=?", MaxAutomaticRecoveries, limited.ID); err != nil {
		t.Fatal(err)
	}

	recovered, skipped, err := s.RecoverInterrupted(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(recovered) != 1 || recovered[0].ID != resumable.ID || recovered[0].RecoveryCount != 1 || recovered[0].ProgressMessageID != 44 || recovered[0].RecoveryProvider != "codebuddy" {
		t.Fatalf("recovered jobs = %+v", recovered)
	}
	if len(skipped) != 2 {
		t.Fatalf("skipped jobs = %+v", skipped)
	}
	queued, err := s.QueuedJobs(ctx)
	if err != nil || len(queued) != 1 || queued[0].ID != resumable.ID || string(queued[0].RecoveryCursor) != `"session-1"` {
		t.Fatalf("recovery queue = %+v, %v", queued, err)
	}
	if started, err := s.StartJob(ctx, resumable.ID); err != nil || !started {
		t.Fatalf("recovered job was not runnable from queue: %v, %v", started, err)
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
	if err := s.MarkRichReplyDelivered(ctx, job.ID, 1, true); err != nil {
		t.Fatal(err)
	}
	if err := s.AdvanceDeliveryFiles(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	undelivered, err = s.UndeliveredJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(undelivered) != 1 || undelivered[0].DeliveryRichParts != 1 || !undelivered[0].DeliveryRichDocumentsSent || undelivered[0].DeliveryFilesSent != 1 {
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

func TestUndeliveredRepliesRespectPersistentRetrySchedule(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	job, _, err := s.Enqueue(ctx, 711, 42, 7, "send the result")
	if err != nil {
		t.Fatal(err)
	}
	if started, err := s.StartJob(ctx, job.ID); err != nil || !started {
		t.Fatalf("start job = %v, %v", started, err)
	}
	if err := s.CompleteJob(ctx, job.ID, "finished", nil, nil, "completed", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDeliveryFailure(ctx, job.ID, 2*time.Second, "Telegram retry_after 2"); err != nil {
		t.Fatal(err)
	}
	all, err := s.UndeliveredJobs(ctx)
	if err != nil || len(all) != 1 || all[0].DeliveryAttempts != 1 || all[0].DeliveryRetryAt == "" || all[0].DeliveryError != "Telegram retry_after 2" {
		t.Fatalf("persisted outbox retry = %+v, %v", all, err)
	}
	due, err := s.DueUndeliveredJobs(ctx, time.Now())
	if err != nil || len(due) != 0 {
		t.Fatalf("delivery became due before retry_after: %+v, %v", due, err)
	}
	due, err = s.DueUndeliveredJobs(ctx, time.Now().Add(4*time.Second))
	if err != nil || len(due) != 1 || due[0].ID != job.ID {
		t.Fatalf("delivery did not become due after retry_after: %+v, %v", due, err)
	}
	if err := s.MarkDelivered(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	if due, err := s.DueUndeliveredJobs(ctx, time.Now().Add(time.Hour)); err != nil || len(due) != 0 {
		t.Fatalf("delivered reply remained due: %+v, %v", due, err)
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

func TestContextBeforeUpdateDefaultsLimitAndRecoversCorruptSummaryState(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	for update := int64(1); update <= 22; update++ {
		if _, _, err := s.Enqueue(ctx, update, 10, int(update), strings.Repeat("x", 300)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec("INSERT INTO state(key,value) VALUES('conversation_summary','not-json'),('conversation_summary_through','not-json')"); err != nil {
		t.Fatal(err)
	}
	summary, recent, err := s.ContextBeforeUpdate(ctx, 22, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) != 20 || recent[0].Content != strings.Repeat("x", 300) {
		t.Fatalf("default recent context = %d messages, first length %d", len(recent), len(recent[0].Content))
	}
	if !strings.Contains(summary, "user: "+strings.Repeat("x", 240)) {
		t.Fatalf("corrupt summary was not rebuilt from bounded transcript: %q", summary)
	}
	if _, _, err := s.ContextBeforeUpdate(ctx, 999, 20); err == nil {
		t.Fatal("built context for an update that was never enqueued")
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

func TestSwitchAntigravityAccountClearsTargetCursorAndPreservesOtherAccounts(t *testing.T) {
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
	if err != nil || found {
		t.Fatalf("selected account cursor should be cleared on switch: %q, %v, %v", cursor, found, err)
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

func TestClearConversationReturnsBeginTransactionCancellation(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.ClearConversation(ctx); err == nil {
		t.Fatal("cleared a conversation with cancelled context")
	}
}

func TestDeliveryProgressAndStateDeletionCoverAllOutboxFields(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	job, _, err := s.Enqueue(ctx, 101, 20, 4, "work")
	if err != nil {
		t.Fatal(err)
	}
	started, err := s.StartJob(ctx, job.ID)
	if err != nil || !started {
		t.Fatalf("first StartJob = %v, %v", started, err)
	}
	started, err = s.StartJob(ctx, job.ID)
	if err != nil || started {
		t.Fatalf("second StartJob = %v, %v", started, err)
	}
	if err := s.SetProgressMessage(ctx, job.ID, 55); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteJob(ctx, job.ID, "failed answer", []string{"a", "b"}, nil, "failed", "provider failed", "provider_cursor_codex", nil); err != nil {
		t.Fatal(err)
	}
	jobs, err := s.UndeliveredJobs(ctx)
	if err != nil || len(jobs) != 1 || jobs[0].Status != "failed" || jobs[0].ProgressMessageID != 55 {
		t.Fatalf("failed outbox = %#v, %v", jobs, err)
	}
	if err := s.MarkRichReplyDelivered(ctx, job.ID, 1, false); err != nil {
		t.Fatal(err)
	}
	jobs, err = s.UndeliveredJobs(ctx)
	if err != nil || len(jobs) != 1 || jobs[0].DeliveryRichParts != 1 || jobs[0].DeliveryRichDocumentsSent {
		t.Fatalf("partial rich reply = %+v, %v", jobs, err)
	}
	if err := s.MarkRichReplyDelivered(ctx, job.ID, 2, true); err != nil {
		t.Fatal(err)
	}
	if err := s.AdvanceDeliveryFiles(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkDelivered(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	if jobs, err := s.UndeliveredJobs(ctx); err != nil || len(jobs) != 0 {
		t.Fatalf("delivered jobs = %#v, %v", jobs, err)
	}
	if err := s.SetState(ctx, "provider_cursor_codex", "cursor"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(ctx, "provider_cursor_pi", "pi"); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearProviderSessions(ctx); err != nil {
		t.Fatal(err)
	}
	var cursor string
	if found, err := s.GetState(ctx, "provider_cursor_codex", &cursor); err != nil || found {
		t.Fatalf("Codex cursor remains: %q, %v, %v", cursor, found, err)
	}
	if err := s.SetState(ctx, "temporary", "value"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteState(ctx, "temporary"); err != nil {
		t.Fatal(err)
	}
	if found, err := s.GetState(ctx, "temporary", &cursor); err != nil || found {
		t.Fatalf("deleted state remains: %q, %v, %v", cursor, found, err)
	}
}

func TestCompleteJobRejectsInvalidUsageAndStoresCursorOnlyOnCompletion(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	job, _, err := s.Enqueue(ctx, 202, 20, 5, "work")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteJob(ctx, job.ID, "answer", nil, []byte("{"), "completed", "", "cursor", []byte("\"session\"")); err == nil {
		t.Fatal("accepted invalid usage JSON")
	}
	if err := s.CompleteJob(ctx, job.ID, "", nil, nil, "cancelled", "cancelled", "cursor", []byte("\"should-not-save\"")); err != nil {
		t.Fatal(err)
	}
	var cursor string
	if found, err := s.GetState(ctx, "cursor", &cursor); err != nil || found {
		t.Fatalf("cursor stored for cancelled job: %q, %v, %v", cursor, found, err)
	}
}

func TestGetStateReportsMalformedStoredJSON(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.Exec("INSERT INTO state(key,value) VALUES('broken','not-json')"); err != nil {
		t.Fatal(err)
	}
	var value string
	if found, err := s.GetState(context.Background(), "broken", &value); err == nil || found {
		t.Fatalf("malformed state = found %v, error %v", found, err)
	}
}

func TestClearConversationRemovesSummaryThroughMarker(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if err := s.SetState(ctx, "conversation_summary", "old"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetState(ctx, "conversation_summary_through", int64(42)); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearConversation(ctx); err != nil {
		t.Fatal(err)
	}
	var through int64
	if found, err := s.GetState(ctx, "conversation_summary_through", &through); err != nil || found {
		t.Fatalf("conversation_summary_through remained after clear: %d, found=%v, err=%v", through, found, err)
	}
}

func TestCompleteJobDoesNotPolluteMessagesOnFailure(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	job, _, err := s.Enqueue(ctx, 301, 10, 1, "run task")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartJobWithRecovery(ctx, job.ID, "codex", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteJob(ctx, job.ID, "Error: boom", nil, nil, "failed", "boom", "", nil); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.RecentMessages(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Role != "user" {
		t.Fatalf("failure message polluted transcript: %+v", msgs)
	}
}

func TestUsageSummaryAndCancelQueuedJob(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	j1, _, err := s.Enqueue(ctx, 401, 10, 1, "one")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.StartJobWithRecovery(ctx, j1.ID, "codex", "m1", "", nil)
	_ = s.CompleteJob(ctx, j1.ID, "ok", nil, json.RawMessage(`{"InputTokens":100,"OutputTokens":25,"Cost":0.15,"Currency":"USD"}`), "completed", "", "", nil)

	j2, _, err := s.Enqueue(ctx, 402, 10, 2, "two")
	if err != nil {
		t.Fatal(err)
	}
	report, err := s.UsageSummary(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if report.Total.Turns != 1 || report.Total.InputTokens != 100 || report.Total.OutputTokens != 25 || len(report.ByProvider) != 1 || report.ByProvider[0].Provider != "codex" {
		t.Fatalf("usage report = %+v", report)
	}
	ok, err := s.CancelQueuedJob(ctx, j2.ID)
	if err != nil || !ok {
		t.Fatalf("CancelQueuedJob = %v, %v", ok, err)
	}
	metrics, err := s.Metrics(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if metrics.QueuedCount != 0 || metrics.UndeliveredCount != 1 {
		t.Fatalf("metrics = %+v", metrics)
	}
}

func TestScheduledTaskTriggerIdempotencyAndOverlap(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	now := time.Now().UTC()
	task := ScheduledTask{
		ID: "task-1", Name: "Daily check", Kind: "agent_turn", Payload: "check status",
		ScheduleKind: "calendar", ScheduleSpec: "daily 09:00", Timezone: "UTC",
		NextRunAt: now.Format(time.RFC3339Nano), Enabled: true, MisfirePolicy: "run_once", OverlapPolicy: "skip",
	}
	if err := s.CreateScheduledTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	nextStr := now.Add(24 * time.Hour).Format(time.RFC3339Nano)
	run, job, skipped, err := s.TriggerDueScheduledTask(ctx, task.ID, "2026-12-28T09:00@UTC", now, 42, nextStr, false, "", "run-1")
	if err != nil || skipped || job == nil || run.JobID != job.ID {
		t.Fatalf("first trigger = run:%+v job:%+v skipped:%v err:%v", run, job, skipped, err)
	}
	// Triggering with same occurrence key should skip/no-op.
	_, _, skipped, err = s.TriggerDueScheduledTask(ctx, task.ID, "2026-12-28T09:00@UTC", now, 42, nextStr, false, "", "run-dup")
	if err != nil || !skipped {
		t.Fatalf("duplicate occurrence should be skipped: skipped=%v err=%v", skipped, err)
	}
	// Triggering a second occurrence while run-1 is still queued should skip due to overlap policy.
	_, _, skipped, err = s.TriggerDueScheduledTask(ctx, task.ID, "2026-12-29T09:00@UTC", now.Add(24*time.Hour), 42, nextStr, false, "", "run-2")
	if err != nil || !skipped {
		t.Fatalf("overlapping occurrence should be skipped: skipped=%v err=%v", skipped, err)
	}
	// Scheduled job context should work without Telegram update_id.
	if _, _, err := s.ContextForJob(ctx, *job, 10); err != nil {
		t.Fatalf("ContextForJob for scheduled job failed: %v", err)
	}
}

func TestDailyUsageReturnsFilledAscendingSeries(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	j, _, err := s.Enqueue(ctx, 601, 10, 1, "work")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.StartJobWithRecovery(ctx, j.ID, "codex", "m1", "", nil)
	_ = s.CompleteJob(ctx, j.ID, "ok", nil, json.RawMessage(`{"InputTokens":50,"OutputTokens":20,"Cost":0.1}`), "completed", "", "", nil)

	days, err := s.DailyUsage(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 7 {
		t.Fatalf("expected 7 daily buckets, got %d", len(days))
	}
	last := days[len(days)-1]
	if last.Turns != 1 || last.InputTokens != 50 || last.OutputTokens != 20 {
		t.Fatalf("today bucket = %+v", last)
	}
	if days[0].Date >= last.Date {
		t.Fatalf("buckets not ascending: first=%s last=%s", days[0].Date, last.Date)
	}
}

func TestMigrateV2ToV3PreservesDataAndAddsFTS(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "conversation.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	v2 := `
		CREATE TABLE messages (id INTEGER PRIMARY KEY AUTOINCREMENT, role TEXT NOT NULL, content TEXT NOT NULL, created_at TEXT NOT NULL, update_id INTEGER UNIQUE);
		CREATE INDEX messages_created_at ON messages(created_at);
		CREATE TABLE state (key TEXT PRIMARY KEY, value TEXT NOT NULL);
		CREATE TABLE jobs (
			id INTEGER PRIMARY KEY AUTOINCREMENT, update_id INTEGER UNIQUE, chat_id INTEGER NOT NULL, message_id INTEGER NOT NULL, text TEXT NOT NULL,
			kind TEXT NOT NULL DEFAULT 'provider_turn' CHECK(kind IN ('provider_turn','reminder_delivery')),
			source TEXT NOT NULL DEFAULT 'telegram' CHECK(source IN ('telegram','schedule')),
			source_key TEXT NOT NULL UNIQUE, schedule_run_id INTEGER NOT NULL DEFAULT 0, answer TEXT NOT NULL DEFAULT '', files TEXT NOT NULL DEFAULT '[]',
			usage TEXT NOT NULL DEFAULT 'null', progress_message_id INTEGER NOT NULL DEFAULT 0, delivered INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL CHECK(status IN ('queued','steering','steered','running','completed','failed','cancelled','interrupted')),
			error TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
			delivery_text_parts INTEGER NOT NULL DEFAULT 0, delivery_rich_parts INTEGER NOT NULL DEFAULT 0,
			delivery_rich_documents_sent INTEGER NOT NULL DEFAULT 0, delivery_files_sent INTEGER NOT NULL DEFAULT 0,
			steer_confirmed INTEGER NOT NULL DEFAULT 0, recovery_provider TEXT NOT NULL DEFAULT '', recovery_model TEXT NOT NULL DEFAULT '',
			recovery_account_id TEXT NOT NULL DEFAULT '', recovery_cursor TEXT NOT NULL DEFAULT '', recovery_count INTEGER NOT NULL DEFAULT 0,
			delivery_attempts INTEGER NOT NULL DEFAULT 0, delivery_retry_at TEXT NOT NULL DEFAULT '', delivery_error TEXT NOT NULL DEFAULT ''
		);
		CREATE TABLE scheduled_tasks (
			id TEXT PRIMARY KEY, name TEXT NOT NULL, kind TEXT NOT NULL, payload TEXT NOT NULL, schedule_kind TEXT NOT NULL,
			schedule_spec TEXT NOT NULL, timezone TEXT NOT NULL, next_run_at TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 1,
			misfire_policy TEXT NOT NULL DEFAULT 'run_once', overlap_policy TEXT NOT NULL DEFAULT 'skip',
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL
		);
		CREATE TABLE scheduled_runs (
			id TEXT PRIMARY KEY, task_id TEXT NOT NULL, occurrence_key TEXT NOT NULL, scheduled_at TEXT NOT NULL,
			task_name TEXT NOT NULL, kind TEXT NOT NULL, payload TEXT NOT NULL,
			status TEXT NOT NULL CHECK(status IN ('queued','running','completed','failed','cancelled','skipped','interrupted')),
			job_id INTEGER NOT NULL DEFAULT 0, started_at TEXT NOT NULL DEFAULT '', finished_at TEXT NOT NULL DEFAULT '',
			error TEXT NOT NULL DEFAULT '', delivery_status TEXT NOT NULL DEFAULT 'pending',
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL, UNIQUE(task_id, occurrence_key)
		);
		INSERT INTO messages(role, content, created_at, update_id) VALUES ('user', 'deploy production server', '2026-12-28T00:00:00Z', 1);
		INSERT INTO jobs(update_id, chat_id, message_id, text, source_key, status, created_at, updated_at) VALUES (1, 42, 1, 'deploy production server', 'telegram:1', 'completed', '2026-12-28T00:00:00Z', '2026-12-28T00:00:00Z');
		INSERT INTO scheduled_tasks(id, name, kind, payload, schedule_kind, schedule_spec, timezone, next_run_at, enabled, created_at, updated_at) VALUES ('t1', 'Check', 'agent_turn', 'ping', 'interval', '1h', 'UTC', '2026-12-29T00:00:00Z', 1, '2026-12-28T00:00:00Z', '2026-12-28T00:00:00Z');
		PRAGMA user_version = 2;
	`
	if _, err := db.Exec(v2); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	_ = db.Close()

	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	hits, err := s.SearchMessages(ctx, "production", 10)
	if err != nil || len(hits) != 1 || !strings.Contains(hits[0].Content, "production") {
		t.Fatalf("expected migrated FTS hit, got %+v, err=%v", hits, err)
	}
	task, found, err := s.GetScheduledTask(ctx, "t1")
	if err != nil || !found || !task.IsolatedSession || task.CatchUpMaxMinutes != 720 {
		t.Fatalf("migrated task defaults wrong: %+v found=%v err=%v", task, found, err)
	}
}

func TestSearchMessagesSupportsEnglishCJKAndShortFallback(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	_ = s.AddMessage(ctx, "user", "部署东京服务器并配置隧道")
	_ = s.AddMessage(ctx, "assistant", "Completed Kubernetes deployment check")

	for _, tc := range []struct {
		query string
		want  int
	}{
		{"东京服务器", 1},
		{"东京", 1},
		{"Kubernetes", 1},
		{"missingword", 0},
	} {
		hits, err := s.SearchMessages(ctx, tc.query, 10)
		if err != nil || len(hits) != tc.want {
			t.Fatalf("SearchMessages(%q) = %d hits (%v), want %d", tc.query, len(hits), err, tc.want)
		}
	}
	if err := s.ClearConversation(ctx); err != nil {
		t.Fatal(err)
	}
	if hits, err := s.SearchMessages(ctx, "Kubernetes", 10); err != nil || len(hits) != 0 {
		t.Fatalf("expected cleared FTS results, got %+v, err=%v", hits, err)
	}
}

func TestProfileRevisionsCapAt30AndSkipDuplicates(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	id1, err := s.SaveProfileRevision(ctx, "soul", "v0", "owner")
	if err != nil {
		t.Fatal(err)
	}
	idDup, err := s.SaveProfileRevision(ctx, "soul", "v0", "owner")
	if err != nil || idDup != id1 {
		t.Fatalf("duplicate revision created new id: %d vs %d, err=%v", idDup, id1, err)
	}
	for i := 1; i <= 35; i++ {
		if _, err := s.SaveProfileRevision(ctx, "soul", "v"+string(rune('a'+(i%26)))+time.Now().String(), "owner"); err != nil {
			t.Fatal(err)
		}
	}
	revs, err := s.ListProfileRevisions(ctx, "soul", 50)
	if err != nil || len(revs) != 30 {
		t.Fatalf("expected 30 retained revisions, got %d, err=%v", len(revs), err)
	}
}

func TestScheduledTaskBackoffIsolatedRunNowAndWebhooks(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	task := ScheduledTask{
		ID: "iso-1", Name: "Hourly Audit", Kind: "agent_turn", Payload: "audit",
		ScheduleKind: "interval", ScheduleSpec: "1h", Timezone: "UTC",
		NextRunAt: now.Add(time.Hour).Format(time.RFC3339Nano), Enabled: true,
		IsolatedSession: true, SilentIfEmpty: true, Model: "cheap-model",
	}
	if err := s.CreateScheduledTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		n, until, alert, err := s.RecordScheduledTaskOutcome(ctx, task.ID, false, "", now)
		if err != nil {
			t.Fatal(err)
		}
		if i < 3 && (n != i || until != "" || alert) {
			t.Fatalf("failure %d: n=%d until=%q alert=%v", i, n, until, alert)
		}
		if i == 3 && (n != 3 || until == "" || !alert) {
			t.Fatalf("failure 3 should trigger 1h backoff & alert: n=%d until=%q alert=%v", n, until, alert)
		}
	}
	n, until, alert, err := s.RecordScheduledTaskOutcome(ctx, task.ID, false, "", now)
	if err != nil || n != 4 || alert || !strings.Contains(until, "16:00:00") {
		t.Fatalf("failure 4 should trigger 4h backoff without re-alert: n=%d until=%q alert=%v err=%v", n, until, alert, err)
	}
	// Run now resets backoff and creates an isolated job without altering next_run_at.
	run, job, err := s.TriggerScheduledTaskNow(ctx, task.ID, 42, "run-now-1", "")
	if err != nil || !job.Isolated || job.ModelOverride != "cheap-model" || !job.SilentIfEmpty || run.JobID != job.ID {
		t.Fatalf("TriggerScheduledTaskNow = run:%+v job:%+v err:%v", run, job, err)
	}
	_, _ = s.StartJobWithRecovery(ctx, job.ID, "codex", "cheap-model", "", nil)
	if err := s.CompleteJob(ctx, job.ID, "isolated answer", nil, json.RawMessage(`{"InputTokens":10,"OutputTokens":5,"Cost":0.5}`), "completed", "", "provider_cursor_codex", json.RawMessage(`"iso-cursor"`)); err != nil {
		t.Fatal(err)
	}
	msgs, _ := s.RecentMessages(ctx, 10)
	if len(msgs) != 0 {
		t.Fatalf("isolated job polluted main messages: %+v", msgs)
	}
	var cursor string
	if found, _ := s.GetState(ctx, "provider_cursor_codex", &cursor); found {
		t.Fatalf("isolated job overwrote main cursor: %q", cursor)
	}
	day, month, err := s.UsageDayAndMonth(ctx, time.Now().UTC())
	if err != nil || day.Turns != 1 || month.Cost < 0.49 {
		t.Fatalf("UsageDayAndMonth = day:%+v month:%+v err:%v", day, month, err)
	}

	hook := Webhook{ID: "wh-1", Name: "CI Hook", Secret: "sec-1", PromptTemplate: "Check {{event}}", Model: "mini", Enabled: true}
	if err := s.CreateWebhook(ctx, hook); err != nil {
		t.Fatal(err)
	}
	whJob, err := s.EnqueueWebhookJob(ctx, hook, 42, "webhook:1", "Check push")
	if err != nil || whJob.Source != "webhook" || !whJob.Isolated || whJob.ModelOverride != "mini" {
		t.Fatalf("EnqueueWebhookJob = %+v, %v", whJob, err)
	}
	gotHook, found, err := s.GetWebhook(ctx, "wh-1")
	if err != nil || !found || gotHook.TriggerCount != 1 {
		t.Fatalf("webhook trigger count = %+v found=%v err=%v", gotHook, found, err)
	}
	if ok, err := s.DeleteWebhook(ctx, "wh-1"); err != nil || !ok {
		t.Fatalf("DeleteWebhook = %v %v", ok, err)
	}
}

func TestGetJobAndEnqueueRetryJob(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	imgs := []ImageAttachment{{Path: "/tmp/a.jpg", MimeType: "image/jpeg"}}
	orig, inserted, err := s.EnqueueWithImages(ctx, 100, 42, 7, "hello world", imgs)
	if err != nil || !inserted {
		t.Fatalf("enqueue = %+v %v %v", orig, inserted, err)
	}
	got, found, err := s.GetJob(ctx, orig.ID)
	if err != nil || !found || got.Text != "hello world" || len(got.Images) != 1 {
		t.Fatalf("GetJob = %+v found=%v err=%v", got, found, err)
	}
	retry, err := s.EnqueueRetryJob(ctx, orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	if retry.ID == orig.ID || retry.Text != orig.Text || len(retry.Images) != 1 || retry.Status != "queued" {
		t.Fatalf("EnqueueRetryJob = %+v", retry)
	}
	msgs, err := s.RecentMessages(ctx, 10)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("retry should not duplicate user message, got %+v err=%v", msgs, err)
	}
}
