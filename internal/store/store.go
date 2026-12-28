package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Message struct {
	Role      string
	Content   string
	CreatedAt time.Time
	UpdateID  sql.NullInt64
}

type Job struct {
	ID                        int64
	UpdateID                  int64
	ChatID                    int64
	MessageID                 int
	Text                      string
	Status                    string
	Answer                    string
	ProgressMessageID         int
	Delivered                 bool
	DeliveryTextParts         int // Legacy count of 4,000 UTF-16 unit chunks.
	DeliveryRichParts         int
	DeliveryRichDocumentsSent bool
	DeliveryFilesSent         int
	DeliveryAttempts          int
	DeliveryRetryAt           string
	DeliveryError             string
	SteerConfirmed            bool
	RecoveryProvider          string
	RecoveryModel             string
	RecoveryAccountID         string
	RecoveryCursor            json.RawMessage
	RecoveryCount             int
	Files                     []string
	Usage                     json.RawMessage
}
type Store struct{ db *sql.DB }

func Open(root string) (*Store, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, "conversation.sqlite"))
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate() error {
	query := "PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; PRAGMA busy_timeout=5000;" +
		"CREATE TABLE IF NOT EXISTS messages (id INTEGER PRIMARY KEY AUTOINCREMENT, role TEXT NOT NULL, content TEXT NOT NULL, created_at TEXT NOT NULL, update_id INTEGER UNIQUE);" +
		"CREATE INDEX IF NOT EXISTS messages_created_at ON messages(created_at);" +
		"CREATE TABLE IF NOT EXISTS state (key TEXT PRIMARY KEY, value TEXT NOT NULL);" +
		"CREATE TABLE IF NOT EXISTS jobs (id INTEGER PRIMARY KEY AUTOINCREMENT, update_id INTEGER NOT NULL UNIQUE, chat_id INTEGER NOT NULL, message_id INTEGER NOT NULL, text TEXT NOT NULL, answer TEXT NOT NULL DEFAULT '', files TEXT NOT NULL DEFAULT '[]', usage TEXT NOT NULL DEFAULT 'null', progress_message_id INTEGER NOT NULL DEFAULT 0, delivered INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL CHECK(status IN ('queued','steering','steered','running','completed','failed','cancelled','interrupted')), error TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL);" +
		"CREATE INDEX IF NOT EXISTS jobs_status_id ON jobs(status, id);"
	if _, err := s.db.Exec(query); err != nil {
		return fmt.Errorf("migrate sqlite: %w", err)
	}
	columns, err := s.db.Query("PRAGMA table_info(messages)")
	if err != nil {
		return fmt.Errorf("inspect message schema: %w", err)
	}
	hasUpdateID := false
	for columns.Next() {
		var cid, notnull, pk int
		var name, kind string
		var defaultValue any
		if err := columns.Scan(&cid, &name, &kind, &notnull, &defaultValue, &pk); err != nil {
			columns.Close()
			return err
		}
		if name == "update_id" {
			hasUpdateID = true
		}
	}
	if err := columns.Close(); err != nil {
		return err
	}
	if !hasUpdateID {
		if _, err := s.db.Exec("ALTER TABLE messages ADD COLUMN update_id INTEGER"); err != nil {
			return fmt.Errorf("add message update id: %w", err)
		}
	}
	if _, err := s.db.Exec("CREATE UNIQUE INDEX IF NOT EXISTS messages_update_id ON messages(update_id)"); err != nil {
		return fmt.Errorf("index update ids: %w", err)
	}
	for _, column := range []struct{ name, definition string }{
		{"created_at", "TEXT NOT NULL DEFAULT ''"},
		{"updated_at", "TEXT NOT NULL DEFAULT ''"},
		{"files", "TEXT NOT NULL DEFAULT '[]'"},
		{"usage", "TEXT NOT NULL DEFAULT 'null'"},
		{"progress_message_id", "INTEGER NOT NULL DEFAULT 0"},
		{"delivered", "INTEGER NOT NULL DEFAULT 0"},
		{"error", "TEXT NOT NULL DEFAULT ''"},
		{"answer", "TEXT NOT NULL DEFAULT ''"},
		{"delivery_text_parts", "INTEGER NOT NULL DEFAULT 0"},
		{"delivery_rich_parts", "INTEGER NOT NULL DEFAULT 0"},
		{"delivery_rich_documents_sent", "INTEGER NOT NULL DEFAULT 0"},
		{"delivery_files_sent", "INTEGER NOT NULL DEFAULT 0"},
		{"steer_confirmed", "INTEGER NOT NULL DEFAULT 0"},
		{"recovery_provider", "TEXT NOT NULL DEFAULT ''"},
		{"recovery_model", "TEXT NOT NULL DEFAULT ''"},
		{"recovery_account_id", "TEXT NOT NULL DEFAULT ''"},
		{"recovery_cursor", "TEXT NOT NULL DEFAULT ''"},
		{"recovery_count", "INTEGER NOT NULL DEFAULT 0"},
		{"delivery_attempts", "INTEGER NOT NULL DEFAULT 0"},
		{"delivery_retry_at", "TEXT NOT NULL DEFAULT ''"},
		{"delivery_error", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := s.ensureColumn("jobs", column.name, column.definition); err != nil {
			return err
		}
	}
	return s.migrateSteerStatuses()
}

func (s *Store) migrateSteerStatuses() error {
	var schema string
	if err := s.db.QueryRow("SELECT sql FROM sqlite_master WHERE type='table' AND name='jobs'").Scan(&schema); err != nil {
		return fmt.Errorf("inspect job status constraint: %w", err)
	}
	if strings.Contains(schema, "'steering'") && strings.Contains(schema, "'steered'") {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	const columns = "id,update_id,chat_id,message_id,text,answer,files,usage,progress_message_id,delivered,status,error,created_at,updated_at,delivery_text_parts,delivery_rich_parts,delivery_rich_documents_sent,delivery_files_sent,steer_confirmed,recovery_provider,recovery_model,recovery_account_id,recovery_cursor,recovery_count,delivery_attempts,delivery_retry_at,delivery_error"
	if _, err := tx.Exec("CREATE TABLE jobs_steer_migration (id INTEGER PRIMARY KEY AUTOINCREMENT, update_id INTEGER NOT NULL UNIQUE, chat_id INTEGER NOT NULL, message_id INTEGER NOT NULL, text TEXT NOT NULL, answer TEXT NOT NULL DEFAULT '', files TEXT NOT NULL DEFAULT '[]', usage TEXT NOT NULL DEFAULT 'null', progress_message_id INTEGER NOT NULL DEFAULT 0, delivered INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL CHECK(status IN ('queued','steering','steered','running','completed','failed','cancelled','interrupted')), error TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL, delivery_text_parts INTEGER NOT NULL DEFAULT 0, delivery_rich_parts INTEGER NOT NULL DEFAULT 0, delivery_rich_documents_sent INTEGER NOT NULL DEFAULT 0, delivery_files_sent INTEGER NOT NULL DEFAULT 0, steer_confirmed INTEGER NOT NULL DEFAULT 0, recovery_provider TEXT NOT NULL DEFAULT '', recovery_model TEXT NOT NULL DEFAULT '', recovery_account_id TEXT NOT NULL DEFAULT '', recovery_cursor TEXT NOT NULL DEFAULT '', recovery_count INTEGER NOT NULL DEFAULT 0, delivery_attempts INTEGER NOT NULL DEFAULT 0, delivery_retry_at TEXT NOT NULL DEFAULT '', delivery_error TEXT NOT NULL DEFAULT '')"); err != nil {
		return fmt.Errorf("create migrated jobs table: %w", err)
	}
	if _, err := tx.Exec("INSERT INTO jobs_steer_migration (" + columns + ") SELECT " + columns + " FROM jobs"); err != nil {
		return fmt.Errorf("copy jobs during steer migration: %w", err)
	}
	if _, err := tx.Exec("DROP TABLE jobs"); err != nil {
		return fmt.Errorf("replace old jobs table: %w", err)
	}
	if _, err := tx.Exec("ALTER TABLE jobs_steer_migration RENAME TO jobs"); err != nil {
		return fmt.Errorf("finish jobs steer migration: %w", err)
	}
	if _, err := tx.Exec("CREATE INDEX IF NOT EXISTS jobs_status_id ON jobs(status, id)"); err != nil {
		return fmt.Errorf("recreate job status index: %w", err)
	}
	return tx.Commit()
}

func (s *Store) ensureColumn(table, name, definition string) error {
	rows, err := s.db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return err
	}
	exists := false
	for rows.Next() {
		var cid, notnull, pk int
		var column, kind string
		var defaultValue any
		if err := rows.Scan(&cid, &column, &kind, &notnull, &defaultValue, &pk); err != nil {
			rows.Close()
			return err
		}
		if column == name {
			exists = true
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if !exists {
		if _, err := s.db.Exec("ALTER TABLE " + table + " ADD COLUMN " + name + " " + definition); err != nil {
			return fmt.Errorf("add %s.%s: %w", table, name, err)
		}
	}
	return nil
}

// Enqueue stores the user message and its job atomically. Telegram update_id is
// the idempotency key, so a retried update cannot create a second turn.
func (s *Store) Enqueue(ctx context.Context, updateID int64, chatID int64, messageID int, text string) (Job, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, false, err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, "INSERT INTO jobs(update_id,chat_id,message_id,text,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?) ON CONFLICT(update_id) DO NOTHING", updateID, chatID, messageID, text, "queued", now, now)
	if err != nil {
		return Job{}, false, fmt.Errorf("enqueue job: %w", err)
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return Job{}, false, err
	}
	if inserted == 0 {
		var job Job
		err := tx.QueryRowContext(ctx, "SELECT id,update_id,chat_id,message_id,text,status FROM jobs WHERE update_id=?", updateID).Scan(&job.ID, &job.UpdateID, &job.ChatID, &job.MessageID, &job.Text, &job.Status)
		return job, false, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO messages(role,content,created_at,update_id) VALUES(?,?,?,?)", "user", text, now, updateID); err != nil {
		return Job{}, false, fmt.Errorf("persist user message: %w", err)
	}
	var job Job
	err = tx.QueryRowContext(ctx, "SELECT id,update_id,chat_id,message_id,text,status FROM jobs WHERE update_id=?", updateID).Scan(&job.ID, &job.UpdateID, &job.ChatID, &job.MessageID, &job.Text, &job.Status)
	if err != nil {
		return Job{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Job{}, false, err
	}
	return job, true, nil
}

func (s *Store) QueuedJobs(ctx context.Context) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id,update_id,chat_id,message_id,text,status,answer,files,usage,progress_message_id,delivered,delivery_text_parts,delivery_rich_parts,delivery_rich_documents_sent,delivery_files_sent,recovery_provider,recovery_model,recovery_account_id,recovery_cursor,recovery_count FROM jobs WHERE status='queued' ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []Job
	for rows.Next() {
		var job Job
		var files string
		var usage string
		var cursor string
		if err := rows.Scan(&job.ID, &job.UpdateID, &job.ChatID, &job.MessageID, &job.Text, &job.Status, &job.Answer, &files, &usage, &job.ProgressMessageID, &job.Delivered, &job.DeliveryTextParts, &job.DeliveryRichParts, &job.DeliveryRichDocumentsSent, &job.DeliveryFilesSent, &job.RecoveryProvider, &job.RecoveryModel, &job.RecoveryAccountID, &cursor, &job.RecoveryCount); err != nil {
			return nil, err
		}
		job.Usage = json.RawMessage(usage)
		if cursor != "" {
			job.RecoveryCursor = json.RawMessage(cursor)
		}
		if err := json.Unmarshal([]byte(files), &job.Files); err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

func (s *Store) UndeliveredJobs(ctx context.Context) ([]Job, error) {
	return s.undeliveredJobs(ctx, "")
}

func (s *Store) DueUndeliveredJobs(ctx context.Context, now time.Time) ([]Job, error) {
	return s.undeliveredJobs(ctx, deliveryTimestamp(now))
}

func deliveryTimestamp(value time.Time) string {
	return value.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

func (s *Store) undeliveredJobs(ctx context.Context, dueAt string) ([]Job, error) {
	query := "SELECT id,update_id,chat_id,message_id,text,status,answer,files,usage,progress_message_id,delivered,delivery_text_parts,delivery_rich_parts,delivery_rich_documents_sent,delivery_files_sent,delivery_attempts,delivery_retry_at,delivery_error FROM jobs WHERE status IN ('completed','failed','cancelled') AND delivered=0 AND answer<>''"
	if dueAt != "" {
		query += " AND (delivery_retry_at='' OR delivery_retry_at<=?)"
	}
	query += " ORDER BY id"
	var rows *sql.Rows
	var err error
	if dueAt == "" {
		rows, err = s.db.QueryContext(ctx, query)
	} else {
		rows, err = s.db.QueryContext(ctx, query, dueAt)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []Job
	for rows.Next() {
		var job Job
		var files string
		var usage string
		if err := rows.Scan(&job.ID, &job.UpdateID, &job.ChatID, &job.MessageID, &job.Text, &job.Status, &job.Answer, &files, &usage, &job.ProgressMessageID, &job.Delivered, &job.DeliveryTextParts, &job.DeliveryRichParts, &job.DeliveryRichDocumentsSent, &job.DeliveryFilesSent, &job.DeliveryAttempts, &job.DeliveryRetryAt, &job.DeliveryError); err != nil {
			return nil, err
		}
		job.Usage = json.RawMessage(usage)
		if err := json.Unmarshal([]byte(files), &job.Files); err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

func (s *Store) MarkDelivered(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, "UPDATE jobs SET delivered=1,delivery_retry_at='',delivery_error='',updated_at=? WHERE id=?", time.Now().UTC().Format(time.RFC3339Nano), id)
	return err
}

func (s *Store) RecordDeliveryFailure(ctx context.Context, id int64, requestedDelay time.Duration, failure string) error {
	var attempts int
	if err := s.db.QueryRowContext(ctx, "SELECT delivery_attempts FROM jobs WHERE id=?", id).Scan(&attempts); err != nil {
		return err
	}
	delay := requestedDelay
	if delay <= 0 {
		shift := min(attempts, 6)
		delay = 5 * time.Second * time.Duration(1<<shift)
		if delay > 5*time.Minute {
			delay = 5 * time.Minute
		}
	} else {
		delay += time.Second
	}
	retryAt := deliveryTimestamp(time.Now().Add(delay))
	_, err := s.db.ExecContext(ctx, "UPDATE jobs SET delivery_attempts=delivery_attempts+1,delivery_retry_at=?,delivery_error=?,updated_at=? WHERE id=? AND delivered=0", retryAt, failure, time.Now().UTC().Format(time.RFC3339Nano), id)
	return err
}

func (s *Store) MarkRichReplyDelivered(ctx context.Context, id int64, parts int, documentsSent bool) error {
	_, err := s.db.ExecContext(ctx, "UPDATE jobs SET delivery_rich_parts=?,delivery_rich_documents_sent=?,updated_at=? WHERE id=?", parts, documentsSent, time.Now().UTC().Format(time.RFC3339Nano), id)
	return err
}

func (s *Store) AdvanceDeliveryFiles(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, "UPDATE jobs SET delivery_files_sent=delivery_files_sent+1,updated_at=? WHERE id=?", time.Now().UTC().Format(time.RFC3339Nano), id)
	return err
}

func (s *Store) MarkInterrupted(ctx context.Context) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id,update_id,chat_id,message_id,text,status,progress_message_id FROM jobs WHERE status='running' ORDER BY id")
	if err != nil {
		return nil, err
	}
	var jobs []Job
	for rows.Next() {
		var job Job
		if err := rows.Scan(&job.ID, &job.UpdateID, &job.ChatID, &job.MessageID, &job.Text, &job.Status, &job.ProgressMessageID); err != nil {
			rows.Close()
			return nil, err
		}
		jobs = append(jobs, job)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	_, err = s.db.ExecContext(ctx, "UPDATE jobs SET status='interrupted', error='process stopped during turn', updated_at=? WHERE status='running'", time.Now().UTC().Format(time.RFC3339Nano))
	if err == nil {
		_, err = s.db.ExecContext(ctx, "UPDATE jobs SET status='steered',error='steer delivery was uncertain after restart; not replayed to prevent duplicate execution',steer_confirmed=0,updated_at=? WHERE status='steering'", time.Now().UTC().Format(time.RFC3339Nano))
	}
	return jobs, err
}

func (s *Store) StartJob(ctx context.Context, id int64) (bool, error) {
	return s.StartJobWithRecovery(ctx, id, "", "", "", nil)
}

func (s *Store) StartJobWithRecovery(ctx context.Context, id int64, providerName, model, accountID string, cursor json.RawMessage) (bool, error) {
	result, err := s.db.ExecContext(ctx, "UPDATE jobs SET status='running',error='',recovery_provider=?,recovery_model=?,recovery_account_id=?,recovery_cursor=?,updated_at=? WHERE id=? AND status='queued'", providerName, model, accountID, string(cursor), time.Now().UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func (s *Store) CheckpointJobCursor(ctx context.Context, id int64, cursor json.RawMessage) error {
	if !validRecoveryCursor(cursor) {
		return fmt.Errorf("invalid provider recovery cursor")
	}
	_, err := s.db.ExecContext(ctx, "UPDATE jobs SET recovery_cursor=?,updated_at=? WHERE id=? AND status='running'", string(cursor), time.Now().UTC().Format(time.RFC3339Nano), id)
	return err
}

const MaxAutomaticRecoveries = 3

func validRecoveryCursor(cursor json.RawMessage) bool {
	return len(cursor) > 0 && json.Valid(cursor) && strings.TrimSpace(string(cursor)) != "null"
}

func (s *Store) RecoverInterrupted(ctx context.Context) (recovered []Job, skipped []Job, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT id,update_id,chat_id,message_id,text,status,progress_message_id,recovery_provider,recovery_model,recovery_account_id,recovery_cursor,recovery_count FROM jobs WHERE status='running' ORDER BY id")
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var job Job
		var cursor string
		if err := rows.Scan(&job.ID, &job.UpdateID, &job.ChatID, &job.MessageID, &job.Text, &job.Status, &job.ProgressMessageID, &job.RecoveryProvider, &job.RecoveryModel, &job.RecoveryAccountID, &cursor, &job.RecoveryCount); err != nil {
			rows.Close()
			return nil, nil, err
		}
		if cursor != "" {
			job.RecoveryCursor = json.RawMessage(cursor)
		}
		recoverable := job.RecoveryProvider != "" && validRecoveryCursor(job.RecoveryCursor) && job.RecoveryCount < MaxAutomaticRecoveries
		if recoverable {
			job.Status = "queued"
			job.RecoveryCount++
			recovered = append(recovered, job)
		} else {
			job.Status = "interrupted"
			skipped = append(skipped, job)
		}
	}
	if err := rows.Close(); err != nil {
		return nil, nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, job := range recovered {
		if _, err := tx.ExecContext(ctx, "UPDATE jobs SET status='queued',error=?,recovery_count=?,updated_at=? WHERE id=? AND status='running'", fmt.Sprintf("service restart; automatic resume attempt %d of %d", job.RecoveryCount, MaxAutomaticRecoveries), job.RecoveryCount, now, job.ID); err != nil {
			return nil, nil, err
		}
	}
	for _, job := range skipped {
		reason := "process stopped during turn; no resumable provider session was checkpointed"
		if job.RecoveryCount >= MaxAutomaticRecoveries {
			reason = fmt.Sprintf("automatic resume limit reached after %d attempts", MaxAutomaticRecoveries)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE jobs SET status='interrupted',error=?,updated_at=? WHERE id=? AND status='running'", reason, now, job.ID); err != nil {
			return nil, nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE jobs SET status='steered',error='steer delivery was uncertain after restart; not replayed to prevent duplicate execution',steer_confirmed=0,updated_at=? WHERE status='steering'", now); err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return recovered, skipped, nil
}

func (s *Store) BeginSteer(ctx context.Context, id int64) (bool, error) {
	result, err := s.db.ExecContext(ctx, "UPDATE jobs SET status='steering',error='',steer_confirmed=0,updated_at=? WHERE id=? AND status='queued'", time.Now().UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func (s *Store) ResolveSteer(ctx context.Context, id int64, outcome string) error {
	status, confirmed, failure := "queued", false, ""
	switch outcome {
	case "steered":
		status, confirmed = "steered", true
	case "indeterminate":
		status, failure = "steered", "steer delivery was uncertain; not replayed to prevent duplicate execution"
	case "refused":
	default:
		return fmt.Errorf("unknown steer outcome %q", outcome)
	}
	_, err := s.db.ExecContext(ctx, "UPDATE jobs SET status=?,error=?,steer_confirmed=?,updated_at=? WHERE id=? AND status='steering'", status, failure, confirmed, time.Now().UTC().Format(time.RFC3339Nano), id)
	return err
}

func (s *Store) SetProgressMessage(ctx context.Context, id int64, messageID int) error {
	_, err := s.db.ExecContext(ctx, "UPDATE jobs SET progress_message_id=?,updated_at=? WHERE id=?", messageID, time.Now().UTC().Format(time.RFC3339Nano), id)
	return err
}

func (s *Store) CompleteJob(ctx context.Context, id int64, answer string, files []string, usage json.RawMessage, status string, failure string, cursorKey string, cursor json.RawMessage) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if status == "completed" || answer != "" {
		if _, err := tx.ExecContext(ctx, "INSERT INTO messages(role,content,created_at,update_id) VALUES(?,?,?,NULL)", "assistant", answer, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	if status == "completed" && cursorKey != "" && len(cursor) > 0 {
		if _, err := tx.ExecContext(ctx, "INSERT INTO state(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", cursorKey, string(cursor)); err != nil {
			return err
		}
	}
	filesJSON, err := json.Marshal(files)
	if err != nil {
		return err
	}
	if len(usage) == 0 {
		usage = json.RawMessage("null")
	}
	if !json.Valid(usage) {
		return fmt.Errorf("invalid usage JSON")
	}
	if _, err := tx.ExecContext(ctx, "UPDATE jobs SET status=?,error=?,answer=?,files=?,usage=?,delivered=0,delivery_text_parts=0,delivery_rich_parts=0,delivery_rich_documents_sent=0,delivery_files_sent=0,delivery_attempts=0,delivery_retry_at='',delivery_error='',updated_at=? WHERE id=?", status, failure, answer, string(filesJSON), string(usage), time.Now().UTC().Format(time.RFC3339Nano), id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ClearConversation(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM messages"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE jobs SET status='cancelled',error='conversation cleared',updated_at=? WHERE status IN ('queued','steering')", time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM state WHERE key IN ('conversation_summary','conversation_summary_through') OR key LIKE 'provider_cursor_%'"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) AddMessage(ctx context.Context, role, content string) error {
	_, err := s.db.ExecContext(ctx, "INSERT INTO messages(role, content, created_at) VALUES(?, ?, ?)", role, content, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("save %s message: %w", role, err)
	}
	return nil
}

func (s *Store) RecentMessages(ctx context.Context, limit int) ([]Message, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT role, content, created_at FROM messages ORDER BY id DESC LIMIT ?", limit)
	if err != nil {
		return nil, fmt.Errorf("read messages: %w", err)
	}
	defer rows.Close()
	var newest []Message
	for rows.Next() {
		var m Message
		var created string
		if err := rows.Scan(&m.Role, &m.Content, &created); err != nil {
			return nil, err
		}
		m.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
		if err != nil {
			return nil, fmt.Errorf("parse message timestamp: %w", err)
		}
		newest = append(newest, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for left, right := 0, len(newest)-1; left < right; left, right = left+1, right-1 {
		newest[left], newest[right] = newest[right], newest[left]
	}
	return newest, nil
}

func (s *Store) ContextBeforeUpdate(ctx context.Context, updateID int64, recentLimit int) (string, []Message, error) {
	if recentLimit < 1 {
		recentLimit = 20
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", nil, err
	}
	defer tx.Rollback()
	var currentID int64
	if err := tx.QueryRowContext(ctx, "SELECT id FROM messages WHERE update_id=?", updateID).Scan(&currentID); err != nil {
		return "", nil, err
	}
	var summary string
	var through int64
	var encoded string
	err = tx.QueryRowContext(ctx, "SELECT value FROM state WHERE key='conversation_summary'").Scan(&encoded)
	if err == nil {
		_ = json.Unmarshal([]byte(encoded), &summary)
	}
	if err != nil && err != sql.ErrNoRows {
		return "", nil, err
	}
	encoded = ""
	err = tx.QueryRowContext(ctx, "SELECT value FROM state WHERE key='conversation_summary_through'").Scan(&encoded)
	if err == nil {
		_ = json.Unmarshal([]byte(encoded), &through)
	}
	if err != nil && err != sql.ErrNoRows {
		return "", nil, err
	}
	var cutoff int64
	err = tx.QueryRowContext(ctx, "SELECT id FROM messages WHERE id<? ORDER BY id DESC LIMIT 1 OFFSET ?", currentID, recentLimit-1).Scan(&cutoff)
	if err == nil && cutoff > through {
		rows, queryErr := tx.QueryContext(ctx, "SELECT id,role,content FROM messages WHERE id>? AND id<=? ORDER BY id", through, cutoff)
		if queryErr != nil {
			return "", nil, queryErr
		}
		var additions strings.Builder
		for rows.Next() {
			var id int64
			var role, content string
			if scanErr := rows.Scan(&id, &role, &content); scanErr != nil {
				rows.Close()
				return "", nil, scanErr
			}
			content = truncateHeadRunes(strings.TrimSpace(content), 240)
			fmt.Fprintf(&additions, "%s: %s\n", role, content)
		}
		if rowsErr := rows.Err(); rowsErr != nil {
			rows.Close()
			return "", nil, rowsErr
		}
		if err := rows.Close(); err != nil {
			return "", nil, err
		}
		summary = truncateRunes(strings.TrimSpace(summary+"\n"+additions.String()), 6000)
		for _, item := range []struct {
			key   string
			value any
		}{{"conversation_summary", summary}, {"conversation_summary_through", cutoff}} {
			data, marshalErr := json.Marshal(item.value)
			if marshalErr != nil {
				return "", nil, marshalErr
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO state(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", item.key, string(data)); err != nil {
				return "", nil, err
			}
		}
	} else if err != nil && err != sql.ErrNoRows {
		return "", nil, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT role,content,created_at,update_id FROM messages WHERE id<? ORDER BY id DESC LIMIT ?", currentID, recentLimit)
	if err != nil {
		return "", nil, err
	}
	var messages []Message
	for rows.Next() {
		var message Message
		var created string
		if err := rows.Scan(&message.Role, &message.Content, &created, &message.UpdateID); err != nil {
			rows.Close()
			return "", nil, err
		}
		message.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
		if err != nil {
			rows.Close()
			return "", nil, err
		}
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", nil, err
	}
	if err := rows.Close(); err != nil {
		return "", nil, err
	}
	for left, right := 0, len(messages)-1; left < right; left, right = left+1, right-1 {
		messages[left], messages[right] = messages[right], messages[left]
	}
	if err := tx.Commit(); err != nil {
		return "", nil, err
	}
	return summary, messages, nil
}

func truncateRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[len(runes)-limit:])
}

func truncateHeadRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

func (s *Store) SetState(ctx context.Context, key string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "INSERT INTO state(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", key, string(data))
	return err
}

func (s *Store) SwitchProvider(ctx context.Context, name string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	data, err := json.Marshal(name)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO state(key,value) VALUES('selected_provider',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", string(data)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM state WHERE key=?", "provider_cursor_"+name); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SwitchAntigravityAccount(ctx context.Context, accountID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	providerData, err := json.Marshal("antigravity")
	if err != nil {
		return err
	}
	accountData, err := json.Marshal(accountID)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO state(key,value) VALUES('selected_provider',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", string(providerData)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO state(key,value) VALUES('selected_antigravity_account',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", string(accountData)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ClearProviderSelection(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM state WHERE key IN ('selected_provider','selected_model','selected_antigravity_account') OR key LIKE 'selected_model_%' OR key LIKE 'provider_cursor_%'")
	return err
}

func (s *Store) ClearProviderSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM state WHERE key LIKE 'provider_cursor_%'")
	return err
}

func (s *Store) GetState(ctx context.Context, key string, target any) (bool, error) {
	var value string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM state WHERE key = ?", key).Scan(&value)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal([]byte(value), target); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) DeleteState(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM state WHERE key=?", key)
	return err
}

func (s *Store) Close() error { return s.db.Close() }
