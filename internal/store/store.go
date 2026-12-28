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

type ImageAttachment struct {
	Path     string `json:"path"`
	MimeType string `json:"mimeType"`
}

type MessageSearchResult struct {
	ID        int64     `json:"id"`
	Role      string    `json:"role"`
	Content   string    `json:"content"`
	Snippet   string    `json:"snippet"`
	CreatedAt time.Time `json:"createdAt"`
}

type ProfileRevision struct {
	ID        int64  `json:"id"`
	Kind      string `json:"kind"` // "soul" or "memory"
	Content   string `json:"content"`
	Actor     string `json:"actor"`
	CreatedAt string `json:"createdAt"`
}

type Webhook struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Secret          string `json:"secret,omitempty"`
	PromptTemplate  string `json:"promptTemplate"`
	Model           string `json:"model,omitempty"`
	Enabled         bool   `json:"enabled"`
	CreatedAt       string `json:"createdAt"`
	LastTriggeredAt string `json:"lastTriggeredAt,omitempty"`
	TriggerCount    int64  `json:"triggerCount"`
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
	Isolated                  bool
	TaskID                    string
	TaskName                  string
	ModelOverride             string
	SilentIfEmpty             bool
	RememberLastRun           bool
	Images                    []ImageAttachment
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
	ID                  string `json:"id"`
	Name                string `json:"name"`
	Kind                string `json:"kind"` // "reminder" or "agent_turn"
	Payload             string `json:"payload"`
	ScheduleKind        string `json:"scheduleKind"` // "once", "interval", or "calendar"
	ScheduleSpec        string `json:"scheduleSpec"`
	Timezone            string `json:"timezone"`
	NextRunAt           string `json:"nextRunAt"` // RFC3339Nano UTC
	Enabled             bool   `json:"enabled"`
	MisfirePolicy       string `json:"misfirePolicy"` // "run_once" or "skip"
	OverlapPolicy       string `json:"overlapPolicy"` // "skip"
	Model               string `json:"model,omitempty"`
	PrecheckCmd         string `json:"precheckCmd,omitempty"`
	SilentIfEmpty       bool   `json:"silentIfEmpty,omitempty"`
	IsolatedSession     bool   `json:"isolatedSession"`
	RememberLastRun     bool   `json:"rememberLastRun,omitempty"`
	LastReport          string `json:"lastReport,omitempty"`
	CatchUpMaxMinutes   int    `json:"catchUpMaxMinutes"`
	ConsecutiveFailures int    `json:"consecutiveFailures"`
	BackoffUntil        string `json:"backoffUntil,omitempty"`
	BackoffAlerted      bool   `json:"backoffAlerted,omitempty"`
	CreatedAt           string `json:"createdAt"`
	UpdatedAt           string `json:"updatedAt"`
}

