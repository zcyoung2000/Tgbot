package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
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
	Kind                      string
	Source                    string
	SourceKey                 string
	ScheduleRunID             int64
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
	CreatedAt                 string
}

type ScheduledTask struct {
	ID            string
	Name          string
	Kind          string // "reminder" or "agent_turn"
	Payload       string
	ScheduleKind  string // "once", "interval", or "calendar"
	ScheduleSpec  string
	Timezone      string
	NextRunAt     string // RFC3339Nano UTC
	Enabled       bool
	MisfirePolicy string // "run_once" or "skip"
	OverlapPolicy string // "skip"
	CreatedAt     string
	UpdatedAt     string
}

type ScheduledRun struct {
	ID             string
	TaskID         string
	OccurrenceKey  string
	ScheduledAt    string
	TaskName       string
	Kind           string
	Payload        string
	Status         string
	JobID          int64
	StartedAt      string
	FinishedAt     string
	Error          string
	DeliveryStatus string
	CreatedAt      string
	UpdatedAt      string
}

type UsageTotals struct {
	Provider          string
	Turns             int64
	InputTokens       int64
	CachedInputTokens int64
	CacheWriteTokens  int64
	OutputTokens      int64
	ReasoningTokens   int64
	Cost              float64
	Currency          string
}

type UsageReport struct {
	Total      UsageTotals
	ByProvider []UsageTotals
}

type DailyUsage struct {
	Date         string  `json:"date"`
	Turns        int64   `json:"turns"`
	InputTokens  int64   `json:"inputTokens"`
	OutputTokens int64   `json:"outputTokens"`
	Cost         float64 `json:"cost"`
}

type RuntimeMetrics struct {
	QueuedCount           int
	UndeliveredCount      int
	EnabledSchedulesCount int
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

const currentSchemaVersion = 2

func (s *Store) migrate() error {
	if _, err := s.db.Exec("PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; PRAGMA busy_timeout=5000;"); err != nil {
		return fmt.Errorf("configure sqlite: %w", err)
	}
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("read sqlite schema version: %w", err)
	}
	if version < 1 {
		if err := s.migrateV1(); err != nil {
			return err
		}
		version = 1
	}
	if version < 2 {
		if err := s.migrateV2(); err != nil {
			return err
		}
	}
	if version > currentSchemaVersion {
		return fmt.Errorf("database schema version %d is newer than supported version %d", version, currentSchemaVersion)
	}
	return nil
}