type ScheduledRun struct {
	ID             string `json:"id"`
	TaskID         string `json:"taskId"`
	OccurrenceKey  string `json:"occurrenceKey"`
	ScheduledAt    string `json:"scheduledAt"`
	TaskName       string `json:"taskName"`
	Kind           string `json:"kind"`
	Payload        string `json:"payload"`
	Status         string `json:"status"`
	JobID          int64  `json:"jobId"`
	StartedAt      string `json:"startedAt,omitempty"`
	FinishedAt     string `json:"finishedAt,omitempty"`
	Error          string `json:"error,omitempty"`
	OutputSummary  string `json:"outputSummary,omitempty"`
	DeliveryStatus string `json:"deliveryStatus"`
	CreatedAt      string `json:"createdAt"`
	UpdatedAt      string `json:"updatedAt"`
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

const currentSchemaVersion = 3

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
		version = 2
	}
	if version < 3 {
		if err := s.migrateV3(); err != nil {
			return err
		}
		version = 3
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

func (s *Store) migrateV3() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	const v2JobColumns = "id,update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,answer,files,usage,progress_message_id,delivered,status,error,created_at,updated_at,delivery_text_parts,delivery_rich_parts,delivery_rich_documents_sent,delivery_files_sent,steer_confirmed,recovery_provider,recovery_model,recovery_account_id,recovery_cursor,recovery_count,delivery_attempts,delivery_retry_at,delivery_error"
	createJobsV3 := `CREATE TABLE jobs_v3 (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		update_id INTEGER UNIQUE,
		chat_id INTEGER NOT NULL,
		message_id INTEGER NOT NULL,
		text TEXT NOT NULL,
		kind TEXT NOT NULL DEFAULT 'provider_turn' CHECK(kind IN ('provider_turn','reminder_delivery')),
		source TEXT NOT NULL DEFAULT 'telegram' CHECK(source IN ('telegram','schedule','webhook')),
		source_key TEXT NOT NULL UNIQUE,
		schedule_run_id INTEGER NOT NULL DEFAULT 0,
		isolated INTEGER NOT NULL DEFAULT 0,
		task_id TEXT NOT NULL DEFAULT '',
		task_name TEXT NOT NULL DEFAULT '',
		model_override TEXT NOT NULL DEFAULT '',
		silent_if_empty INTEGER NOT NULL DEFAULT 0,
		remember_last_run INTEGER NOT NULL DEFAULT 0,
		images TEXT NOT NULL DEFAULT '[]',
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
	if _, err := tx.Exec(createJobsV3); err != nil {
		return fmt.Errorf("create jobs v3 table: %w", err)
	}
	if _, err := tx.Exec("INSERT INTO jobs_v3 (" + v2JobColumns + ") SELECT " + v2JobColumns + " FROM jobs"); err != nil {
		return fmt.Errorf("copy jobs to v3 table: %w", err)
	}
	if _, err := tx.Exec("DROP TABLE jobs; ALTER TABLE jobs_v3 RENAME TO jobs; CREATE INDEX IF NOT EXISTS jobs_status_id ON jobs(status, id);"); err != nil {
		return fmt.Errorf("finalize jobs v3 table: %w", err)
	}

	const v2RunColumns = "id,task_id,occurrence_key,scheduled_at,task_name,kind,payload,status,job_id,started_at,finished_at,error,delivery_status,created_at,updated_at"
	createRunsV3 := `CREATE TABLE scheduled_runs_v3 (
		id TEXT PRIMARY KEY,
		task_id TEXT NOT NULL,
		occurrence_key TEXT NOT NULL,
		scheduled_at TEXT NOT NULL,
		task_name TEXT NOT NULL,
		kind TEXT NOT NULL,
		payload TEXT NOT NULL,
		status TEXT NOT NULL CHECK(status IN ('queued','running','completed','failed','cancelled','skipped','interrupted','missed','silent')),
		job_id INTEGER NOT NULL DEFAULT 0,
		started_at TEXT NOT NULL DEFAULT '',
		finished_at TEXT NOT NULL DEFAULT '',
		error TEXT NOT NULL DEFAULT '',
		output_summary TEXT NOT NULL DEFAULT '',
		delivery_status TEXT NOT NULL DEFAULT 'pending',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		UNIQUE(task_id, occurrence_key)
	)`
	if _, err := tx.Exec(createRunsV3); err != nil {
		return fmt.Errorf("create scheduled_runs v3 table: %w", err)
	}
	if _, err := tx.Exec("INSERT INTO scheduled_runs_v3 (" + v2RunColumns + ") SELECT " + v2RunColumns + " FROM scheduled_runs"); err != nil {
		return fmt.Errorf("copy scheduled_runs to v3 table: %w", err)
	}
	if _, err := tx.Exec("DROP TABLE scheduled_runs; ALTER TABLE scheduled_runs_v3 RENAME TO scheduled_runs; CREATE INDEX IF NOT EXISTS scheduled_runs_task_created ON scheduled_runs(task_id, created_at DESC); CREATE INDEX IF NOT EXISTS scheduled_runs_job_id ON scheduled_runs(job_id);"); err != nil {
		return fmt.Errorf("finalize scheduled_runs v3 table: %w", err)
	}

	extraTables := `
		CREATE TABLE IF NOT EXISTS profile_revisions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			kind TEXT NOT NULL CHECK(kind IN ('soul','memory')),
			content TEXT NOT NULL,
			actor TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS profile_revisions_kind_id ON profile_revisions(kind, id DESC);
		CREATE TABLE IF NOT EXISTS webhooks (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			secret TEXT NOT NULL,
			prompt_template TEXT NOT NULL,
			model TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL,
			last_triggered_at TEXT NOT NULL DEFAULT '',
			trigger_count INTEGER NOT NULL DEFAULT 0
		);
		CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(content, content='messages', content_rowid='id', tokenize='trigram');
		CREATE TRIGGER IF NOT EXISTS messages_ai AFTER INSERT ON messages BEGIN
			INSERT INTO messages_fts(rowid, content) VALUES (new.id, new.content);
		END;
		CREATE TRIGGER IF NOT EXISTS messages_ad AFTER DELETE ON messages BEGIN
			INSERT INTO messages_fts(messages_fts, rowid, content) VALUES('delete', old.id, old.content);
		END;
		CREATE TRIGGER IF NOT EXISTS messages_au AFTER UPDATE ON messages BEGIN
			INSERT INTO messages_fts(messages_fts, rowid, content) VALUES('delete', old.id, old.content);
			INSERT INTO messages_fts(rowid, content) VALUES (new.id, new.content);
		END;
		INSERT INTO messages_fts(messages_fts) VALUES('rebuild');
	`
	if _, err := tx.Exec(extraTables); err != nil {
		return fmt.Errorf("create v3 extra tables and fts: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	for _, col := range []struct{ name, definition string }{
		{"model", "TEXT NOT NULL DEFAULT ''"},
		{"precheck_cmd", "TEXT NOT NULL DEFAULT ''"},
		{"silent_if_empty", "INTEGER NOT NULL DEFAULT 0"},
		{"isolated_session", "INTEGER NOT NULL DEFAULT 1"},
		{"remember_last_run", "INTEGER NOT NULL DEFAULT 0"},
		{"last_report", "TEXT NOT NULL DEFAULT ''"},
		{"catch_up_max_minutes", "INTEGER NOT NULL DEFAULT 720"},
		{"consecutive_failures", "INTEGER NOT NULL DEFAULT 0"},
		{"backoff_until", "TEXT NOT NULL DEFAULT ''"},
		{"backoff_alerted", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := s.ensureColumn("scheduled_tasks", col.name, col.definition); err != nil {
			return err
		}
	}
	_, err = s.db.Exec("PRAGMA user_version = 3")
	return err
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
	return s.EnqueueWithImages(ctx, updateID, chatID, messageID, text, nil)
}

func (s *Store) EnqueueWithImages(ctx context.Context, updateID int64, chatID int64, messageID int, text string, images []ImageAttachment) (Job, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, false, err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	sourceKey := "telegram:" + strconv.FormatInt(updateID, 10)
	imagesJSON := "[]"
	if len(images) > 0 {
		encoded, marshalErr := json.Marshal(images)
		if marshalErr != nil {
			return Job{}, false, marshalErr
		}
		imagesJSON = string(encoded)
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO jobs(update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,images,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(source_key) DO NOTHING", updateID, chatID, messageID, text, "provider_turn", "telegram", sourceKey, 0, imagesJSON, "queued", now, now)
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
		var rawImages string
		err := tx.QueryRowContext(ctx, "SELECT id,update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,isolated,task_id,task_name,model_override,silent_if_empty,remember_last_run,images,status,created_at FROM jobs WHERE source_key=?", sourceKey).Scan(&job.ID, &uid, &job.ChatID, &job.MessageID, &job.Text, &job.Kind, &job.Source, &job.SourceKey, &job.ScheduleRunID, &job.Isolated, &job.TaskID, &job.TaskName, &job.ModelOverride, &job.SilentIfEmpty, &job.RememberLastRun, &rawImages, &job.Status, &job.CreatedAt)
		job.UpdateID = uid.Int64
		_ = json.Unmarshal([]byte(rawImages), &job.Images)
		return job, false, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO messages(role,content,created_at,update_id) VALUES(?,?,?,?)", "user", text, now, updateID); err != nil {
		return Job{}, false, fmt.Errorf("persist user message: %w", err)
	}
	var job Job
	var uid sql.NullInt64
	var rawImages string
	err = tx.QueryRowContext(ctx, "SELECT id,update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,isolated,task_id,task_name,model_override,silent_if_empty,remember_last_run,images,status,created_at FROM jobs WHERE source_key=?", sourceKey).Scan(&job.ID, &uid, &job.ChatID, &job.MessageID, &job.Text, &job.Kind, &job.Source, &job.SourceKey, &job.ScheduleRunID, &job.Isolated, &job.TaskID, &job.TaskName, &job.ModelOverride, &job.SilentIfEmpty, &job.RememberLastRun, &rawImages, &job.Status, &job.CreatedAt)
	if err != nil {
		return Job{}, false, err
	}
	job.UpdateID = uid.Int64
	_ = json.Unmarshal([]byte(rawImages), &job.Images)
	if err := tx.Commit(); err != nil {
		return Job{}, false, err
	}
	return job, true, nil
}

func (s *Store) GetJob(ctx context.Context, id int64) (Job, bool, error) {
	var job Job
	var uid sql.NullInt64
	var rawImages string
	var rawUsage string
	err := s.db.QueryRowContext(ctx, "SELECT id,update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,isolated,task_id,task_name,model_override,silent_if_empty,remember_last_run,images,status,answer,recovery_provider,recovery_model,usage,created_at FROM jobs WHERE id=?", id).
		Scan(&job.ID, &uid, &job.ChatID, &job.MessageID, &job.Text, &job.Kind, &job.Source, &job.SourceKey, &job.ScheduleRunID, &job.Isolated, &job.TaskID, &job.TaskName, &job.ModelOverride, &job.SilentIfEmpty, &job.RememberLastRun, &rawImages, &job.Status, &job.Answer, &job.RecoveryProvider, &job.RecoveryModel, &rawUsage, &job.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	job.UpdateID = uid.Int64
	_ = json.Unmarshal([]byte(rawImages), &job.Images)
	if rawUsage != "" {
		job.Usage = json.RawMessage(rawUsage)
	}
	return job, true, nil
}

// EnqueueRetryJob creates a new queued turn copying the original job's prompt and images
// without duplicating the user message row in the conversation transcript.
func (s *Store) EnqueueRetryJob(ctx context.Context, originalJobID int64) (Job, error) {
	orig, found, err := s.GetJob(ctx, originalJobID)
	if err != nil {
		return Job{}, err
	}
	if !found {
		return Job{}, os.ErrNotExist
	}
	if orig.Kind != "provider_turn" {
		return Job{}, errors.New("only provider turn jobs can be retried")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	sourceKey := fmt.Sprintf("retry:%d:%d", originalJobID, time.Now().UTC().UnixNano())
	imagesJSON := "[]"
	if len(orig.Images) > 0 {
		encoded, marshalErr := json.Marshal(orig.Images)
		if marshalErr != nil {
			return Job{}, marshalErr
		}
		imagesJSON = string(encoded)
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO jobs(update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,isolated,task_id,task_name,model_override,silent_if_empty,remember_last_run,images,status,created_at,updated_at) VALUES(NULL,?,?,?,'provider_turn','telegram',?,0,?,?,?,?,0,0,?,'queued',?,?)`,
		orig.ChatID, orig.MessageID, orig.Text, sourceKey, orig.Isolated, orig.TaskID, orig.TaskName, orig.ModelOverride, imagesJSON, now, now,
	)
	if err != nil {
		return Job{}, fmt.Errorf("enqueue retry job: %w", err)
	}
	jobID, err := res.LastInsertId()
	if err != nil {
		return Job{}, err
	}
	return Job{
		ID:            jobID,
		ChatID:        orig.ChatID,
		MessageID:     orig.MessageID,
		Text:          orig.Text,
		Kind:          "provider_turn",
		Source:        "telegram",
		SourceKey:     sourceKey,
		Isolated:      orig.Isolated,
		TaskID:        orig.TaskID,
		TaskName:      orig.TaskName,
		ModelOverride: orig.ModelOverride,
		Images:        orig.Images,
		Status:        "queued",
		CreatedAt:     now,
	}, nil
}