func (s *Store) migrateV1() error {
	query := "CREATE TABLE IF NOT EXISTS messages (id INTEGER PRIMARY KEY AUTOINCREMENT, role TEXT NOT NULL, content TEXT NOT NULL, created_at TEXT NOT NULL, update_id INTEGER UNIQUE);" +
		"CREATE INDEX IF NOT EXISTS messages_created_at ON messages(created_at);" +
		"CREATE TABLE IF NOT EXISTS state (key TEXT PRIMARY KEY, value TEXT NOT NULL);" +
		"CREATE TABLE IF NOT EXISTS jobs (id INTEGER PRIMARY KEY AUTOINCREMENT, update_id INTEGER NOT NULL UNIQUE, chat_id INTEGER NOT NULL, message_id INTEGER NOT NULL, text TEXT NOT NULL, answer TEXT NOT NULL DEFAULT '', files TEXT NOT NULL DEFAULT '[]', usage TEXT NOT NULL DEFAULT 'null', progress_message_id INTEGER NOT NULL DEFAULT 0, delivered INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL CHECK(status IN ('queued','steering','steered','running','completed','failed','cancelled','interrupted')), error TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL);" +
		"CREATE INDEX IF NOT EXISTS jobs_status_id ON jobs(status, id);"
	if _, err := s.db.Exec(query); err != nil {
		return fmt.Errorf("migrate sqlite v1: %w", err)
	}
	if err := s.ensureColumn("messages", "update_id", "INTEGER"); err != nil {
		return err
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
	if err := s.migrateSteerStatuses(); err != nil {
		return err
	}
	_, err := s.db.Exec("PRAGMA user_version = 1")
	return err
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

func (s *Store) migrateV2() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	const v1Columns = "id,update_id,chat_id,message_id,text,answer,files,usage,progress_message_id,delivered,status,error,created_at,updated_at,delivery_text_parts,delivery_rich_parts,delivery_rich_documents_sent,delivery_files_sent,steer_confirmed,recovery_provider,recovery_model,recovery_account_id,recovery_cursor,recovery_count,delivery_attempts,delivery_retry_at,delivery_error"
	createJobsV2 := `CREATE TABLE jobs_v2 (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		update_id INTEGER UNIQUE,
		chat_id INTEGER NOT NULL,
		message_id INTEGER NOT NULL,
		text TEXT NOT NULL,
		kind TEXT NOT NULL DEFAULT 'provider_turn' CHECK(kind IN ('provider_turn','reminder_delivery')),
		source TEXT NOT NULL DEFAULT 'telegram' CHECK(source IN ('telegram','schedule')),
		source_key TEXT NOT NULL UNIQUE,
		schedule_run_id INTEGER NOT NULL DEFAULT 0,
		answer TEXT NOT NULL DEFAULT '',
		files TEXT NOT NULL DEFAULT '[]',
		usage TEXT NOT NULL DEFAULT 'null',
		progress_message_id INTEGER NOT NULL DEFAULT 0,
		delivered INTEGER NOT NULL DEFAULT 0,
		status TEXT NOT NULL CHECK(status IN ('queued','steering','steered','running','completed','failed','cancelled','interrupted')),
		error TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		delivery_text_parts INTEGER NOT NULL DEFAULT 0,
		delivery_rich_parts INTEGER NOT NULL DEFAULT 0,
		delivery_rich_documents_sent INTEGER NOT NULL DEFAULT 0,
		delivery_files_sent INTEGER NOT NULL DEFAULT 0,
		steer_confirmed INTEGER NOT NULL DEFAULT 0,
		recovery_provider TEXT NOT NULL DEFAULT '',
		recovery_model TEXT NOT NULL DEFAULT '',
		recovery_account_id TEXT NOT NULL DEFAULT '',
		recovery_cursor TEXT NOT NULL DEFAULT '',
		recovery_count INTEGER NOT NULL DEFAULT 0,
		delivery_attempts INTEGER NOT NULL DEFAULT 0,
		delivery_retry_at TEXT NOT NULL DEFAULT '',
		delivery_error TEXT NOT NULL DEFAULT ''
	)`
	if _, err := tx.Exec(createJobsV2); err != nil {
		return fmt.Errorf("create jobs v2 table: %w", err)
	}
	copySQL := "INSERT INTO jobs_v2 (" + v1Columns + ",kind,source,source_key,schedule_run_id) " +
		"SELECT " + v1Columns + ",'provider_turn','telegram','telegram:' || COALESCE(CAST(update_id AS TEXT), 'job-' || CAST(id AS TEXT)),0 FROM jobs"
	if _, err := tx.Exec(copySQL); err != nil {
		return fmt.Errorf("copy jobs to v2 table: %w", err)
	}
	if _, err := tx.Exec("DROP TABLE jobs"); err != nil {
		return fmt.Errorf("drop v1 jobs table: %w", err)
	}
	if _, err := tx.Exec("ALTER TABLE jobs_v2 RENAME TO jobs"); err != nil {
		return fmt.Errorf("rename jobs v2 table: %w", err)
	}
	if _, err := tx.Exec("CREATE INDEX IF NOT EXISTS jobs_status_id ON jobs(status, id)"); err != nil {
		return fmt.Errorf("recreate job status index: %w", err)
	}
	createSchedules := `
		CREATE TABLE IF NOT EXISTS scheduled_tasks (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			kind TEXT NOT NULL CHECK(kind IN ('reminder','agent_turn')),
			payload TEXT NOT NULL,
			schedule_kind TEXT NOT NULL CHECK(schedule_kind IN ('once','interval','calendar')),
			schedule_spec TEXT NOT NULL,
			timezone TEXT NOT NULL,
			next_run_at TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			misfire_policy TEXT NOT NULL DEFAULT 'run_once' CHECK(misfire_policy IN ('run_once','skip')),
			overlap_policy TEXT NOT NULL DEFAULT 'skip' CHECK(overlap_policy IN ('skip')),
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS scheduled_tasks_enabled_next ON scheduled_tasks(enabled, next_run_at, id);
		CREATE TABLE IF NOT EXISTS scheduled_runs (
			id TEXT PRIMARY KEY,
			task_id TEXT NOT NULL,
			occurrence_key TEXT NOT NULL,
			scheduled_at TEXT NOT NULL,
			task_name TEXT NOT NULL,
			kind TEXT NOT NULL,
			payload TEXT NOT NULL,
			status TEXT NOT NULL CHECK(status IN ('queued','running','completed','failed','cancelled','skipped','interrupted')),
			job_id INTEGER NOT NULL DEFAULT 0,
			started_at TEXT NOT NULL DEFAULT '',
			finished_at TEXT NOT NULL DEFAULT '',
			error TEXT NOT NULL DEFAULT '',
			delivery_status TEXT NOT NULL DEFAULT 'pending',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE(task_id, occurrence_key)
		);
		CREATE INDEX IF NOT EXISTS scheduled_runs_task_created ON scheduled_runs(task_id, created_at DESC);
		CREATE INDEX IF NOT EXISTS scheduled_runs_job_id ON scheduled_runs(job_id);
		PRAGMA user_version = 2;
	`
	if _, err := tx.Exec(createSchedules); err != nil {
		return fmt.Errorf("create schedule tables: %w", err)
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
	sourceKey := "telegram:" + strconv.FormatInt(updateID, 10)
	result, err := tx.ExecContext(ctx, "INSERT INTO jobs(update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(source_key) DO NOTHING", updateID, chatID, messageID, text, "provider_turn", "telegram", sourceKey, 0, "queued", now, now)
	if err != nil {
		return Job{}, false, fmt.Errorf("enqueue job: %w", err)
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return Job{}, false, err
	}
	if inserted == 0 {
		var job Job
		var uid sql.NullInt64
		err := tx.QueryRowContext(ctx, "SELECT id,update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,status,created_at FROM jobs WHERE source_key=?", sourceKey).Scan(&job.ID, &uid, &job.ChatID, &job.MessageID, &job.Text, &job.Kind, &job.Source, &job.SourceKey, &job.ScheduleRunID, &job.Status, &job.CreatedAt)
		job.UpdateID = uid.Int64
		return job, false, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO messages(role,content,created_at,update_id) VALUES(?,?,?,?)", "user", text, now, updateID); err != nil {
		return Job{}, false, fmt.Errorf("persist user message: %w", err)
	}
	var job Job
	var uid sql.NullInt64
	err = tx.QueryRowContext(ctx, "SELECT id,update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,status,created_at FROM jobs WHERE source_key=?", sourceKey).Scan(&job.ID, &uid, &job.ChatID, &job.MessageID, &job.Text, &job.Kind, &job.Source, &job.SourceKey, &job.ScheduleRunID, &job.Status, &job.CreatedAt)
	if err != nil {
		return Job{}, false, err
	}
	job.UpdateID = uid.Int64
	if err := tx.Commit(); err != nil {
		return Job{}, false, err
	}
	return job, true, nil
}

func (s *Store) QueuedJobs(ctx context.Context) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id,update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,status,answer,files,usage,progress_message_id,delivered,delivery_text_parts,delivery_rich_parts,delivery_rich_documents_sent,delivery_files_sent,recovery_provider,recovery_model,recovery_account_id,recovery_cursor,recovery_count,created_at FROM jobs WHERE status='queued' AND kind='provider_turn' ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []Job
	for rows.Next() {
		var job Job
		var uid sql.NullInt64
		var files string
		var usage string
		var cursor string
		if err := rows.Scan(&job.ID, &uid, &job.ChatID, &job.MessageID, &job.Text, &job.Kind, &job.Source, &job.SourceKey, &job.ScheduleRunID, &job.Status, &job.Answer, &files, &usage, &job.ProgressMessageID, &job.Delivered, &job.DeliveryTextParts, &job.DeliveryRichParts, &job.DeliveryRichDocumentsSent, &job.DeliveryFilesSent, &job.RecoveryProvider, &job.RecoveryModel, &job.RecoveryAccountID, &cursor, &job.RecoveryCount, &job.CreatedAt); err != nil {
			return nil, err
		}
		job.UpdateID = uid.Int64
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
	query := "SELECT id,update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,status,answer,files,usage,progress_message_id,delivered,delivery_text_parts,delivery_rich_parts,delivery_rich_documents_sent,delivery_files_sent,delivery_attempts,delivery_retry_at,delivery_error,created_at FROM jobs WHERE status IN ('completed','failed','cancelled') AND delivered=0 AND answer<>''"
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
		var uid sql.NullInt64
		var files string
		var usage string
		if err := rows.Scan(&job.ID, &uid, &job.ChatID, &job.MessageID, &job.Text, &job.Kind, &job.Source, &job.SourceKey, &job.ScheduleRunID, &job.Status, &job.Answer, &files, &usage, &job.ProgressMessageID, &job.Delivered, &job.DeliveryTextParts, &job.DeliveryRichParts, &job.DeliveryRichDocumentsSent, &job.DeliveryFilesSent, &job.DeliveryAttempts, &job.DeliveryRetryAt, &job.DeliveryError, &job.CreatedAt); err != nil {
			return nil, err
		}
		job.UpdateID = uid.Int64
		job.Usage = json.RawMessage(usage)
		if err := json.Unmarshal([]byte(files), &job.Files); err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

func (s *Store) MarkDelivered(ctx context.Context, id int64) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE jobs SET delivered=1,delivery_retry_at='',delivery_error='',updated_at=? WHERE id=?", now, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE scheduled_runs SET delivery_status='delivered',status=CASE WHEN kind='reminder' THEN 'completed' ELSE status END,finished_at=CASE WHEN kind='reminder' AND finished_at='' THEN ? ELSE finished_at END,updated_at=? WHERE job_id=?", now, now, id); err != nil {
		return err
	}
	return tx.Commit()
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
	now := time.Now().UTC().Format(time.RFC3339Nano)
	retryAt := deliveryTimestamp(time.Now().Add(delay))
	_, err := s.db.ExecContext(ctx, "UPDATE jobs SET delivery_attempts=delivery_attempts+1,delivery_retry_at=?,delivery_error=?,updated_at=? WHERE id=? AND delivered=0", retryAt, failure, now, id)
	if err == nil {
		_, _ = s.db.ExecContext(ctx, "UPDATE scheduled_runs SET delivery_status='retrying',updated_at=? WHERE job_id=?", now, id)
	}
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

func (s *Store) StartJob(ctx context.Context, id int64) (bool, error) {
	return s.StartJobWithRecovery(ctx, id, "", "", "", nil)
}

func (s *Store) StartJobWithRecovery(ctx context.Context, id int64, providerName, model, accountID string, cursor json.RawMessage) (bool, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "UPDATE jobs SET status='running',error='',recovery_provider=?,recovery_model=?,recovery_account_id=?,recovery_cursor=?,updated_at=? WHERE id=? AND status='queued' AND kind='provider_turn'", providerName, model, accountID, string(cursor), now, id)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil || count != 1 {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE scheduled_runs SET status='running',started_at=CASE WHEN started_at='' THEN ? ELSE started_at END,updated_at=? WHERE job_id=?", now, now, id); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s *Store) CancelQueuedJob(ctx context.Context, id int64) (bool, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "UPDATE jobs SET status='cancelled',error='cancelled by owner',delivered=1,updated_at=? WHERE id=? AND status='queued' AND kind='provider_turn'", now, id)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil || count != 1 {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE scheduled_runs SET status='cancelled',finished_at=?,error='cancelled by owner',updated_at=? WHERE job_id=? AND status='queued'", now, now, id); err != nil {
		return false, err
	}
	return true, tx.Commit()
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
	rows, err := tx.QueryContext(ctx, "SELECT id,update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,status,progress_message_id,recovery_provider,recovery_model,recovery_account_id,recovery_cursor,recovery_count FROM jobs WHERE status='running' ORDER BY id")
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var job Job
		var uid sql.NullInt64
		var cursor string
		if err := rows.Scan(&job.ID, &uid, &job.ChatID, &job.MessageID, &job.Text, &job.Kind, &job.Source, &job.SourceKey, &job.ScheduleRunID, &job.Status, &job.ProgressMessageID, &job.RecoveryProvider, &job.RecoveryModel, &job.RecoveryAccountID, &cursor, &job.RecoveryCount); err != nil {
			rows.Close()
			return nil, nil, err
		}
		job.UpdateID = uid.Int64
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
		if _, err := tx.ExecContext(ctx, "UPDATE scheduled_runs SET status='queued',updated_at=? WHERE job_id=?", now, job.ID); err != nil {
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
		if _, err := tx.ExecContext(ctx, "UPDATE scheduled_runs SET status='interrupted',finished_at=?,error=?,updated_at=? WHERE job_id=?", now, reason, now, job.ID); err != nil {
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
	now := time.Now().UTC().Format(time.RFC3339Nano)
	// Only persist completed assistant replies into conversation history so
	// failure/cancellation messages never pollute future context or summaries.
	if status == "completed" && answer != "" {
		if _, err := tx.ExecContext(ctx, "INSERT INTO messages(role,content,created_at,update_id) VALUES(?,?,?,NULL)", "assistant", answer, now); err != nil {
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
	if _, err := tx.ExecContext(ctx, "UPDATE jobs SET status=?,error=?,answer=?,files=?,usage=?,delivered=0,delivery_text_parts=0,delivery_rich_parts=0,delivery_rich_documents_sent=0,delivery_files_sent=0,delivery_attempts=0,delivery_retry_at='',delivery_error='',updated_at=? WHERE id=?", status, failure, answer, string(filesJSON), string(usage), now, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE scheduled_runs SET status=?,finished_at=?,error=?,updated_at=? WHERE job_id=?", status, now, failure, now, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ClearConversation(ctx context.Context) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM messages"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE scheduled_runs SET status='cancelled',finished_at=?,error='conversation cleared',updated_at=? WHERE job_id IN (SELECT id FROM jobs WHERE status IN ('queued','steering') AND kind='provider_turn')", now, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE jobs SET status='cancelled',error='conversation cleared',delivered=1,updated_at=? WHERE status IN ('queued','steering') AND kind='provider_turn'", now); err != nil {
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

// ContextForJob returns conversation summary and recent messages for a job.
// Telegram-originated jobs exclude their own message and advance compaction;
// scheduled agent turns read the latest bounded transcript directly.
func (s *Store) ContextForJob(ctx context.Context, job Job, recentLimit int) (string, []Message, error) {
	if job.UpdateID > 0 {
		return s.ContextBeforeUpdate(ctx, job.UpdateID, recentLimit)
	}
	if recentLimit < 1 {
		recentLimit = 20
	}
	var summary string
	_, err := s.GetState(ctx, "conversation_summary", &summary)
	if err != nil {
		return "", nil, err
	}
	messages, err := s.RecentMessages(ctx, recentLimit)
	if err != nil {
		return "", nil, err
	}
	return summary, messages, nil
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
	cursorKey := "provider_cursor_antigravity"
	if accountID != "" {
		cursorKey = "provider_cursor_antigravity_" + accountID
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM state WHERE key=?", cursorKey); err != nil {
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

func (s *Store) UsageSummary(ctx context.Context, since time.Time) (UsageReport, error) {
	query := "SELECT recovery_provider, usage, created_at FROM jobs WHERE usage <> 'null' AND usage <> ''"
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return UsageReport{}, err
	}
	defer rows.Close()
	byProvider := make(map[string]*UsageTotals)
	var report UsageReport
	for rows.Next() {
		var providerName, rawUsage, createdAt string
		if err := rows.Scan(&providerName, &rawUsage, &createdAt); err != nil {
			return UsageReport{}, err
		}
		if !since.IsZero() {
			ts, parseErr := time.Parse(time.RFC3339Nano, createdAt)
			if parseErr != nil || ts.Before(since) {
				continue
			}
		}
		var u struct {
			InputTokens       int64   `json:"InputTokens"`
			CachedInputTokens int64   `json:"CachedInputTokens"`
			CacheWriteTokens  int64   `json:"CacheWriteTokens"`
			OutputTokens      int64   `json:"OutputTokens"`
			ReasoningTokens   int64   `json:"ReasoningTokens"`
			Cost              float64 `json:"Cost"`
			Currency          string  `json:"Currency"`
		}
		if json.Unmarshal([]byte(rawUsage), &u) != nil {
			continue
		}
		if providerName == "" {
			providerName = "unknown"
		}
		bucket := byProvider[providerName]
		if bucket == nil {
			bucket = &UsageTotals{Provider: providerName}
			byProvider[providerName] = bucket
		}
		bucket.Turns++
		bucket.InputTokens += u.InputTokens
		bucket.CachedInputTokens += u.CachedInputTokens
		bucket.CacheWriteTokens += u.CacheWriteTokens
		bucket.OutputTokens += u.OutputTokens
		bucket.ReasoningTokens += u.ReasoningTokens
		bucket.Cost += u.Cost
		if bucket.Currency == "" && u.Currency != "" {
			bucket.Currency = u.Currency
		}
		report.Total.Turns++
		report.Total.InputTokens += u.InputTokens
		report.Total.CachedInputTokens += u.CachedInputTokens
		report.Total.CacheWriteTokens += u.CacheWriteTokens
		report.Total.OutputTokens += u.OutputTokens
		report.Total.ReasoningTokens += u.ReasoningTokens
		report.Total.Cost += u.Cost
		if report.Total.Currency == "" && u.Currency != "" {
			report.Total.Currency = u.Currency
		}
	}
	if err := rows.Err(); err != nil {
		return UsageReport{}, err
	}
	for _, total := range byProvider {
		report.ByProvider = append(report.ByProvider, *total)
	}
	sort.Slice(report.ByProvider, func(i, j int) bool { return report.ByProvider[i].Provider < report.ByProvider[j].Provider })
	return report, nil
}

func (s *Store) DailyUsage(ctx context.Context, days int) ([]DailyUsage, error) {
	if days <= 0 {
		days = 14
	}
	if days > 90 {
		days = 90
	}
	now := time.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	start := today.AddDate(0, 0, -(days - 1))
	buckets := make(map[string]*DailyUsage, days)
	result := make([]DailyUsage, days)
	for i := 0; i < days; i++ {
		day := start.AddDate(0, 0, i).Format("2006-01-02")
		result[i] = DailyUsage{Date: day}
		buckets[day] = &result[i]
	}
	rows, err := s.db.QueryContext(ctx, "SELECT usage, created_at FROM jobs WHERE usage <> 'null' AND usage <> ''")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var rawUsage, createdAt string
		if err := rows.Scan(&rawUsage, &createdAt); err != nil {
			return nil, err
		}
		ts, parseErr := time.Parse(time.RFC3339Nano, createdAt)
		if parseErr != nil {
			continue
		}
		day := ts.UTC().Format("2006-01-02")
		bucket, ok := buckets[day]
		if !ok {
			continue
		}
		var u struct {
			InputTokens  int64   `json:"InputTokens"`
			OutputTokens int64   `json:"OutputTokens"`
			Cost         float64 `json:"Cost"`
		}
		if json.Unmarshal([]byte(rawUsage), &u) != nil {
			continue
		}
		bucket.Turns++
		bucket.InputTokens += u.InputTokens
		bucket.OutputTokens += u.OutputTokens
		bucket.Cost += u.Cost
	}
	return result, rows.Err()
}

func (s *Store) Metrics(ctx context.Context) (RuntimeMetrics, error) {
	var m RuntimeMetrics
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM jobs WHERE status='queued' AND kind='provider_turn'").Scan(&m.QueuedCount); err != nil {
		return m, err
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM jobs WHERE status IN ('completed','failed','cancelled') AND delivered=0 AND answer<>''").Scan(&m.UndeliveredCount); err != nil {
		return m, err
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM scheduled_tasks WHERE enabled=1").Scan(&m.EnabledSchedulesCount); err != nil {
		return m, err
	}
	return m, nil
}

func (s *Store) CreateScheduledTask(ctx context.Context, task ScheduledTask) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if task.CreatedAt == "" {
		task.CreatedAt = now
	}
	task.UpdatedAt = now
	if task.MisfirePolicy == "" {
		task.MisfirePolicy = "run_once"
	}
	if task.OverlapPolicy == "" {
		task.OverlapPolicy = "skip"
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO scheduled_tasks(id,name,kind,payload,schedule_kind,schedule_spec,timezone,next_run_at,enabled,misfire_policy,overlap_policy,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		task.ID, task.Name, task.Kind, task.Payload, task.ScheduleKind, task.ScheduleSpec, task.Timezone, task.NextRunAt, task.Enabled, task.MisfirePolicy, task.OverlapPolicy, task.CreatedAt, task.UpdatedAt,
	)
	return err
}

func (s *Store) GetScheduledTask(ctx context.Context, id string) (ScheduledTask, bool, error) {
	var task ScheduledTask
	err := s.db.QueryRowContext(ctx,
		`SELECT id,name,kind,payload,schedule_kind,schedule_spec,timezone,next_run_at,enabled,misfire_policy,overlap_policy,created_at,updated_at FROM scheduled_tasks WHERE id=?`,
		id,
	).Scan(&task.ID, &task.Name, &task.Kind, &task.Payload, &task.ScheduleKind, &task.ScheduleSpec, &task.Timezone, &task.NextRunAt, &task.Enabled, &task.MisfirePolicy, &task.OverlapPolicy, &task.CreatedAt, &task.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ScheduledTask{}, false, nil
	}
	return task, err == nil, err
}

func (s *Store) ListScheduledTasks(ctx context.Context) ([]ScheduledTask, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id,name,kind,payload,schedule_kind,schedule_spec,timezone,next_run_at,enabled,misfire_policy,overlap_policy,created_at,updated_at FROM scheduled_tasks ORDER BY enabled DESC, next_run_at ASC, id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []ScheduledTask
	for rows.Next() {
		var task ScheduledTask
		if err := rows.Scan(&task.ID, &task.Name, &task.Kind, &task.Payload, &task.ScheduleKind, &task.ScheduleSpec, &task.Timezone, &task.NextRunAt, &task.Enabled, &task.MisfirePolicy, &task.OverlapPolicy, &task.CreatedAt, &task.UpdatedAt); err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	return tasks, rows.Err()
}

func (s *Store) DueScheduledTasks(ctx context.Context, now time.Time) ([]ScheduledTask, error) {
	cutoff := now.UTC().Format("2006-01-02T15:04:05.000000000Z")
	rows, err := s.db.QueryContext(ctx,
		`SELECT id,name,kind,payload,schedule_kind,schedule_spec,timezone,next_run_at,enabled,misfire_policy,overlap_policy,created_at,updated_at FROM scheduled_tasks WHERE enabled=1 AND next_run_at<>'' AND next_run_at<=? ORDER BY next_run_at ASC, CASE WHEN kind='reminder' THEN 0 ELSE 1 END ASC, id ASC`,
		cutoff,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []ScheduledTask
	for rows.Next() {
		var task ScheduledTask
		if err := rows.Scan(&task.ID, &task.Name, &task.Kind, &task.Payload, &task.ScheduleKind, &task.ScheduleSpec, &task.Timezone, &task.NextRunAt, &task.Enabled, &task.MisfirePolicy, &task.OverlapPolicy, &task.CreatedAt, &task.UpdatedAt); err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	return tasks, rows.Err()
}

func (s *Store) NextScheduledWake(ctx context.Context) (time.Time, bool, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT next_run_at FROM scheduled_tasks WHERE enabled=1 AND next_run_at<>'' ORDER BY next_run_at ASC LIMIT 1`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, false, err
	}
	return t, true, nil
}

func (s *Store) SetScheduledTaskEnabled(ctx context.Context, id string, enabled bool, nextRunAt string) (bool, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var result sql.Result
	var err error
	if nextRunAt != "" {
		result, err = s.db.ExecContext(ctx, `UPDATE scheduled_tasks SET enabled=?,next_run_at=?,updated_at=? WHERE id=?`, enabled, nextRunAt, now, id)
	} else {
		result, err = s.db.ExecContext(ctx, `UPDATE scheduled_tasks SET enabled=?,updated_at=? WHERE id=?`, enabled, now, id)
	}
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func (s *Store) DeleteScheduledTask(ctx context.Context, id string) (bool, error) {
	result, err := s.db.ExecContext(ctx, `DELETE FROM scheduled_tasks WHERE id=?`, id)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func (s *Store) ListScheduledRuns(ctx context.Context, taskID string, limit int) ([]ScheduledRun, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id,task_id,occurrence_key,scheduled_at,task_name,kind,payload,status,job_id,started_at,finished_at,error,delivery_status,created_at,updated_at FROM scheduled_runs WHERE task_id=? ORDER BY created_at DESC LIMIT ?`,
		taskID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var runs []ScheduledRun
	for rows.Next() {
		var r ScheduledRun
		if err := rows.Scan(&r.ID, &r.TaskID, &r.OccurrenceKey, &r.ScheduledAt, &r.TaskName, &r.Kind, &r.Payload, &r.Status, &r.JobID, &r.StartedAt, &r.FinishedAt, &r.Error, &r.DeliveryStatus, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		runs = append(runs, r)
	}
	return runs, rows.Err()
}

func (s *Store) CancelScheduledRun(ctx context.Context, runID string) (jobID int64, status string, cancelled bool, err error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, "", false, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `SELECT job_id, status FROM scheduled_runs WHERE id=?`, runID).Scan(&jobID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, err
	}
	if status == "queued" {
		if _, err := tx.ExecContext(ctx, `UPDATE scheduled_runs SET status='cancelled',finished_at=?,error='cancelled by owner',updated_at=? WHERE id=?`, now, now, runID); err != nil {
			return 0, status, false, err
		}
		if jobID > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE jobs SET status='cancelled',error='cancelled by owner',delivered=1,updated_at=? WHERE id=? AND status='queued'`, now, jobID); err != nil {
				return 0, status, false, err
			}
		}
		if err := tx.Commit(); err != nil {
			return 0, status, false, err
		}
		return jobID, "cancelled", true, nil
	}
	return jobID, status, false, tx.Commit()
}

// TriggerDueScheduledTask atomically records a due occurrence, advances the
// task's next_run_at/enabled fields, and enqueues either a reminder_delivery or
// provider_turn job. When occurrenceKey is empty (misfire skip), it only
// advances next_run_at and enabled without creating a run or job.
func (s *Store) TriggerDueScheduledTask(ctx context.Context, taskID, occurrenceKey string, scheduledAt time.Time, chatID int64, nextRunAt string, disableAfter bool, reminderPrefix string, runID string) (run ScheduledRun, createdJob *Job, skipped bool, err error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return run, nil, false, err
	}
	defer tx.Rollback()

	var task ScheduledTask
	err = tx.QueryRowContext(ctx,
		`SELECT id,name,kind,payload,schedule_kind,schedule_spec,timezone,next_run_at,enabled,misfire_policy,overlap_policy FROM scheduled_tasks WHERE id=? AND enabled=1`,
		taskID,
	).Scan(&task.ID, &task.Name, &task.Kind, &task.Payload, &task.ScheduleKind, &task.ScheduleSpec, &task.Timezone, &task.NextRunAt, &task.Enabled, &task.MisfirePolicy, &task.OverlapPolicy)
	if errors.Is(err, sql.ErrNoRows) {
		return run, nil, true, nil
	}
	if err != nil {
		return run, nil, false, err
	}

	nextEnabled := !disableAfter
	if _, err := tx.ExecContext(ctx, `UPDATE scheduled_tasks SET next_run_at=?,enabled=?,updated_at=? WHERE id=?`, nextRunAt, nextEnabled, now, taskID); err != nil {
		return run, nil, false, err
	}
	if occurrenceKey == "" {
		return run, nil, true, tx.Commit()
	}

	scheduledAtStr := scheduledAt.UTC().Format("2006-01-02T15:04:05.000000000Z")
	var activeCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduled_runs WHERE task_id=? AND status IN ('queued','running')`, taskID).Scan(&activeCount); err != nil {
		return run, nil, false, err
	}
	if activeCount > 0 && task.OverlapPolicy == "skip" {
		run = ScheduledRun{
			ID: runID, TaskID: taskID, OccurrenceKey: occurrenceKey, ScheduledAt: scheduledAtStr,
			TaskName: task.Name, Kind: task.Kind, Payload: task.Payload,
			Status: "skipped", Error: "previous run still active", DeliveryStatus: "skipped",
			CreatedAt: now, UpdatedAt: now,
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO scheduled_runs(id,task_id,occurrence_key,scheduled_at,task_name,kind,payload,status,job_id,error,delivery_status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,0,?,?,?,?) ON CONFLICT(task_id,occurrence_key) DO NOTHING`,
			run.ID, run.TaskID, run.OccurrenceKey, run.ScheduledAt, run.TaskName, run.Kind, run.Payload, run.Status, run.Error, run.DeliveryStatus, run.CreatedAt, run.UpdatedAt,
		)
		if err != nil {
			return run, nil, false, err
		}
		return run, nil, true, tx.Commit()
	}

	sourceKey := "schedule:" + runID
	run = ScheduledRun{
		ID: runID, TaskID: taskID, OccurrenceKey: occurrenceKey, ScheduledAt: scheduledAtStr,
		TaskName: task.Name, Kind: task.Kind, Payload: task.Payload,
		Status: "queued", DeliveryStatus: "pending", CreatedAt: now, UpdatedAt: now,
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO scheduled_runs(id,task_id,occurrence_key,scheduled_at,task_name,kind,payload,status,job_id,error,delivery_status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,0,'',?,?,?) ON CONFLICT(task_id,occurrence_key) DO NOTHING`,
		run.ID, run.TaskID, run.OccurrenceKey, run.ScheduledAt, run.TaskName, run.Kind, run.Payload, run.Status, run.DeliveryStatus, run.CreatedAt, run.UpdatedAt,
	)
	if err != nil {
		return run, nil, false, err
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return run, nil, false, err
	}
	if inserted == 0 {
		return run, nil, true, tx.Commit()
	}

	var job KindJob
	if task.Kind == "reminder" {
		body := task.Payload
		if reminderPrefix != "" {
			body = reminderPrefix + body
		}
		job = KindJob{kind: "reminder_delivery", status: "completed", text: task.Name, answer: body}
	} else {
		job = KindJob{kind: "provider_turn", status: "queued", text: task.Payload, answer: ""}
	}
	jobRes, err := tx.ExecContext(ctx,
		`INSERT INTO jobs(update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,answer,files,usage,delivered,status,created_at,updated_at) VALUES(NULL,?,0,?,?,'schedule',?,?,?,'[]','null',0,?,?,?)`,
		chatID, job.text, job.kind, sourceKey, 0, job.answer, job.status, now, now,
	)
	if err != nil {
		return run, nil, false, err
	}
	jobID, err := jobRes.LastInsertId()
	if err != nil {
		return run, nil, false, err
	}
	run.JobID = jobID
	if _, err := tx.ExecContext(ctx, `UPDATE scheduled_runs SET job_id=? WHERE id=?`, jobID, run.ID); err != nil {
		return run, nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return run, nil, false, err
	}
	createdJob = &Job{
		ID:        jobID,
		ChatID:    chatID,
		Text:      job.text,
		Kind:      job.kind,
		Source:    "schedule",
		SourceKey: sourceKey,
		Status:    job.status,
		Answer:    job.answer,
		CreatedAt: now,
	}
	return run, createdJob, false, nil
}

type KindJob struct {
	kind, status, text, answer string
}

func (s *Store) Close() error { return s.db.Close() }