func (s *Store) QueuedJobs(ctx context.Context) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id,update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,isolated,task_id,task_name,model_override,silent_if_empty,remember_last_run,images,status,answer,files,usage,progress_message_id,delivered,delivery_text_parts,delivery_rich_parts,delivery_rich_documents_sent,delivery_files_sent,recovery_provider,recovery_model,recovery_account_id,recovery_cursor,recovery_count,created_at FROM jobs WHERE status='queued' AND kind='provider_turn' ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []Job
	for rows.Next() {
		var job Job
		var uid sql.NullInt64
		var rawImages string
		var files string
		var usage string
		var cursor string
		if err := rows.Scan(&job.ID, &uid, &job.ChatID, &job.MessageID, &job.Text, &job.Kind, &job.Source, &job.SourceKey, &job.ScheduleRunID, &job.Isolated, &job.TaskID, &job.TaskName, &job.ModelOverride, &job.SilentIfEmpty, &job.RememberLastRun, &rawImages, &job.Status, &job.Answer, &files, &usage, &job.ProgressMessageID, &job.Delivered, &job.DeliveryTextParts, &job.DeliveryRichParts, &job.DeliveryRichDocumentsSent, &job.DeliveryFilesSent, &job.RecoveryProvider, &job.RecoveryModel, &job.RecoveryAccountID, &cursor, &job.RecoveryCount, &job.CreatedAt); err != nil {
			return nil, err
		}
		job.UpdateID = uid.Int64
		job.Usage = json.RawMessage(usage)
		if cursor != "" {
			job.RecoveryCursor = json.RawMessage(cursor)
		}
		if rawImages != "" {
			_ = json.Unmarshal([]byte(rawImages), &job.Images)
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
	query := "SELECT id,update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,isolated,task_id,task_name,model_override,silent_if_empty,remember_last_run,status,answer,files,usage,progress_message_id,delivered,delivery_text_parts,delivery_rich_parts,delivery_rich_documents_sent,delivery_files_sent,delivery_attempts,delivery_retry_at,delivery_error,created_at FROM jobs WHERE status IN ('completed','failed','cancelled') AND delivered=0 AND answer<>''"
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
		if err := rows.Scan(&job.ID, &uid, &job.ChatID, &job.MessageID, &job.Text, &job.Kind, &job.Source, &job.SourceKey, &job.ScheduleRunID, &job.Isolated, &job.TaskID, &job.TaskName, &job.ModelOverride, &job.SilentIfEmpty, &job.RememberLastRun, &job.Status, &job.Answer, &files, &usage, &job.ProgressMessageID, &job.Delivered, &job.DeliveryTextParts, &job.DeliveryRichParts, &job.DeliveryRichDocumentsSent, &job.DeliveryFilesSent, &job.DeliveryAttempts, &job.DeliveryRetryAt, &job.DeliveryError, &job.CreatedAt); err != nil {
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
	rows, err := tx.QueryContext(ctx, "SELECT id,update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,isolated,task_id,task_name,model_override,silent_if_empty,remember_last_run,images,status,progress_message_id,recovery_provider,recovery_model,recovery_account_id,recovery_cursor,recovery_count FROM jobs WHERE status='running' ORDER BY id")
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var job Job
		var uid sql.NullInt64
		var rawImages string
		var cursor string
		if err := rows.Scan(&job.ID, &uid, &job.ChatID, &job.MessageID, &job.Text, &job.Kind, &job.Source, &job.SourceKey, &job.ScheduleRunID, &job.Isolated, &job.TaskID, &job.TaskName, &job.ModelOverride, &job.SilentIfEmpty, &job.RememberLastRun, &rawImages, &job.Status, &job.ProgressMessageID, &job.RecoveryProvider, &job.RecoveryModel, &job.RecoveryAccountID, &cursor, &job.RecoveryCount); err != nil {
			rows.Close()
			return nil, nil, err
		}
		job.UpdateID = uid.Int64
		if rawImages != "" {
			_ = json.Unmarshal([]byte(rawImages), &job.Images)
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
	var isolated bool
	if err := tx.QueryRowContext(ctx, "SELECT isolated FROM jobs WHERE id=?", id).Scan(&isolated); err != nil {
		return err
	}
	// Only persist completed non-isolated assistant replies into conversation history so
	// failure/cancellation messages and isolated scheduled/webhook runs never pollute main context.
	if status == "completed" && answer != "" && !isolated {
		if _, err := tx.ExecContext(ctx, "INSERT INTO messages(role,content,created_at,update_id) VALUES(?,?,?,NULL)", "assistant", answer, now); err != nil {
			return err
		}
	}
	if status == "completed" && cursorKey != "" && len(cursor) > 0 && !isolated {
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
	summary := truncateHeadRunes(strings.TrimSpace(answer), 2000)
	if _, err := tx.ExecContext(ctx, "UPDATE jobs SET status=?,error=?,answer=?,files=?,usage=?,delivered=0,delivery_text_parts=0,delivery_rich_parts=0,delivery_rich_documents_sent=0,delivery_files_sent=0,delivery_attempts=0,delivery_retry_at='',delivery_error='',updated_at=? WHERE id=?", status, failure, answer, string(filesJSON), string(usage), now, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE scheduled_runs SET status=?,finished_at=?,error=?,output_summary=?,updated_at=? WHERE job_id=?", status, now, failure, summary, now, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) MarkJobSilent(ctx context.Context, jobID int64, taskID, summary string, usage json.RawMessage) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if len(usage) == 0 {
		usage = json.RawMessage("null")
	}
	if !json.Valid(usage) {
		usage = json.RawMessage("null")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE jobs SET status='completed',error='',answer='',usage=?,delivered=1,updated_at=? WHERE id=?", string(usage), now, jobID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE scheduled_runs SET status='silent',delivery_status='silent',finished_at=?,output_summary=?,updated_at=? WHERE job_id=?", now, truncateHeadRunes(strings.TrimSpace(summary), 2000), now, jobID); err != nil {
		return err
	}
	if taskID != "" {
		if _, err := tx.ExecContext(ctx, "UPDATE scheduled_tasks SET consecutive_failures=0,backoff_until='',backoff_alerted=0,updated_at=? WHERE id=?", now, taskID); err != nil {
			return err
		}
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

func (s *Store) UsageDayAndMonth(ctx context.Context, now time.Time) (day UsageTotals, month UsageTotals, err error) {
	now = now.UTC()
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	rows, err := s.db.QueryContext(ctx, "SELECT usage, created_at FROM jobs WHERE usage <> 'null' AND usage <> ''")
	if err != nil {
		return day, month, err
	}
	defer rows.Close()
	for rows.Next() {
		var rawUsage, createdAt string
		if err := rows.Scan(&rawUsage, &createdAt); err != nil {
			return day, month, err
		}
		ts, parseErr := time.Parse(time.RFC3339Nano, createdAt)
		if parseErr != nil {
			continue
		}
		ts = ts.UTC()
		if ts.Before(monthStart) {
			continue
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
		month.Turns++
		month.InputTokens += u.InputTokens
		month.CachedInputTokens += u.CachedInputTokens
		month.CacheWriteTokens += u.CacheWriteTokens
		month.OutputTokens += u.OutputTokens
		month.ReasoningTokens += u.ReasoningTokens
		month.Cost += u.Cost
		if month.Currency == "" && u.Currency != "" {
			month.Currency = u.Currency
		}
		if !ts.Before(dayStart) {
			day.Turns++
			day.InputTokens += u.InputTokens
			day.CachedInputTokens += u.CachedInputTokens
			day.CacheWriteTokens += u.CacheWriteTokens
			day.OutputTokens += u.OutputTokens
			day.ReasoningTokens += u.ReasoningTokens
			day.Cost += u.Cost
			if day.Currency == "" && u.Currency != "" {
				day.Currency = u.Currency
			}
		}
	}
	return day, month, rows.Err()
}

func (s *Store) SearchMessages(ctx context.Context, query string, limit int) ([]MessageSearchResult, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return []MessageSearchResult{}, nil
	}
	if limit <= 0 {
		limit = 30
	}
	if limit > 100 {
		limit = 100
	}
	var rows *sql.Rows
	var err error
	if len([]rune(trimmed)) >= 3 {
		escaped := `"` + strings.ReplaceAll(trimmed, `"`, `""`) + `"`
		rows, err = s.db.QueryContext(ctx,
			`SELECT m.id, m.role, m.content, snippet(messages_fts, 0, '[', ']', '...', 24), m.created_at
			 FROM messages_fts
			 JOIN messages m ON m.id = messages_fts.rowid
			 WHERE messages_fts MATCH ?
			 ORDER BY m.id DESC
			 LIMIT ?`,
			escaped, limit,
		)
	} else {
		pattern := "%" + escapeLike(trimmed) + "%"
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, role, content, content, created_at
			 FROM messages
			 WHERE content LIKE ? ESCAPE '\'
			 ORDER BY id DESC
			 LIMIT ?`,
			pattern, limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	results := make([]MessageSearchResult, 0)
	for rows.Next() {
		var r MessageSearchResult
		var created string
		if err := rows.Scan(&r.ID, &r.Role, &r.Content, &r.Snippet, &created); err != nil {
			return nil, err
		}
		if t, parseErr := time.Parse(time.RFC3339Nano, created); parseErr == nil {
			r.CreatedAt = t
		}
		if len([]rune(trimmed)) < 3 {
			r.Snippet = truncateHeadRunes(r.Snippet, 220)
		}
		results = append(results, r)
	}
	return results, rows.Err()
}

func escapeLike(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `%`, `\%`)
	value = strings.ReplaceAll(value, `_`, `\_`)
	return value
}

func (s *Store) SaveProfileRevision(ctx context.Context, kind, content, actor string) (int64, error) {
	if kind != "soul" && kind != "memory" {
		return 0, fmt.Errorf("invalid revision kind %q", kind)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var latestID int64
	var latestContent string
	err = tx.QueryRowContext(ctx, `SELECT id, content FROM profile_revisions WHERE kind=? ORDER BY id DESC LIMIT 1`, kind).Scan(&latestID, &latestContent)
	if err == nil && latestContent == content {
		return latestID, tx.Commit()
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx, `INSERT INTO profile_revisions(kind, content, actor, created_at) VALUES(?,?,?,?)`, kind, content, actor, now)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM profile_revisions WHERE kind=? AND id NOT IN (SELECT id FROM profile_revisions WHERE kind=? ORDER BY id DESC LIMIT 30)`,
		kind, kind,
	); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

func (s *Store) ListProfileRevisions(ctx context.Context, kind string, limit int) ([]ProfileRevision, error) {
	if limit <= 0 {
		limit = 30
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, kind, content, actor, created_at FROM profile_revisions WHERE kind=? ORDER BY id DESC LIMIT ?`,
		kind, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ProfileRevision, 0)
	for rows.Next() {
		var rev ProfileRevision
		if err := rows.Scan(&rev.ID, &rev.Kind, &rev.Content, &rev.Actor, &rev.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, rev)
	}
	return out, rows.Err()
}

func (s *Store) GetProfileRevision(ctx context.Context, id int64) (ProfileRevision, bool, error) {
	var rev ProfileRevision
	err := s.db.QueryRowContext(ctx,
		`SELECT id, kind, content, actor, created_at FROM profile_revisions WHERE id=?`, id,
	).Scan(&rev.ID, &rev.Kind, &rev.Content, &rev.Actor, &rev.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ProfileRevision{}, false, nil
	}
	return rev, err == nil, err
}

func (s *Store) CreateWebhook(ctx context.Context, hook Webhook) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if hook.CreatedAt == "" {
		hook.CreatedAt = now
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO webhooks(id, name, secret, prompt_template, model, enabled, created_at, last_triggered_at, trigger_count) VALUES(?,?,?,?,?,?,?,'',0)`,
		hook.ID, hook.Name, hook.Secret, hook.PromptTemplate, hook.Model, hook.Enabled, hook.CreatedAt,
	)
	return err
}

func (s *Store) GetWebhook(ctx context.Context, id string) (Webhook, bool, error) {
	var h Webhook
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, secret, prompt_template, model, enabled, created_at, last_triggered_at, trigger_count FROM webhooks WHERE id=?`, id,
	).Scan(&h.ID, &h.Name, &h.Secret, &h.PromptTemplate, &h.Model, &h.Enabled, &h.CreatedAt, &h.LastTriggeredAt, &h.TriggerCount)
	if errors.Is(err, sql.ErrNoRows) {
		return Webhook{}, false, nil
	}
	return h, err == nil, err
}

func (s *Store) ListWebhooks(ctx context.Context) ([]Webhook, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, prompt_template, model, enabled, created_at, last_triggered_at, trigger_count FROM webhooks ORDER BY created_at DESC, id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Webhook, 0)
	for rows.Next() {
		var h Webhook
		if err := rows.Scan(&h.ID, &h.Name, &h.PromptTemplate, &h.Model, &h.Enabled, &h.CreatedAt, &h.LastTriggeredAt, &h.TriggerCount); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *Store) DeleteWebhook(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM webhooks WHERE id=?`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Store) EnqueueWebhookJob(ctx context.Context, hook Webhook, chatID int64, sourceKey, prompt string) (Job, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO jobs(update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,isolated,task_id,task_name,model_override,silent_if_empty,remember_last_run,images,answer,files,usage,delivered,status,created_at,updated_at) VALUES(NULL,?,0,?,'provider_turn','webhook',?,0,1,?,?,?,0,0,'[]','','[]','null',0,'queued',?,?)`,
		chatID, prompt, sourceKey, hook.ID, hook.Name, hook.Model, now, now,
	)
	if err != nil {
		return Job{}, err
	}
	jobID, err := res.LastInsertId()
	if err != nil {
		return Job{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE webhooks SET last_triggered_at=?, trigger_count=trigger_count+1 WHERE id=?`, now, hook.ID); err != nil {
		return Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return Job{}, err
	}
	return Job{
		ID:            jobID,
		ChatID:        chatID,
		Text:          prompt,
		Kind:          "provider_turn",
		Source:        "webhook",
		SourceKey:     sourceKey,
		Isolated:      true,
		TaskID:        hook.ID,
		TaskName:      hook.Name,
		ModelOverride: hook.Model,
		Status:        "queued",
		CreatedAt:     now,
	}, nil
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

const scheduledTaskCols = `id,name,kind,payload,schedule_kind,schedule_spec,timezone,next_run_at,enabled,misfire_policy,overlap_policy,model,precheck_cmd,silent_if_empty,isolated_session,remember_last_run,last_report,catch_up_max_minutes,consecutive_failures,backoff_until,backoff_alerted,created_at,updated_at`

func scanScheduledTask(scanner interface{ Scan(...any) error }) (ScheduledTask, error) {
	var task ScheduledTask
	err := scanner.Scan(
		&task.ID, &task.Name, &task.Kind, &task.Payload, &task.ScheduleKind, &task.ScheduleSpec, &task.Timezone,
		&task.NextRunAt, &task.Enabled, &task.MisfirePolicy, &task.OverlapPolicy,
		&task.Model, &task.PrecheckCmd, &task.SilentIfEmpty, &task.IsolatedSession, &task.RememberLastRun,
		&task.LastReport, &task.CatchUpMaxMinutes, &task.ConsecutiveFailures, &task.BackoffUntil, &task.BackoffAlerted,
		&task.CreatedAt, &task.UpdatedAt,
	)
	return task, err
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
	if task.CatchUpMaxMinutes <= 0 {
		task.CatchUpMaxMinutes = 720
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO scheduled_tasks(id,name,kind,payload,schedule_kind,schedule_spec,timezone,next_run_at,enabled,misfire_policy,overlap_policy,model,precheck_cmd,silent_if_empty,isolated_session,remember_last_run,last_report,catch_up_max_minutes,consecutive_failures,backoff_until,backoff_alerted,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0,'',0,?,?)`,
		task.ID, task.Name, task.Kind, task.Payload, task.ScheduleKind, task.ScheduleSpec, task.Timezone, task.NextRunAt, task.Enabled, task.MisfirePolicy, task.OverlapPolicy,
		task.Model, task.PrecheckCmd, task.SilentIfEmpty, task.IsolatedSession, task.RememberLastRun, task.LastReport, task.CatchUpMaxMinutes,
		task.CreatedAt, task.UpdatedAt,
	)
	return err
}

func (s *Store) GetScheduledTask(ctx context.Context, id string) (ScheduledTask, bool, error) {
	task, err := scanScheduledTask(s.db.QueryRowContext(ctx,
		`SELECT `+scheduledTaskCols+` FROM scheduled_tasks WHERE id=?`, id,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return ScheduledTask{}, false, nil
	}
	return task, err == nil, err
}

func (s *Store) ListScheduledTasks(ctx context.Context) ([]ScheduledTask, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+scheduledTaskCols+` FROM scheduled_tasks ORDER BY enabled DESC, next_run_at ASC, id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []ScheduledTask
	for rows.Next() {
		task, err := scanScheduledTask(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	return tasks, rows.Err()
}

func (s *Store) DueScheduledTasks(ctx context.Context, now time.Time) ([]ScheduledTask, error) {
	cutoff := now.UTC().Format("2006-01-02T15:04:05.000000000Z")
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+scheduledTaskCols+` FROM scheduled_tasks WHERE enabled=1 AND next_run_at<>'' AND next_run_at<=? AND (backoff_until='' OR backoff_until<=?) ORDER BY next_run_at ASC, CASE WHEN kind='reminder' THEN 0 ELSE 1 END ASC, id ASC`,
		cutoff, cutoff,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []ScheduledTask
	for rows.Next() {
		task, err := scanScheduledTask(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	return tasks, rows.Err()
}

func (s *Store) NextScheduledWake(ctx context.Context) (time.Time, bool, error) {
	var raw string
	err := s.db.QueryRowContext(ctx,
		`SELECT CASE WHEN backoff_until<>'' AND backoff_until>next_run_at THEN backoff_until ELSE next_run_at END AS wake_at
		 FROM scheduled_tasks
		 WHERE enabled=1 AND next_run_at<>''
		 ORDER BY wake_at ASC LIMIT 1`,
	).Scan(&raw)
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
	if enabled {
		if nextRunAt != "" {
			result, err = s.db.ExecContext(ctx, `UPDATE scheduled_tasks SET enabled=1,next_run_at=?,consecutive_failures=0,backoff_until='',backoff_alerted=0,updated_at=? WHERE id=?`, nextRunAt, now, id)
		} else {
			result, err = s.db.ExecContext(ctx, `UPDATE scheduled_tasks SET enabled=1,consecutive_failures=0,backoff_until='',backoff_alerted=0,updated_at=? WHERE id=?`, now, id)
		}
	} else {
		if nextRunAt != "" {
			result, err = s.db.ExecContext(ctx, `UPDATE scheduled_tasks SET enabled=0,next_run_at=?,updated_at=? WHERE id=?`, nextRunAt, now, id)
		} else {
			result, err = s.db.ExecContext(ctx, `UPDATE scheduled_tasks SET enabled=0,updated_at=? WHERE id=?`, now, id)
		}
	}
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func (s *Store) RecordScheduledTaskOutcome(ctx context.Context, taskID string, succeeded bool, report string, now time.Time) (consecutiveFailures int, backoffUntil string, shouldAlert bool, err error) {
	nowStr := now.UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, "", false, err
	}
	defer tx.Rollback()
	if succeeded {
		trimmed := truncateHeadRunes(strings.TrimSpace(report), 2000)
		if trimmed != "" {
			_, err = tx.ExecContext(ctx, `UPDATE scheduled_tasks SET consecutive_failures=0,backoff_until='',backoff_alerted=0,last_report=?,updated_at=? WHERE id=?`, trimmed, nowStr, taskID)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE scheduled_tasks SET consecutive_failures=0,backoff_until='',backoff_alerted=0,updated_at=? WHERE id=?`, nowStr, taskID)
		}
		if err != nil {
			return 0, "", false, err
		}
		return 0, "", false, tx.Commit()
	}
	var current int
	var alerted bool
	if err := tx.QueryRowContext(ctx, `SELECT consecutive_failures, backoff_alerted FROM scheduled_tasks WHERE id=?`, taskID).Scan(&current, &alerted); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, "", false, nil
		}
		return 0, "", false, err
	}
	consecutiveFailures = current + 1
	newAlerted := alerted
	if consecutiveFailures == 3 {
		backoffUntil = now.UTC().Add(time.Hour).Format(time.RFC3339Nano)
		if !alerted {
			shouldAlert = true
			newAlerted = true
		}
	} else if consecutiveFailures >= 4 {
		backoffUntil = now.UTC().Add(4 * time.Hour).Format(time.RFC3339Nano)
		if !alerted {
			shouldAlert = true
			newAlerted = true
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE scheduled_tasks SET consecutive_failures=?,backoff_until=?,backoff_alerted=?,updated_at=? WHERE id=?`, consecutiveFailures, backoffUntil, newAlerted, nowStr, taskID); err != nil {
		return 0, "", false, err
	}
	return consecutiveFailures, backoffUntil, shouldAlert, tx.Commit()
}

func (s *Store) RecordMissedScheduledRun(ctx context.Context, taskID, occurrenceKey string, scheduledAt time.Time, nextRunAt string, disableAfter bool, runID, reason string) error {
	return s.recordSyntheticScheduledRun(ctx, taskID, occurrenceKey, scheduledAt, nextRunAt, disableAfter, runID, "missed", "missed", reason, "")
}

func (s *Store) RecordSilentScheduledRun(ctx context.Context, taskID, occurrenceKey string, scheduledAt time.Time, nextRunAt string, disableAfter bool, runID, summary string) error {
	return s.recordSyntheticScheduledRun(ctx, taskID, occurrenceKey, scheduledAt, nextRunAt, disableAfter, runID, "silent", "silent", "", summary)
}

func (s *Store) RecordFailedPrecheckRun(ctx context.Context, taskID, occurrenceKey string, scheduledAt time.Time, nextRunAt string, disableAfter bool, runID, errMsg string) error {
	return s.recordSyntheticScheduledRun(ctx, taskID, occurrenceKey, scheduledAt, nextRunAt, disableAfter, runID, "failed", "skipped", errMsg, "")
}

func (s *Store) recordSyntheticScheduledRun(ctx context.Context, taskID, occurrenceKey string, scheduledAt time.Time, nextRunAt string, disableAfter bool, runID, status, deliveryStatus, errMsg, summary string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var name, kind, payload string
	if err := tx.QueryRowContext(ctx, `SELECT name,kind,payload FROM scheduled_tasks WHERE id=? AND enabled=1`, taskID).Scan(&name, &kind, &payload); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE scheduled_tasks SET next_run_at=?,enabled=?,updated_at=? WHERE id=?`, nextRunAt, !disableAfter, now, taskID); err != nil {
		return err
	}
	if occurrenceKey == "" {
		return tx.Commit()
	}
	if status == "silent" {
		if _, err := tx.ExecContext(ctx, `UPDATE scheduled_tasks SET consecutive_failures=0,backoff_until='',backoff_alerted=0,updated_at=? WHERE id=?`, now, taskID); err != nil {
			return err
		}
	}
	scheduledAtStr := scheduledAt.UTC().Format("2006-01-02T15:04:05.000000000Z")
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO scheduled_runs(id,task_id,occurrence_key,scheduled_at,task_name,kind,payload,status,job_id,started_at,finished_at,error,output_summary,delivery_status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,0,?,?,?,?,?,?,?) ON CONFLICT(task_id,occurrence_key) DO NOTHING`,
		runID, taskID, occurrenceKey, scheduledAtStr, name, kind, payload, status, now, now, errMsg, truncateHeadRunes(strings.TrimSpace(summary), 2000), deliveryStatus, now, now,
	); err != nil {
		return err
	}
	return tx.Commit()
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
		`SELECT id,task_id,occurrence_key,scheduled_at,task_name,kind,payload,status,job_id,started_at,finished_at,error,output_summary,delivery_status,created_at,updated_at FROM scheduled_runs WHERE task_id=? ORDER BY created_at DESC LIMIT ?`,
		taskID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var runs []ScheduledRun
	for rows.Next() {
		var r ScheduledRun
		if err := rows.Scan(&r.ID, &r.TaskID, &r.OccurrenceKey, &r.ScheduledAt, &r.TaskName, &r.Kind, &r.Payload, &r.Status, &r.JobID, &r.StartedAt, &r.FinishedAt, &r.Error, &r.OutputSummary, &r.DeliveryStatus, &r.CreatedAt, &r.UpdatedAt); err != nil {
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
func (s *Store) TriggerDueScheduledTask(ctx context.Context, taskID, occurrenceKey string, scheduledAt time.Time, chatID int64, nextRunAt string, disableAfter bool, reminderPrefix string, runID string, promptOverrides ...string) (run ScheduledRun, createdJob *Job, skipped bool, err error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return run, nil, false, err
	}
	defer tx.Rollback()

	task, err := scanScheduledTask(tx.QueryRowContext(ctx,
		`SELECT `+scheduledTaskCols+` FROM scheduled_tasks WHERE id=? AND enabled=1`,
		taskID,
	))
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
		prompt := task.Payload
		if len(promptOverrides) > 0 && promptOverrides[0] != "" {
			prompt = promptOverrides[0]
		}
		job = KindJob{kind: "provider_turn", status: "queued", text: prompt, answer: ""}
	}
	isolated := task.Kind == "agent_turn" && task.IsolatedSession
	jobRes, err := tx.ExecContext(ctx,
		`INSERT INTO jobs(update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,isolated,task_id,task_name,model_override,silent_if_empty,remember_last_run,images,answer,files,usage,delivered,status,created_at,updated_at) VALUES(NULL,?,0,?,?,'schedule',?,0,?,?,?,?,?,?,'[]',?,'[]','null',0,?,?,?)`,
		chatID, job.text, job.kind, sourceKey, isolated, task.ID, task.Name, task.Model, task.SilentIfEmpty, task.RememberLastRun, job.answer, job.status, now, now,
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
		ID:              jobID,
		ChatID:          chatID,
		Text:            job.text,
		Kind:            job.kind,
		Source:          "schedule",
		SourceKey:       sourceKey,
		Isolated:        isolated,
		TaskID:          task.ID,
		TaskName:        task.Name,
		ModelOverride:   task.Model,
		SilentIfEmpty:   task.SilentIfEmpty,
		RememberLastRun: task.RememberLastRun,
		Status:          job.status,
		Answer:          job.answer,
		CreatedAt:       now,
	}
	return run, createdJob, false, nil
}

// TriggerScheduledTaskNow enqueues an immediate run of taskID without altering
// its next_run_at schedule, resetting any failure backoff.
func (s *Store) TriggerScheduledTaskNow(ctx context.Context, taskID string, chatID int64, runID string, promptOverride string) (ScheduledRun, *Job, error) {
	nowTime := time.Now().UTC()
	now := nowTime.Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ScheduledRun{}, nil, err
	}
	defer tx.Rollback()

	task, err := scanScheduledTask(tx.QueryRowContext(ctx,
		`SELECT `+scheduledTaskCols+` FROM scheduled_tasks WHERE id=?`,
		taskID,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return ScheduledRun{}, nil, fmt.Errorf("schedule %q not found", taskID)
	}
	if err != nil {
		return ScheduledRun{}, nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE scheduled_tasks SET consecutive_failures=0,backoff_until='',backoff_alerted=0,updated_at=? WHERE id=?`, now, taskID); err != nil {
		return ScheduledRun{}, nil, err
	}

	occurrenceKey := "manual:" + runID
	sourceKey := "schedule:" + runID
	run := ScheduledRun{
		ID: runID, TaskID: taskID, OccurrenceKey: occurrenceKey, ScheduledAt: now,
		TaskName: task.Name, Kind: task.Kind, Payload: task.Payload,
		Status: "queued", DeliveryStatus: "pending", CreatedAt: now, UpdatedAt: now,
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO scheduled_runs(id,task_id,occurrence_key,scheduled_at,task_name,kind,payload,status,job_id,error,delivery_status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,0,'',?,?,?)`,
		run.ID, run.TaskID, run.OccurrenceKey, run.ScheduledAt, run.TaskName, run.Kind, run.Payload, run.Status, run.DeliveryStatus, run.CreatedAt, run.UpdatedAt,
	); err != nil {
		return ScheduledRun{}, nil, err
	}

	var job KindJob
	if task.Kind == "reminder" {
		job = KindJob{kind: "reminder_delivery", status: "completed", text: task.Name, answer: task.Payload}
	} else {
		prompt := task.Payload
		if promptOverride != "" {
			prompt = promptOverride
		}
		job = KindJob{kind: "provider_turn", status: "queued", text: prompt, answer: ""}
	}
	isolated := task.Kind == "agent_turn" && task.IsolatedSession
	jobRes, err := tx.ExecContext(ctx,
		`INSERT INTO jobs(update_id,chat_id,message_id,text,kind,source,source_key,schedule_run_id,isolated,task_id,task_name,model_override,silent_if_empty,remember_last_run,images,answer,files,usage,delivered,status,created_at,updated_at) VALUES(NULL,?,0,?,?,'schedule',?,0,?,?,?,?,?,?,'[]',?,'[]','null',0,?,?,?)`,
		chatID, job.text, job.kind, sourceKey, isolated, task.ID, task.Name, task.Model, task.SilentIfEmpty, task.RememberLastRun, job.answer, job.status, now, now,
	)
	if err != nil {
		return ScheduledRun{}, nil, err
	}
	jobID, err := jobRes.LastInsertId()
	if err != nil {
		return ScheduledRun{}, nil, err
	}
	run.JobID = jobID
	if _, err := tx.ExecContext(ctx, `UPDATE scheduled_runs SET job_id=? WHERE id=?`, jobID, run.ID); err != nil {
		return ScheduledRun{}, nil, err
	}
	if err := tx.Commit(); err != nil {
		return ScheduledRun{}, nil, err
	}
	createdJob := &Job{
		ID:              jobID,
		ChatID:          chatID,
		Text:            job.text,
		Kind:            job.kind,
		Source:          "schedule",
		SourceKey:       sourceKey,
		Isolated:        isolated,
		TaskID:          task.ID,
		TaskName:        task.Name,
		ModelOverride:   task.Model,
		SilentIfEmpty:   task.SilentIfEmpty,
		RememberLastRun: task.RememberLastRun,
		Status:          job.status,
		Answer:          job.answer,
		CreatedAt:       now,
	}
	return run, createdJob, nil
}

type KindJob struct {
	kind, status, text, answer string
}

func (s *Store) Close() error { return s.db.Close() }
