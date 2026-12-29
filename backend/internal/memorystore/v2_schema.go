package memorystore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/wwsheng009/ai-agent-runtime/internal/migrate"
)

func memoryMigrations() []migrate.Migration {
	return []migrate.Migration{
		{
			Version: 1,
			Name:    "memory_v2_core",
			UpSQL: `
CREATE TABLE IF NOT EXISTS memory_entries (
    id                  TEXT PRIMARY KEY,
    scope               TEXT NOT NULL,
    project_key         TEXT NOT NULL DEFAULT '',
    kind                TEXT NOT NULL,
    status              TEXT NOT NULL,
    text                TEXT NOT NULL,
    normalized_text     TEXT NOT NULL,
    tags_json           TEXT NOT NULL DEFAULT '[]',
    confidence          REAL NOT NULL DEFAULT 0.0,
    sensitivity         TEXT NOT NULL DEFAULT 'internal',
    pinned              INTEGER NOT NULL DEFAULT 0,
    retention_class     TEXT NOT NULL DEFAULT 'standard',
    source_kind         TEXT NOT NULL,
    source_session_id   TEXT,
    source_turn_id      TEXT,
    source_refs_json    TEXT NOT NULL DEFAULT '[]',
    content_hash        TEXT NOT NULL,
    supersedes_id       TEXT,
    revision            INTEGER NOT NULL DEFAULT 1,
    created_at          TEXT NOT NULL,
    updated_at          TEXT NOT NULL,
    last_used_at        TEXT,
    use_count           INTEGER NOT NULL DEFAULT 0,
    valid_from          TEXT,
    valid_until         TEXT,
    freshness_status    TEXT NOT NULL DEFAULT 'fresh',
    last_verified_at    TEXT,
    revalidate_after    TEXT,
    stale_reason        TEXT,
    deleted_at          TEXT,
    metadata_json       TEXT NOT NULL DEFAULT '{}'
);

CREATE INDEX IF NOT EXISTS idx_memory_entries_scope_status
  ON memory_entries(scope, project_key, status, updated_at DESC);

CREATE UNIQUE INDEX IF NOT EXISTS idx_memory_entries_active_hash
  ON memory_entries(scope, project_key, content_hash)
  WHERE status IN ('candidate', 'active');

CREATE INDEX IF NOT EXISTS idx_memory_entries_kind
  ON memory_entries(scope, project_key, kind, status);

CREATE INDEX IF NOT EXISTS idx_memory_entries_usage
  ON memory_entries(scope, project_key, status, use_count DESC, last_used_at DESC);

CREATE INDEX IF NOT EXISTS idx_memory_entries_freshness
  ON memory_entries(scope, project_key, freshness_status, revalidate_after);

CREATE TABLE IF NOT EXISTS memory_sources (
    id              TEXT PRIMARY KEY,
    memory_id       TEXT NOT NULL,
    source_kind     TEXT NOT NULL,
    source_id       TEXT NOT NULL,
    session_id      TEXT,
    turn_id         TEXT,
    message_ids_json TEXT NOT NULL DEFAULT '[]',
    artifact_refs_json TEXT NOT NULL DEFAULT '[]',
    fact_refs_json  TEXT NOT NULL DEFAULT '[]',
    knowledge_refs_json TEXT NOT NULL DEFAULT '[]',
    source_hash     TEXT NOT NULL DEFAULT '',
    source_revision INTEGER,
    source_updated_at TEXT,
    source_observed_at TEXT,
    quote           TEXT,
    created_at      TEXT NOT NULL,
    FOREIGN KEY(memory_id) REFERENCES memory_entries(id) ON DELETE CASCADE,
    UNIQUE(memory_id, source_kind, source_id, source_hash)
);

CREATE TABLE IF NOT EXISTS memory_events (
    id          TEXT PRIMARY KEY,
    memory_id   TEXT NOT NULL,
    event_type  TEXT NOT NULL,
    actor       TEXT NOT NULL,
    session_id  TEXT,
    revision    INTEGER NOT NULL,
    payload_json TEXT NOT NULL DEFAULT '{}',
    created_at  TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_memory_events_memory
  ON memory_events(memory_id, created_at DESC);

CREATE TABLE IF NOT EXISTS memory_usage (
    id          TEXT PRIMARY KEY,
    memory_id   TEXT NOT NULL,
    session_id  TEXT NOT NULL,
    turn_id     TEXT,
    message_id  TEXT,
    used_at     TEXT NOT NULL,
    use_kind    TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_memory_usage_memory
  ON memory_usage(memory_id, used_at DESC);

CREATE INDEX IF NOT EXISTS idx_memory_usage_session
  ON memory_usage(session_id, used_at DESC);

CREATE TABLE IF NOT EXISTS memory_suppressions (
    id              TEXT PRIMARY KEY,
    scope           TEXT NOT NULL,
    project_key     TEXT NOT NULL DEFAULT '',
    content_hash    TEXT NOT NULL,
    reason          TEXT NOT NULL,
    source_memory_id TEXT,
    created_at      TEXT NOT NULL,
    expires_at      TEXT,
    metadata_json   TEXT NOT NULL DEFAULT '{}',
    UNIQUE(scope, project_key, content_hash, reason)
);

CREATE INDEX IF NOT EXISTS idx_memory_suppressions_lookup
  ON memory_suppressions(scope, project_key, content_hash, reason);

CREATE TABLE IF NOT EXISTS memory_recall_traces (
    id              TEXT PRIMARY KEY,
    session_id      TEXT NOT NULL,
    turn_id         TEXT,
    project_key     TEXT NOT NULL,
    query_hash      TEXT NOT NULL,
    query_preview   TEXT,
    summary_revision INTEGER,
    candidate_count INTEGER NOT NULL DEFAULT 0,
    filtered_count  INTEGER NOT NULL DEFAULT 0,
    selected_ids_json TEXT NOT NULL DEFAULT '[]',
    dropped_json    TEXT NOT NULL DEFAULT '[]',
    token_estimate  INTEGER NOT NULL DEFAULT 0,
    token_budget    INTEGER NOT NULL DEFAULT 0,
    budget_source   TEXT,
    injected        INTEGER NOT NULL DEFAULT 0,
    created_at      TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_memory_recall_traces_session
  ON memory_recall_traces(session_id, created_at DESC);

CREATE TABLE IF NOT EXISTS memory_jobs (
    id              TEXT PRIMARY KEY,
    kind            TEXT NOT NULL,
    job_key         TEXT NOT NULL,
    scope           TEXT NOT NULL,
    project_key     TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL,
    priority        INTEGER NOT NULL DEFAULT 0,
    worker_id       TEXT,
    lease_until     TEXT,
    attempt         INTEGER NOT NULL DEFAULT 0,
    max_attempts    INTEGER NOT NULL DEFAULT 3,
    retry_at        TEXT,
    started_at      TEXT,
    finished_at     TEXT,
    last_error      TEXT,
    input_watermark TEXT,
    last_success_watermark TEXT,
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL,
    UNIQUE(kind, scope, project_key, job_key)
);

CREATE INDEX IF NOT EXISTS idx_memory_jobs_claim
  ON memory_jobs(status, retry_at, priority DESC, created_at);

CREATE TABLE IF NOT EXISTS memory_summaries (
    id              TEXT PRIMARY KEY,
    scope           TEXT NOT NULL,
    project_key     TEXT NOT NULL DEFAULT '',
    summary_kind    TEXT NOT NULL DEFAULT 'long_term',
    revision        INTEGER NOT NULL,
    status          TEXT NOT NULL,
    freshness_status TEXT NOT NULL DEFAULT 'fresh',
    summary         TEXT NOT NULL,
    summary_tokens  INTEGER NOT NULL DEFAULT 0,
    source_count    INTEGER NOT NULL DEFAULT 0,
    input_watermark TEXT,
    generated_at    TEXT NOT NULL,
    model           TEXT,
    content_hash    TEXT NOT NULL,
    record_ids_json TEXT NOT NULL DEFAULT '[]',
    metadata_json   TEXT NOT NULL DEFAULT '{}',
    UNIQUE(scope, project_key, summary_kind, revision)
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_memory_summaries_active
  ON memory_summaries(scope, project_key, summary_kind)
  WHERE status = 'active';

CREATE TABLE IF NOT EXISTS memory_summary_items (
    summary_id      TEXT NOT NULL,
    memory_id       TEXT NOT NULL,
    rank            INTEGER NOT NULL,
    token_estimate  INTEGER NOT NULL DEFAULT 0,
    included_reason TEXT NOT NULL DEFAULT '',
    PRIMARY KEY(summary_id, memory_id),
    FOREIGN KEY(summary_id) REFERENCES memory_summaries(id) ON DELETE CASCADE,
    FOREIGN KEY(memory_id) REFERENCES memory_entries(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_memory_summary_items_memory
  ON memory_summary_items(memory_id);

CREATE TABLE IF NOT EXISTS memory_session_modes (
    session_id      TEXT PRIMARY KEY,
    scope           TEXT NOT NULL DEFAULT 'project',
    project_key     TEXT NOT NULL DEFAULT '',
    mode            TEXT NOT NULL,
    updated_at      TEXT NOT NULL,
    metadata_json   TEXT NOT NULL DEFAULT '{}'
);

CREATE INDEX IF NOT EXISTS idx_memory_session_modes_project
  ON memory_session_modes(project_key, mode, updated_at DESC);

CREATE TABLE IF NOT EXISTS memory_migration_runs (
    id            TEXT PRIMARY KEY,
    source_path   TEXT NOT NULL,
    source_size   INTEGER NOT NULL DEFAULT 0,
    source_mtime  TEXT,
    scanned       INTEGER NOT NULL DEFAULT 0,
    imported      INTEGER NOT NULL DEFAULT 0,
    skipped       INTEGER NOT NULL DEFAULT 0,
    corrupt       INTEGER NOT NULL DEFAULT 0,
    status        TEXT NOT NULL,
    error         TEXT,
    started_at    TEXT NOT NULL,
    finished_at   TEXT
);
`,
		},
		{
			Version: 2,
			Name:    "memory_v2_session_modes_project_scope",
			UpSQL: `
CREATE TABLE memory_session_modes_v2 (
    project_key     TEXT NOT NULL DEFAULT '',
    session_id      TEXT NOT NULL,
    scope           TEXT NOT NULL DEFAULT 'project',
    mode            TEXT NOT NULL,
    updated_at      TEXT NOT NULL,
    metadata_json   TEXT NOT NULL DEFAULT '{}',
    PRIMARY KEY(project_key, session_id)
);

INSERT OR REPLACE INTO memory_session_modes_v2 (
    project_key, session_id, scope, mode, updated_at, metadata_json
)
SELECT project_key, session_id, scope, mode, updated_at, metadata_json
FROM memory_session_modes;

DROP TABLE memory_session_modes;
ALTER TABLE memory_session_modes_v2 RENAME TO memory_session_modes;

CREATE INDEX IF NOT EXISTS idx_memory_session_modes_project
  ON memory_session_modes(project_key, mode, updated_at DESC);
`,
		},
		{
			Version: 3,
			Name:    "memory_v3_turn_digests",
			UpSQL: `
CREATE TABLE IF NOT EXISTS memory_turn_digests (
    digest_seq      INTEGER PRIMARY KEY AUTOINCREMENT,
    id              TEXT NOT NULL UNIQUE,
    scope           TEXT NOT NULL DEFAULT 'project',
    project_key     TEXT NOT NULL,
    session_id      TEXT NOT NULL,
    turn_id         TEXT NOT NULL,
    trace_id        TEXT,
    parent_session_id TEXT,
    agent_type      TEXT,
    user_message_id TEXT,
    assistant_message_id TEXT,
    user_text       TEXT NOT NULL DEFAULT '',
    assistant_text  TEXT NOT NULL DEFAULT '',
    text_truncated  INTEGER NOT NULL DEFAULT 0,
    outcome         TEXT NOT NULL DEFAULT 'success',
    steps           INTEGER NOT NULL DEFAULT 0,
    usage_json      TEXT NOT NULL DEFAULT '{}',
    metadata_json   TEXT NOT NULL DEFAULT '{}',
    digest_hash     TEXT NOT NULL DEFAULT '',
    digest_revision INTEGER NOT NULL DEFAULT 0,
    status          TEXT NOT NULL DEFAULT 'pending',
    process_job_id  TEXT,
    last_error      TEXT,
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL,
    processed_at    TEXT,
    UNIQUE(project_key, session_id, turn_id)
);

CREATE INDEX IF NOT EXISTS idx_memory_turn_digests_pending
  ON memory_turn_digests(project_key, session_id, status, digest_seq);

CREATE INDEX IF NOT EXISTS idx_memory_turn_digests_session
  ON memory_turn_digests(session_id, digest_seq);

CREATE INDEX IF NOT EXISTS idx_memory_turn_digests_created
  ON memory_turn_digests(created_at);
`,
		},
		{
			Version: 4,
			Name:    "memory_v4_turn_digest_message_seq",
			UpSQL: `
ALTER TABLE memory_turn_digests
  ADD COLUMN message_seq_end INTEGER NOT NULL DEFAULT 0;
`,
		},
		{
			Version: 5,
			Name:    "memory_v5_window_source_identity",
			UpSQL: `
ALTER TABLE memory_sources
  ADD COLUMN source_window TEXT;
`,
		},
		{
			Version: 6,
			Name:    "memory_v6_turn_windows",
			UpSQL: `
ALTER TABLE memory_turn_digests
  ADD COLUMN rollup_status TEXT NOT NULL DEFAULT 'pending';

ALTER TABLE memory_turn_digests
  ADD COLUMN rollup_window_id TEXT;

ALTER TABLE memory_turn_digests
  ADD COLUMN rolled_up_at TEXT;

-- Rows created before rollup existed have already been through the old
-- extraction lifecycle. Mark them skipped so retention is not blocked forever
-- by an L1 window that can no longer be reconstructed.
UPDATE memory_turn_digests
SET rollup_status = 'skipped'
WHERE status IN ('done', 'skipped', 'invalidated', 'failed');

CREATE TABLE IF NOT EXISTS memory_turn_windows (
    window_seq          INTEGER PRIMARY KEY AUTOINCREMENT,
    id                  TEXT NOT NULL UNIQUE,
    scope               TEXT NOT NULL DEFAULT 'project',
    project_key         TEXT NOT NULL,
    session_id          TEXT NOT NULL,
    window_index        INTEGER NOT NULL DEFAULT 0,
    start_digest_seq    INTEGER NOT NULL,
    end_digest_seq      INTEGER NOT NULL,
    start_message_seq   INTEGER NOT NULL DEFAULT 0,
    end_message_seq     INTEGER NOT NULL DEFAULT 0,
    turn_count          INTEGER NOT NULL DEFAULT 0,
    summary_text        TEXT NOT NULL DEFAULT '',
    summary_hash        TEXT NOT NULL DEFAULT '',
    summary_revision    INTEGER NOT NULL DEFAULT 0,
    source_hash         TEXT NOT NULL DEFAULT '',
    source_revision     INTEGER NOT NULL DEFAULT 0,
    status              TEXT NOT NULL DEFAULT 'pending',
    model               TEXT,
    usage_json          TEXT NOT NULL DEFAULT '{}',
    metadata_json       TEXT NOT NULL DEFAULT '{}',
    last_error          TEXT,
    created_at          TEXT NOT NULL,
    updated_at          TEXT NOT NULL,
    processed_at        TEXT,
    UNIQUE(project_key, session_id, start_digest_seq, end_digest_seq)
);

CREATE INDEX IF NOT EXISTS idx_memory_turn_windows_session
  ON memory_turn_windows(project_key, session_id, window_seq);

CREATE INDEX IF NOT EXISTS idx_memory_turn_windows_status
  ON memory_turn_windows(project_key, status, window_seq);

CREATE INDEX IF NOT EXISTS idx_memory_turn_digests_rollup
  ON memory_turn_digests(project_key, session_id, status, rollup_status, digest_seq);
`,
		},
		{
			Version: 7,
			Name:    "memory_v7_project_scoped_audit_usage",
			UpSQL: `
ALTER TABLE memory_events
  ADD COLUMN project_key TEXT NOT NULL DEFAULT '';

ALTER TABLE memory_usage
  ADD COLUMN project_key TEXT NOT NULL DEFAULT '';

-- Backfill the owner project without requiring the source row to survive
-- future tombstone cleanup. Summaries also emit audit events, so resolve both
-- entry and summary ids.
UPDATE memory_events
SET project_key = COALESCE(
    (SELECT project_key FROM memory_entries WHERE id = memory_events.memory_id),
    (SELECT project_key FROM memory_summaries WHERE id = memory_events.memory_id),
    ''
)
WHERE project_key = '';

UPDATE memory_usage
SET project_key = COALESCE(
    (SELECT project_key FROM memory_entries WHERE id = memory_usage.memory_id),
    ''
)
WHERE project_key = '';

CREATE INDEX IF NOT EXISTS idx_memory_events_project_created
  ON memory_events(project_key, created_at);

CREATE INDEX IF NOT EXISTS idx_memory_usage_project_used
  ON memory_usage(project_key, used_at);
`,
		},
		{
			Version: 8,
			Name:    "memory_v8_runtime_metrics",
			UpSQL: `
CREATE TABLE IF NOT EXISTS memory_runtime_metrics (
    project_key TEXT NOT NULL,
    metric      TEXT NOT NULL,
    value       INTEGER NOT NULL DEFAULT 0,
    updated_at  TEXT NOT NULL,
    PRIMARY KEY(project_key, metric)
);
			`,
		},
		{
			Version: 9,
			Name:    "memory_v9_turn_capture_identity",
			UpSQL: `
ALTER TABLE memory_turn_digests
  ADD COLUMN message_seq_start INTEGER NOT NULL DEFAULT 0;
ALTER TABLE memory_turn_digests
  ADD COLUMN capture_receipt_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_turn_digests
  ADD COLUMN source_revision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE memory_turn_digests
  ADD COLUMN range_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_turn_digests
  ADD COLUMN enqueued_at TEXT;

CREATE UNIQUE INDEX IF NOT EXISTS idx_memory_turn_digests_capture_receipt
  ON memory_turn_digests(project_key, capture_receipt_id)
  WHERE capture_receipt_id <> '';
CREATE INDEX IF NOT EXISTS idx_memory_turn_digests_capture_pending
  ON memory_turn_digests(project_key, capture_receipt_id, status);
`,
		},
		{
			Version: 10,
			Name:    "memory_v10_turn_capture_output_receipts",
			UpSQL: `
CREATE TABLE IF NOT EXISTS memory_turn_output_receipts (
    id                  TEXT PRIMARY KEY,
    project_key         TEXT NOT NULL,
    session_id          TEXT NOT NULL,
    turn_id             TEXT NOT NULL,
    capture_receipt_id  TEXT NOT NULL,
    digest_id           TEXT NOT NULL,
    job_id              TEXT NOT NULL UNIQUE,
    source_revision     INTEGER NOT NULL,
    range_hash          TEXT NOT NULL,
    output_hash         TEXT NOT NULL,
    candidate_count     INTEGER NOT NULL DEFAULT 0,
    created_at          TEXT NOT NULL,
    UNIQUE(project_key, capture_receipt_id, source_revision, range_hash)
);
CREATE INDEX IF NOT EXISTS idx_memory_turn_output_receipts_session
  ON memory_turn_output_receipts(project_key, session_id, turn_id, created_at);
`,
		},
		{
			Version: 11,
			Name:    "memory_v11_maintenance_leases",
			UpSQL: `
CREATE TABLE IF NOT EXISTS memory_maintenance_leases (
    project_key     TEXT PRIMARY KEY,
    owner_id        TEXT NOT NULL,
    owner_kind      TEXT NOT NULL,
    acquired_at_ms  INTEGER NOT NULL,
    heartbeat_at_ms INTEGER NOT NULL,
    expires_at_ms   INTEGER NOT NULL,
    fencing_token   INTEGER NOT NULL DEFAULT 1
);
`,
		},
		{
			Version: 12,
			Name:    "memory_v12_session_purge_fences",
			UpSQL: `
CREATE TABLE IF NOT EXISTS memory_session_purges (
    project_key TEXT NOT NULL,
    session_id  TEXT NOT NULL,
    generation  INTEGER NOT NULL,
    state       TEXT NOT NULL DEFAULT 'purged',
    reason      TEXT NOT NULL DEFAULT '',
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL,
    PRIMARY KEY(project_key, session_id)
);

CREATE INDEX IF NOT EXISTS idx_memory_session_purges_generation
  ON memory_session_purges(project_key, generation);

-- Capture generations are separate from the digest projection so existing
-- digest readers do not need a wider SELECT/scan contract. They bind a
-- canonical receipt and its session incarnation to every materialized job.
CREATE TABLE IF NOT EXISTS memory_turn_capture_generations (
    project_key        TEXT NOT NULL,
    capture_receipt_id TEXT NOT NULL,
    session_id         TEXT NOT NULL,
    turn_id            TEXT NOT NULL,
    generation         INTEGER NOT NULL DEFAULT 0,
    created_at         TEXT NOT NULL,
    PRIMARY KEY(project_key, capture_receipt_id)
);

CREATE INDEX IF NOT EXISTS idx_memory_turn_capture_generations_session
  ON memory_turn_capture_generations(project_key, session_id, generation);
`,
		},
		{
			Version: 13,
			Name:    "memory_v13_generation_qualified_turn_capture",
			UpSQL: `
-- The original table-level UNIQUE(project_key, session_id, turn_id) made a
-- changed canonical revision collide with the first capture of that turn.
-- Rebuild while preserving digest_seq and every persisted legacy projection.
ALTER TABLE memory_turn_digests RENAME TO memory_turn_digests_v12;
DROP INDEX IF EXISTS idx_memory_turn_digests_pending;
DROP INDEX IF EXISTS idx_memory_turn_digests_session;
DROP INDEX IF EXISTS idx_memory_turn_digests_created;
DROP INDEX IF EXISTS idx_memory_turn_digests_rollup;
DROP INDEX IF EXISTS idx_memory_turn_digests_capture_receipt;
DROP INDEX IF EXISTS idx_memory_turn_digests_capture_pending;
CREATE TABLE memory_turn_digests (
    digest_seq      INTEGER PRIMARY KEY AUTOINCREMENT,
    id              TEXT NOT NULL UNIQUE,
    scope           TEXT NOT NULL DEFAULT 'project',
    project_key     TEXT NOT NULL,
    session_id      TEXT NOT NULL,
    session_generation INTEGER NOT NULL DEFAULT 0,
    turn_id         TEXT NOT NULL,
    trace_id        TEXT,
    parent_session_id TEXT,
    agent_type      TEXT,
    user_message_id TEXT,
    assistant_message_id TEXT,
    user_text       TEXT NOT NULL DEFAULT '',
    assistant_text  TEXT NOT NULL DEFAULT '',
    text_truncated  INTEGER NOT NULL DEFAULT 0,
    outcome         TEXT NOT NULL DEFAULT 'success',
    steps           INTEGER NOT NULL DEFAULT 0,
    usage_json      TEXT NOT NULL DEFAULT '{}',
    metadata_json   TEXT NOT NULL DEFAULT '{}',
    digest_hash     TEXT NOT NULL DEFAULT '',
    digest_revision INTEGER NOT NULL DEFAULT 0,
    status          TEXT NOT NULL DEFAULT 'pending',
    process_job_id  TEXT,
    last_error      TEXT,
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL,
    processed_at    TEXT,
    message_seq_end INTEGER NOT NULL DEFAULT 0,
    rollup_status   TEXT NOT NULL DEFAULT 'pending',
    rollup_window_id TEXT,
    rolled_up_at    TEXT,
    message_seq_start INTEGER NOT NULL DEFAULT 0,
    capture_receipt_id TEXT NOT NULL DEFAULT '',
    source_revision INTEGER NOT NULL DEFAULT 0,
    range_hash      TEXT NOT NULL DEFAULT '',
    enqueued_at     TEXT
);
INSERT INTO memory_turn_digests (
    digest_seq, id, scope, project_key, session_id, session_generation, turn_id,
    trace_id, parent_session_id, agent_type, user_message_id, assistant_message_id,
    user_text, assistant_text, text_truncated, outcome, steps, usage_json,
    metadata_json, digest_hash, digest_revision, status, process_job_id, last_error,
    created_at, updated_at, processed_at, message_seq_end, rollup_status,
    rollup_window_id, rolled_up_at, message_seq_start, capture_receipt_id,
    source_revision, range_hash, enqueued_at
)
SELECT digest_seq, id, scope, project_key, session_id, 0, turn_id,
       trace_id, parent_session_id, agent_type, user_message_id, assistant_message_id,
       user_text, assistant_text, text_truncated, outcome, steps, usage_json,
       metadata_json, digest_hash, digest_revision, status, process_job_id, last_error,
       created_at, updated_at, processed_at, message_seq_end, rollup_status,
       rollup_window_id, rolled_up_at, message_seq_start, capture_receipt_id,
       source_revision, range_hash, enqueued_at
FROM memory_turn_digests_v12;
DROP TABLE memory_turn_digests_v12;

CREATE UNIQUE INDEX idx_memory_turn_digests_legacy_turn
  ON memory_turn_digests(project_key, session_id, turn_id)
  WHERE capture_receipt_id = '';
CREATE UNIQUE INDEX idx_memory_turn_digests_capture_receipt
  ON memory_turn_digests(project_key, capture_receipt_id)
  WHERE capture_receipt_id <> '';
CREATE INDEX idx_memory_turn_digests_capture_pending
  ON memory_turn_digests(project_key, capture_receipt_id, status);
CREATE INDEX idx_memory_turn_digests_pending
  ON memory_turn_digests(project_key, session_id, status, digest_seq);
CREATE INDEX idx_memory_turn_digests_session
  ON memory_turn_digests(session_id, digest_seq);
CREATE INDEX idx_memory_turn_digests_created
  ON memory_turn_digests(created_at);
CREATE INDEX idx_memory_turn_digests_rollup
  ON memory_turn_digests(project_key, session_id, status, rollup_status, digest_seq);

-- A v2 job carries a structured identity; a v2 row migrated without its full
-- identity is quarantined rather than being claimed by an unsafe worker.
ALTER TABLE memory_jobs ADD COLUMN session_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_jobs ADD COLUMN session_generation INTEGER NOT NULL DEFAULT 0;
ALTER TABLE memory_jobs ADD COLUMN capture_receipt_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_jobs ADD COLUMN source_start_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE memory_jobs ADD COLUMN source_end_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE memory_jobs ADD COLUMN source_revision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE memory_jobs ADD COLUMN source_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_jobs ADD COLUMN available_at TEXT;
ALTER TABLE memory_jobs ADD COLUMN deadline_at TEXT;
ALTER TABLE memory_jobs ADD COLUMN heartbeat_at TEXT;
ALTER TABLE memory_jobs ADD COLUMN deferred_until TEXT;
ALTER TABLE memory_jobs ADD COLUMN dead_letter_at TEXT;
ALTER TABLE memory_jobs ADD COLUMN dead_letter_reason TEXT;
ALTER TABLE memory_jobs ADD COLUMN repair_only INTEGER NOT NULL DEFAULT 0;

UPDATE memory_jobs
SET session_id = (
        SELECT COALESCE((
            SELECT d.session_id FROM memory_turn_digests d
            WHERE d.process_job_id = memory_jobs.id AND d.capture_receipt_id <> ''
            LIMIT 1
        ), '')
    ),
    session_generation = COALESCE((
        SELECT g.generation
        FROM memory_turn_digests d
        JOIN memory_turn_capture_generations g
          ON g.project_key = d.project_key AND g.capture_receipt_id = d.capture_receipt_id
        WHERE d.process_job_id = memory_jobs.id AND d.capture_receipt_id <> ''
        LIMIT 1
    ), 0),
    capture_receipt_id = COALESCE((
        SELECT d.capture_receipt_id FROM memory_turn_digests d
        WHERE d.process_job_id = memory_jobs.id AND d.capture_receipt_id <> ''
        LIMIT 1
    ), ''),
    source_start_seq = COALESCE((
        SELECT d.message_seq_start FROM memory_turn_digests d
        WHERE d.process_job_id = memory_jobs.id AND d.capture_receipt_id <> ''
        LIMIT 1
    ), 0),
    source_end_seq = COALESCE((
        SELECT d.message_seq_end FROM memory_turn_digests d
        WHERE d.process_job_id = memory_jobs.id AND d.capture_receipt_id <> ''
        LIMIT 1
    ), 0),
    source_revision = COALESCE((
        SELECT d.source_revision FROM memory_turn_digests d
        WHERE d.process_job_id = memory_jobs.id AND d.capture_receipt_id <> ''
        LIMIT 1
    ), 0),
    source_hash = COALESCE((
        SELECT d.range_hash FROM memory_turn_digests d
        WHERE d.process_job_id = memory_jobs.id AND d.capture_receipt_id <> ''
        LIMIT 1
    ), ''),
    repair_only = CASE
        WHEN kind = 'phase1_extract/v2' AND (
            COALESCE((
                SELECT g.generation
                FROM memory_turn_digests d
                JOIN memory_turn_capture_generations g
                  ON g.project_key = d.project_key AND g.capture_receipt_id = d.capture_receipt_id
                WHERE d.process_job_id = memory_jobs.id AND d.capture_receipt_id <> ''
                LIMIT 1
            ), 0) <= 0
        ) THEN 1 ELSE repair_only
    END
WHERE kind = 'phase1_extract/v2';

CREATE INDEX idx_memory_jobs_capture_identity
  ON memory_jobs(project_key, session_id, session_generation, capture_receipt_id);
CREATE INDEX idx_memory_jobs_available
  ON memory_jobs(project_key, kind, status, available_at, priority DESC, created_at);

CREATE TABLE IF NOT EXISTS memory_session_extraction_leases (
    project_key TEXT NOT NULL,
    session_id TEXT NOT NULL,
    session_generation INTEGER NOT NULL,
    owner_id TEXT NOT NULL,
    lease_until TEXT NOT NULL,
    attempt INTEGER NOT NULL DEFAULT 1,
    updated_at TEXT NOT NULL,
    PRIMARY KEY(project_key, session_id, session_generation)
);

ALTER TABLE memory_session_purges
  ADD COLUMN fenced_session_generation INTEGER NOT NULL DEFAULT 0;
ALTER TABLE memory_session_purges
  ADD COLUMN purge_generation INTEGER NOT NULL DEFAULT 0;
UPDATE memory_session_purges
SET fenced_session_generation = generation,
    purge_generation = generation
WHERE fenced_session_generation = 0 OR purge_generation = 0;
`,
		},
		{
			Version: 14,
			Name:    "memory_v14_record_source_session_generation",
			UpSQL: `
ALTER TABLE memory_entries
  ADD COLUMN source_session_generation INTEGER NOT NULL DEFAULT 0;
ALTER TABLE memory_sources
  ADD COLUMN source_session_generation INTEGER NOT NULL DEFAULT 0;

CREATE INDEX idx_memory_entries_source_session_generation
  ON memory_entries(project_key, source_session_id, source_session_generation);
CREATE INDEX idx_memory_sources_session_generation
  ON memory_sources(session_id, source_session_generation, memory_id);
`,
		},
		{
			Version: 15,
			Name:    "memory_v15_generation_qualified_turn_identity",
			UpSQL: `
DROP INDEX IF EXISTS idx_memory_turn_digests_legacy_turn;
CREATE UNIQUE INDEX idx_memory_turn_digests_legacy_turn
  ON memory_turn_digests(project_key, session_id, session_generation, turn_id)
  WHERE capture_receipt_id = '';
`,
		},
		{
			Version: 16,
			Name:    "memory_v16_generation_qualified_turn_windows",
			UpSQL: `
-- Existing windows have no trustworthy incarnation identity. Keep them as
-- generation zero (legacy/quarantined) rather than inferring from digest seq.
DROP INDEX IF EXISTS idx_memory_turn_windows_session;
DROP INDEX IF EXISTS idx_memory_turn_windows_status;
ALTER TABLE memory_turn_windows RENAME TO memory_turn_windows_v15;
CREATE TABLE memory_turn_windows (
    window_seq          INTEGER PRIMARY KEY AUTOINCREMENT,
    id                  TEXT NOT NULL UNIQUE,
    scope               TEXT NOT NULL DEFAULT 'project',
    project_key         TEXT NOT NULL,
    session_id          TEXT NOT NULL,
    session_generation  INTEGER NOT NULL DEFAULT 0,
    window_index        INTEGER NOT NULL DEFAULT 0,
    start_digest_seq    INTEGER NOT NULL,
    end_digest_seq      INTEGER NOT NULL,
    start_message_seq   INTEGER NOT NULL DEFAULT 0,
    end_message_seq     INTEGER NOT NULL DEFAULT 0,
    turn_count          INTEGER NOT NULL DEFAULT 0,
    summary_text        TEXT NOT NULL DEFAULT '',
    summary_hash        TEXT NOT NULL DEFAULT '',
    summary_revision    INTEGER NOT NULL DEFAULT 0,
    source_hash         TEXT NOT NULL DEFAULT '',
    source_revision     INTEGER NOT NULL DEFAULT 0,
    status              TEXT NOT NULL DEFAULT 'pending',
    model               TEXT,
    usage_json          TEXT NOT NULL DEFAULT '{}',
    metadata_json       TEXT NOT NULL DEFAULT '{}',
    last_error          TEXT,
    created_at          TEXT NOT NULL,
    updated_at          TEXT NOT NULL,
    processed_at        TEXT,
    UNIQUE(project_key, session_id, session_generation, start_digest_seq, end_digest_seq)
);
INSERT INTO memory_turn_windows (
    window_seq, id, scope, project_key, session_id, session_generation, window_index,
    start_digest_seq, end_digest_seq, start_message_seq, end_message_seq, turn_count,
    summary_text, summary_hash, summary_revision, source_hash, source_revision, status,
    model, usage_json, metadata_json, last_error, created_at, updated_at, processed_at
)
SELECT window_seq, id, scope, project_key, session_id, 0, window_index,
       start_digest_seq, end_digest_seq, start_message_seq, end_message_seq, turn_count,
       summary_text, summary_hash, summary_revision, source_hash, source_revision, status,
       model, usage_json, metadata_json, last_error, created_at, updated_at, processed_at
FROM memory_turn_windows_v15;
DROP TABLE memory_turn_windows_v15;
CREATE INDEX idx_memory_turn_windows_session
  ON memory_turn_windows(project_key, session_id, session_generation, window_seq);
CREATE INDEX idx_memory_turn_windows_status
  ON memory_turn_windows(project_key, status, window_seq);
`,
		},
		{
			Version: 17,
			Name:    "memory_v17_operator_job_audit",
			UpSQL: `
CREATE TABLE memory_job_operator_audit (
    id TEXT PRIMARY KEY,
    project_key TEXT NOT NULL,
    job_id TEXT NOT NULL,
    action TEXT NOT NULL,
    actor TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT '',
    previous_status TEXT NOT NULL,
    new_status TEXT NOT NULL,
    created_at TEXT NOT NULL
);
CREATE INDEX idx_memory_job_operator_audit_project_created
  ON memory_job_operator_audit(project_key, created_at DESC);
`,
		},
		{
			Version: 18,
			Name:    "memory_v18_evidence_and_extraction_diagnostics",
			UpSQL: `
ALTER TABLE memory_sources
  ADD COLUMN source_type TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_sources
  ADD COLUMN source_trust TEXT NOT NULL DEFAULT '';

CREATE INDEX idx_memory_sources_type_trust
  ON memory_sources(memory_id, source_type, source_trust, created_at DESC);

CREATE TABLE memory_extraction_diagnostics (
    id                  TEXT PRIMARY KEY,
    project_key         TEXT NOT NULL,
    job_id              TEXT NOT NULL,
    session_id          TEXT NOT NULL DEFAULT '',
    session_generation  INTEGER NOT NULL DEFAULT 0,
    turn_id             TEXT NOT NULL DEFAULT '',
    reason              TEXT NOT NULL,
    summary             TEXT NOT NULL DEFAULT '',
    source_ids_json     TEXT NOT NULL DEFAULT '[]',
    created_at          TEXT NOT NULL
);
CREATE INDEX idx_memory_extraction_diagnostics_job
  ON memory_extraction_diagnostics(project_key, job_id, created_at DESC);
CREATE INDEX idx_memory_extraction_diagnostics_session
  ON memory_extraction_diagnostics(project_key, session_id, created_at DESC);
CREATE UNIQUE INDEX idx_memory_extraction_diagnostics_identity
  ON memory_extraction_diagnostics(project_key, job_id, reason, summary, source_ids_json);
`,
		},
		{
			Version: 19,
			Name:    "memory_v19_record_metadata",
			UpSQL: `
ALTER TABLE memory_entries
  ADD COLUMN title TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_entries
  ADD COLUMN summary TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_entries
  ADD COLUMN canonical_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_entries
  ADD COLUMN superseded_by TEXT;
ALTER TABLE memory_entries
  ADD COLUMN archived INTEGER NOT NULL DEFAULT 0;

UPDATE memory_entries
SET canonical_id = id
WHERE canonical_id = '';

CREATE INDEX idx_memory_entries_canonical
  ON memory_entries(project_key, canonical_id, archived, updated_at DESC);
CREATE INDEX idx_memory_entries_archived
  ON memory_entries(project_key, archived, status, updated_at DESC);
`,
		},
		{
			Version: 20,
			Name:    "memory_v20_record_versions",
			UpSQL: `
CREATE TABLE memory_versions (
    id              TEXT PRIMARY KEY,
    memory_id       TEXT NOT NULL,
    version         INTEGER NOT NULL,
    project_key     TEXT NOT NULL DEFAULT '',
    scope_kind      TEXT NOT NULL DEFAULT 'project',
    scope_key       TEXT NOT NULL DEFAULT '',
    record_json     TEXT NOT NULL,
    changed_by      TEXT NOT NULL,
    change_reason   TEXT NOT NULL,
    change_type     TEXT NOT NULL,
    source_event_id TEXT,
    valid_from      TEXT,
    valid_until     TEXT,
    created_at      TEXT NOT NULL,
    UNIQUE(memory_id, version)
);
CREATE INDEX idx_memory_versions_record
  ON memory_versions(memory_id, version DESC);
CREATE INDEX idx_memory_versions_project_created
  ON memory_versions(project_key, created_at DESC);
CREATE TRIGGER memory_versions_no_update
BEFORE UPDATE ON memory_versions
BEGIN
  SELECT RAISE(ABORT, 'memory_versions is append-only');
END;
CREATE TRIGGER memory_versions_no_delete
BEFORE DELETE ON memory_versions
BEGIN
  SELECT RAISE(ABORT, 'memory_versions is append-only');
END;
`,
		},
		{
			Version: 21,
			Name:    "memory_v21_record_version_purge_guard",
			UpSQL: `
CREATE TABLE memory_version_purge_guards (
    project_key TEXT PRIMARY KEY,
    created_at  TEXT NOT NULL
);
DROP TRIGGER IF EXISTS memory_versions_no_delete;
CREATE TRIGGER memory_versions_no_delete
BEFORE DELETE ON memory_versions
WHEN NOT EXISTS (
    SELECT 1
    FROM memory_version_purge_guards
    WHERE project_key = OLD.project_key
)
BEGIN
  SELECT RAISE(ABORT, 'memory_versions is append-only');
END;
`,
		},
		{
			Version: 22,
			Name:    "memory_v22_core_memory",
			UpSQL: `
CREATE TABLE memory_core (
    id              TEXT PRIMARY KEY,
    project_key     TEXT NOT NULL DEFAULT '',
    scope_kind      TEXT NOT NULL DEFAULT 'project',
    scope_key       TEXT NOT NULL DEFAULT '',
    content         TEXT NOT NULL,
    version         INTEGER NOT NULL DEFAULT 1,
    token_estimate  INTEGER NOT NULL DEFAULT 0,
    status          TEXT NOT NULL DEFAULT 'candidate',
    source_ids_json TEXT NOT NULL DEFAULT '[]',
    generated_by    TEXT NOT NULL DEFAULT '',
    approved_by     TEXT NOT NULL DEFAULT '',
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL,
    UNIQUE(project_key, scope_kind, scope_key, version)
);

CREATE UNIQUE INDEX memory_core_one_active
  ON memory_core(project_key, scope_kind, scope_key)
  WHERE status = 'active';

CREATE INDEX idx_memory_core_scope_status
  ON memory_core(project_key, scope_kind, scope_key, status, version DESC);

CREATE INDEX idx_memory_core_project_updated
  ON memory_core(project_key, updated_at DESC);
`,
		},
		{
			Version: 23,
			Name:    "memory_v23_core_usage",
			UpSQL: `
CREATE TABLE memory_core_usage (
    id           TEXT PRIMARY KEY,
    project_key  TEXT NOT NULL DEFAULT '',
    core_id      TEXT NOT NULL,
    core_version INTEGER NOT NULL DEFAULT 0,
    session_id   TEXT NOT NULL,
    turn_id      TEXT,
    message_id   TEXT,
    used_at      TEXT NOT NULL,
    use_kind     TEXT NOT NULL
);

CREATE INDEX idx_memory_core_usage_core
  ON memory_core_usage(project_key, core_id, used_at DESC);

CREATE INDEX idx_memory_core_usage_session
  ON memory_core_usage(project_key, session_id, used_at DESC);
`,
		},
		{
			Version: 24,
			Name:    "memory_v24_scope_isolation",
			UpSQL: `
ALTER TABLE memory_entries ADD COLUMN tenant_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_entries ADD COLUMN owner_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_entries ADD COLUMN agent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_entries ADD COLUMN task_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_entries ADD COLUMN scope_kind TEXT NOT NULL DEFAULT 'project';
ALTER TABLE memory_entries ADD COLUMN scope_key TEXT NOT NULL DEFAULT '';

ALTER TABLE memory_events ADD COLUMN tenant_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_events ADD COLUMN scope_kind TEXT NOT NULL DEFAULT 'project';
ALTER TABLE memory_events ADD COLUMN scope_key TEXT NOT NULL DEFAULT '';

ALTER TABLE memory_usage ADD COLUMN tenant_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_usage ADD COLUMN scope_kind TEXT NOT NULL DEFAULT 'project';
ALTER TABLE memory_usage ADD COLUMN scope_key TEXT NOT NULL DEFAULT '';

ALTER TABLE memory_suppressions ADD COLUMN tenant_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_suppressions ADD COLUMN owner_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_suppressions ADD COLUMN agent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_suppressions ADD COLUMN task_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_suppressions ADD COLUMN scope_kind TEXT NOT NULL DEFAULT 'project';
ALTER TABLE memory_suppressions ADD COLUMN scope_key TEXT NOT NULL DEFAULT '';

ALTER TABLE memory_recall_traces ADD COLUMN tenant_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_recall_traces ADD COLUMN owner_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_recall_traces ADD COLUMN agent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_recall_traces ADD COLUMN task_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_recall_traces ADD COLUMN scope_kind TEXT NOT NULL DEFAULT 'project';
ALTER TABLE memory_recall_traces ADD COLUMN scope_key TEXT NOT NULL DEFAULT '';

ALTER TABLE memory_jobs ADD COLUMN tenant_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_jobs ADD COLUMN owner_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_jobs ADD COLUMN agent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_jobs ADD COLUMN task_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_jobs ADD COLUMN scope_kind TEXT NOT NULL DEFAULT 'project';
ALTER TABLE memory_jobs ADD COLUMN scope_key TEXT NOT NULL DEFAULT '';

ALTER TABLE memory_summaries ADD COLUMN tenant_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_summaries ADD COLUMN owner_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_summaries ADD COLUMN agent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_summaries ADD COLUMN task_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_summaries ADD COLUMN scope_kind TEXT NOT NULL DEFAULT 'project';
ALTER TABLE memory_summaries ADD COLUMN scope_key TEXT NOT NULL DEFAULT '';

ALTER TABLE memory_turn_digests ADD COLUMN tenant_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_turn_digests ADD COLUMN owner_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_turn_digests ADD COLUMN agent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_turn_digests ADD COLUMN task_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_turn_digests ADD COLUMN scope_kind TEXT NOT NULL DEFAULT 'project';
ALTER TABLE memory_turn_digests ADD COLUMN scope_key TEXT NOT NULL DEFAULT '';

ALTER TABLE memory_turn_output_receipts ADD COLUMN tenant_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_turn_output_receipts ADD COLUMN agent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_turn_output_receipts ADD COLUMN task_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_turn_output_receipts ADD COLUMN scope_kind TEXT NOT NULL DEFAULT 'project';
ALTER TABLE memory_turn_output_receipts ADD COLUMN scope_key TEXT NOT NULL DEFAULT '';

ALTER TABLE memory_versions ADD COLUMN tenant_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_versions ADD COLUMN owner_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_versions ADD COLUMN agent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_versions ADD COLUMN task_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_versions ADD COLUMN source_session_id TEXT;

ALTER TABLE memory_core ADD COLUMN tenant_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_core ADD COLUMN owner_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_core ADD COLUMN agent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_core ADD COLUMN task_id TEXT NOT NULL DEFAULT '';

ALTER TABLE memory_core_usage ADD COLUMN tenant_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_core_usage ADD COLUMN owner_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_core_usage ADD COLUMN agent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_core_usage ADD COLUMN task_id TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_core_usage ADD COLUMN scope_kind TEXT NOT NULL DEFAULT 'project';
ALTER TABLE memory_core_usage ADD COLUMN scope_key TEXT NOT NULL DEFAULT '';

UPDATE memory_entries SET scope_key = project_key
WHERE (scope_key = '' OR scope_key IS NULL)
  AND LOWER(scope) NOT IN ('user', 'profile', 'agent', 'session', 'task');
UPDATE memory_events SET scope_key = project_key WHERE scope_key = '';
UPDATE memory_usage SET scope_key = project_key WHERE scope_key = '';
UPDATE memory_suppressions SET scope_key = project_key
WHERE (scope_key = '' OR scope_key IS NULL)
  AND LOWER(scope) NOT IN ('user', 'profile', 'agent', 'session', 'task');
UPDATE memory_recall_traces SET scope_key = project_key WHERE scope_key = '';
UPDATE memory_jobs SET scope_key = project_key
WHERE (scope_key = '' OR scope_key IS NULL)
  AND LOWER(scope) NOT IN ('user', 'profile', 'agent', 'session', 'task');
UPDATE memory_summaries SET scope_key = project_key
WHERE (scope_key = '' OR scope_key IS NULL)
  AND LOWER(scope) NOT IN ('user', 'profile', 'agent', 'session', 'task');
UPDATE memory_turn_digests SET scope_key = project_key
WHERE (scope_key = '' OR scope_key IS NULL)
  AND LOWER(scope) NOT IN ('user', 'profile', 'agent', 'session', 'task');
UPDATE memory_turn_output_receipts SET scope_key = project_key WHERE scope_key = '';
UPDATE memory_versions SET scope_key = project_key WHERE scope_key = '';
UPDATE memory_core SET scope_key = project_key WHERE scope_key = '';
UPDATE memory_core_usage SET scope_key = project_key WHERE scope_key = '';

CREATE INDEX idx_memory_entries_tenant_scope
  ON memory_entries(tenant_id, scope_kind, scope_key, status, updated_at DESC);
CREATE INDEX idx_memory_entries_tenant_owner_agent
  ON memory_entries(tenant_id, project_key, owner_id, agent_id, status);
CREATE INDEX idx_memory_entries_tenant_task
  ON memory_entries(tenant_id, task_id, status);
CREATE INDEX idx_memory_entries_tenant_session
  ON memory_entries(tenant_id, source_session_id, status);

CREATE INDEX idx_memory_events_tenant_scope
  ON memory_events(tenant_id, scope_kind, scope_key, created_at DESC);
CREATE INDEX idx_memory_usage_tenant_scope
  ON memory_usage(tenant_id, scope_kind, scope_key, used_at DESC);
CREATE INDEX idx_memory_jobs_tenant_scope
  ON memory_jobs(tenant_id, scope_kind, scope_key, status, priority DESC);
CREATE INDEX idx_memory_summaries_tenant_scope
  ON memory_summaries(tenant_id, scope_kind, scope_key, summary_kind, status);
CREATE INDEX idx_memory_turn_digests_tenant_scope
  ON memory_turn_digests(tenant_id, scope_kind, scope_key, status, digest_seq);

CREATE TABLE memory_scope_grants (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL DEFAULT '',
    project_key  TEXT NOT NULL DEFAULT '',
    grantor_id   TEXT NOT NULL,
    grantee_type TEXT NOT NULL,
    grantee_id   TEXT NOT NULL,
    scope_kind   TEXT NOT NULL,
    scope_key    TEXT NOT NULL,
    permission   TEXT NOT NULL,
    expires_at   TEXT,
    created_at   TEXT NOT NULL,
    revoked_at   TEXT
);
CREATE INDEX idx_memory_scope_grants_lookup
  ON memory_scope_grants(tenant_id, project_key, grantee_type, grantee_id, scope_kind, scope_key);
CREATE INDEX idx_memory_scope_grants_scope
  ON memory_scope_grants(tenant_id, project_key, scope_kind, scope_key, permission);
`,
		},
		{
			Version: 25,
			Name:    "memory_v25_injection_candidate_indexes",
			UpSQL: `
CREATE INDEX idx_memory_entries_scope_recent
  ON memory_entries(tenant_id, project_key, scope_kind, scope_key, status, updated_at DESC, id DESC);
CREATE INDEX idx_memory_entries_scope_pinned
  ON memory_entries(tenant_id, project_key, scope_kind, scope_key, status, pinned, updated_at DESC, id DESC);
CREATE INDEX idx_memory_entries_scope_source_kind
  ON memory_entries(tenant_id, project_key, scope_kind, scope_key, status, LOWER(source_kind), updated_at DESC, id DESC);
`,
		},
		{
			Version: 26,
			Name:    "memory_v26_episodes_patches_dreams",
			UpSQL: `
CREATE TABLE memory_episodes (
    id                    TEXT PRIMARY KEY,
    memory_id             TEXT NOT NULL,
    tenant_id             TEXT NOT NULL DEFAULT '',
    project_key           TEXT NOT NULL DEFAULT '',
    task_id               TEXT NOT NULL DEFAULT '',
    session_id            TEXT NOT NULL DEFAULT '',
    problem               TEXT NOT NULL,
    actions_json          TEXT NOT NULL DEFAULT '[]',
    result                TEXT NOT NULL DEFAULT '',
    failure_reason        TEXT NOT NULL DEFAULT '',
    outcome               TEXT NOT NULL,
    started_at            TEXT,
    ended_at              TEXT,
    source_event_ids_json TEXT NOT NULL DEFAULT '[]',
    created_at            TEXT NOT NULL,
    UNIQUE(memory_id)
);
CREATE INDEX idx_memory_episodes_scope
  ON memory_episodes(tenant_id, project_key, session_id, task_id, outcome, created_at DESC);
CREATE INDEX idx_memory_episodes_memory
  ON memory_episodes(memory_id);

CREATE TABLE memory_patches (
    id                       TEXT PRIMARY KEY,
    tenant_id                TEXT NOT NULL DEFAULT '',
    project_key              TEXT NOT NULL DEFAULT '',
    scope_kind               TEXT NOT NULL DEFAULT 'project',
    scope_key                TEXT NOT NULL DEFAULT '',
    operation                TEXT NOT NULL,
    target_ids_json          TEXT NOT NULL DEFAULT '[]',
    proposed_content         TEXT NOT NULL DEFAULT '',
    proposed_metadata_json   TEXT NOT NULL DEFAULT '{}',
    reason                   TEXT NOT NULL DEFAULT '',
    evidence_json            TEXT NOT NULL DEFAULT '[]',
    risk_level               TEXT NOT NULL,
    status                   TEXT NOT NULL DEFAULT 'proposed',
    expected_revisions_json  TEXT NOT NULL DEFAULT '{}',
    applied_record_ids_json  TEXT NOT NULL DEFAULT '[]',
    applied_revisions_json   TEXT NOT NULL DEFAULT '{}',
    rollback_versions_json   TEXT NOT NULL DEFAULT '{}',
    created_by               TEXT NOT NULL DEFAULT '',
    reviewed_by              TEXT NOT NULL DEFAULT '',
    review_note              TEXT NOT NULL DEFAULT '',
    error                    TEXT NOT NULL DEFAULT '',
    created_at               TEXT NOT NULL,
    reviewed_at              TEXT,
    applied_at               TEXT,
    rolled_back_at           TEXT
);
CREATE INDEX idx_memory_patches_scope_status
  ON memory_patches(tenant_id, project_key, status, risk_level, created_at DESC);
CREATE INDEX idx_memory_patches_target
  ON memory_patches(tenant_id, project_key, scope_kind, scope_key, created_at DESC);

CREATE TABLE memory_dream_runs (
    id           TEXT PRIMARY KEY,
    tenant_id    TEXT NOT NULL DEFAULT '',
    project_key  TEXT NOT NULL DEFAULT '',
    status       TEXT NOT NULL,
    window_start TEXT,
    window_end   TEXT,
    input_count  INTEGER NOT NULL DEFAULT 0,
    patch_count  INTEGER NOT NULL DEFAULT 0,
    token_cost   INTEGER NOT NULL DEFAULT 0,
    error        TEXT NOT NULL DEFAULT '',
    started_at   TEXT,
    finished_at  TEXT,
    created_at   TEXT NOT NULL
);
CREATE INDEX idx_memory_dream_runs_scope
  ON memory_dream_runs(tenant_id, project_key, status, created_at DESC);
`,
		},
		{
			Version: 27,
			Name:    "memory_v27_trust_feedback_entities",
			UpSQL: `
ALTER TABLE memory_entries ADD COLUMN trust_level TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_entries ADD COLUMN trust_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_entries ADD COLUMN trusted_at TEXT;
ALTER TABLE memory_entries ADD COLUMN feedback_score REAL NOT NULL DEFAULT 0;

UPDATE memory_entries
SET trust_level = CASE
  WHEN LOWER(source_kind) = 'manual' THEN 'user_explicit'
  WHEN LOWER(source_kind) IN ('tool', 'web', 'repo', 'external') THEN 'untrusted_external'
  ELSE 'agent_inference'
END
WHERE trust_level = '';
UPDATE memory_entries
SET trust_reason = 'backfill:' || COALESCE(source_kind, '')
WHERE trust_reason = '';
UPDATE memory_entries
SET trust_level = 'untrusted_external',
    trust_reason = 'backfill:external_source'
WHERE trust_level != 'system_policy'
  AND EXISTS (
    SELECT 1 FROM memory_sources src
    WHERE src.memory_id = memory_entries.id
      AND LOWER(src.source_type) IN ('tool', 'web', 'repo')
  );

CREATE INDEX idx_memory_entries_trust
  ON memory_entries(tenant_id, project_key, trust_level, status, updated_at DESC);
CREATE INDEX idx_memory_entries_feedback_score
  ON memory_entries(tenant_id, project_key, feedback_score DESC, updated_at DESC);

CREATE TABLE memory_entities (
    id             TEXT PRIMARY KEY,
    tenant_id      TEXT NOT NULL DEFAULT '',
    project_key    TEXT NOT NULL DEFAULT '',
    scope_kind     TEXT NOT NULL DEFAULT 'project',
    scope_key      TEXT NOT NULL DEFAULT '',
    canonical_name TEXT NOT NULL,
    entity_type    TEXT NOT NULL,
    aliases_json   TEXT NOT NULL DEFAULT '[]',
    metadata_json  TEXT NOT NULL DEFAULT '{}',
    created_at     TEXT NOT NULL,
    updated_at     TEXT NOT NULL,
    UNIQUE(tenant_id, project_key, scope_kind, scope_key, entity_type, canonical_name)
);
CREATE INDEX idx_memory_entities_lookup
  ON memory_entities(tenant_id, project_key, scope_kind, scope_key, entity_type, canonical_name);
CREATE INDEX idx_memory_entities_updated
  ON memory_entities(tenant_id, project_key, updated_at DESC);

CREATE TABLE memory_entity_links (
    id          TEXT PRIMARY KEY,
    memory_id   TEXT NOT NULL,
    entity_id   TEXT NOT NULL,
    relation    TEXT NOT NULL,
    confidence  REAL NOT NULL DEFAULT 0,
    created_at  TEXT NOT NULL,
    UNIQUE(memory_id, entity_id, relation)
);
CREATE INDEX idx_memory_entity_links_memory
  ON memory_entity_links(memory_id, relation);
CREATE INDEX idx_memory_entity_links_entity
  ON memory_entity_links(entity_id, relation);

CREATE TABLE memory_feedback (
    id          TEXT PRIMARY KEY,
    memory_id   TEXT NOT NULL,
    tenant_id   TEXT NOT NULL DEFAULT '',
    project_key TEXT NOT NULL DEFAULT '',
    session_id  TEXT NOT NULL DEFAULT '',
    turn_id     TEXT NOT NULL DEFAULT '',
    kind        TEXT NOT NULL,
    comment     TEXT NOT NULL DEFAULT '',
    actor       TEXT NOT NULL DEFAULT '',
    created_at  TEXT NOT NULL
);
CREATE INDEX idx_memory_feedback_memory
  ON memory_feedback(tenant_id, project_key, memory_id, created_at DESC);
CREATE INDEX idx_memory_feedback_scope
  ON memory_feedback(tenant_id, project_key, session_id, created_at DESC);
`,
		},
		{
			Version: 28,
			Name:    "memory_v28_summary_tenant_identity",
			UpSQL: `
DROP INDEX IF EXISTS idx_memory_summaries_active;
CREATE UNIQUE INDEX idx_memory_summaries_active
  ON memory_summaries(tenant_id, project_key, scope_kind, scope_key, summary_kind)
  WHERE status = 'active';
CREATE INDEX idx_memory_summaries_tenant_project
  ON memory_summaries(tenant_id, project_key, status, revision DESC);
`,
		},
		{
			Version: 29,
			Name:    "memory_v29_turn_digest_window_tenant_identity",
			UpSQL: `
DROP INDEX IF EXISTS idx_memory_turn_digests_legacy_turn;
CREATE UNIQUE INDEX idx_memory_turn_digests_legacy_turn
  ON memory_turn_digests(tenant_id, project_key, session_id, session_generation, turn_id)
  WHERE capture_receipt_id = '';

DROP INDEX IF EXISTS idx_memory_turn_digests_capture_receipt;
CREATE UNIQUE INDEX idx_memory_turn_digests_capture_receipt
  ON memory_turn_digests(tenant_id, project_key, capture_receipt_id)
  WHERE capture_receipt_id <> '';

DROP INDEX IF EXISTS idx_memory_turn_windows_session;
DROP INDEX IF EXISTS idx_memory_turn_windows_status;
ALTER TABLE memory_turn_windows RENAME TO memory_turn_windows_v28;
CREATE TABLE memory_turn_windows (
    window_seq          INTEGER PRIMARY KEY AUTOINCREMENT,
    id                  TEXT NOT NULL UNIQUE,
    scope               TEXT NOT NULL DEFAULT 'project',
    tenant_id           TEXT NOT NULL DEFAULT '',
    project_key         TEXT NOT NULL,
    scope_kind          TEXT NOT NULL DEFAULT 'project',
    scope_key           TEXT NOT NULL DEFAULT '',
    session_id          TEXT NOT NULL,
    session_generation  INTEGER NOT NULL DEFAULT 0,
    window_index        INTEGER NOT NULL DEFAULT 0,
    start_digest_seq    INTEGER NOT NULL,
    end_digest_seq      INTEGER NOT NULL,
    start_message_seq   INTEGER NOT NULL DEFAULT 0,
    end_message_seq     INTEGER NOT NULL DEFAULT 0,
    turn_count          INTEGER NOT NULL DEFAULT 0,
    summary_text        TEXT NOT NULL DEFAULT '',
    summary_hash        TEXT NOT NULL DEFAULT '',
    summary_revision    INTEGER NOT NULL DEFAULT 0,
    source_hash         TEXT NOT NULL DEFAULT '',
    source_revision     INTEGER NOT NULL DEFAULT 0,
    status              TEXT NOT NULL DEFAULT 'pending',
    model               TEXT,
    usage_json          TEXT NOT NULL DEFAULT '{}',
    metadata_json       TEXT NOT NULL DEFAULT '{}',
    last_error          TEXT,
    created_at          TEXT NOT NULL,
    updated_at          TEXT NOT NULL,
    processed_at        TEXT,
    UNIQUE(tenant_id, project_key, session_id, session_generation, start_digest_seq, end_digest_seq)
);
INSERT INTO memory_turn_windows (
    window_seq, id, scope, tenant_id, project_key, scope_kind, scope_key,
    session_id, session_generation, window_index, start_digest_seq, end_digest_seq,
    start_message_seq, end_message_seq, turn_count, summary_text, summary_hash,
    summary_revision, source_hash, source_revision, status, model, usage_json,
    metadata_json, last_error, created_at, updated_at, processed_at
)
SELECT window_seq, id, scope, '', project_key, 'project', project_key,
       session_id, session_generation, window_index, start_digest_seq, end_digest_seq,
       start_message_seq, end_message_seq, turn_count, summary_text, summary_hash,
       summary_revision, source_hash, source_revision, status, model, usage_json,
       metadata_json, last_error, created_at, updated_at, processed_at
FROM memory_turn_windows_v28;
DROP TABLE memory_turn_windows_v28;

CREATE INDEX idx_memory_turn_windows_session
  ON memory_turn_windows(tenant_id, project_key, session_id, session_generation, window_seq);
CREATE INDEX idx_memory_turn_windows_status
  ON memory_turn_windows(tenant_id, project_key, status, window_seq);
CREATE INDEX idx_memory_turn_windows_tenant_scope
  ON memory_turn_windows(tenant_id, scope_kind, scope_key, status, window_seq);
`,
		},
		{
			Version: 30,
			Name:    "memory_v30_purge_tenant_identity",
			UpSQL: `
ALTER TABLE memory_session_purges RENAME TO memory_session_purges_v29;
CREATE TABLE memory_session_purges (
    tenant_id                 TEXT NOT NULL DEFAULT '',
    project_key               TEXT NOT NULL,
    session_id                TEXT NOT NULL,
    generation                INTEGER NOT NULL,
    fenced_session_generation INTEGER NOT NULL DEFAULT 0,
    purge_generation          INTEGER NOT NULL DEFAULT 0,
    state                     TEXT NOT NULL DEFAULT 'purged',
    reason                    TEXT NOT NULL DEFAULT '',
    created_at                TEXT NOT NULL,
    updated_at                TEXT NOT NULL,
    PRIMARY KEY(tenant_id, project_key, session_id)
);
INSERT INTO memory_session_purges (
    tenant_id, project_key, session_id, generation,
    fenced_session_generation, purge_generation, state, reason, created_at, updated_at
)
SELECT '', project_key, session_id, generation,
       fenced_session_generation, purge_generation, state, reason, created_at, updated_at
FROM memory_session_purges_v29;
DROP TABLE memory_session_purges_v29;
DROP INDEX IF EXISTS idx_memory_session_purges_generation;
CREATE INDEX idx_memory_session_purges_generation
  ON memory_session_purges(tenant_id, project_key, generation);

ALTER TABLE memory_turn_capture_generations RENAME TO memory_turn_capture_generations_v29;
CREATE TABLE memory_turn_capture_generations (
    tenant_id          TEXT NOT NULL DEFAULT '',
    project_key        TEXT NOT NULL,
    capture_receipt_id TEXT NOT NULL,
    session_id         TEXT NOT NULL,
    turn_id            TEXT NOT NULL,
    generation         INTEGER NOT NULL DEFAULT 0,
    created_at         TEXT NOT NULL,
    PRIMARY KEY(tenant_id, project_key, capture_receipt_id)
);
INSERT INTO memory_turn_capture_generations (
    tenant_id, project_key, capture_receipt_id, session_id, turn_id, generation, created_at
)
SELECT '', project_key, capture_receipt_id, session_id, turn_id, generation, created_at
FROM memory_turn_capture_generations_v29;
DROP TABLE memory_turn_capture_generations_v29;
DROP INDEX IF EXISTS idx_memory_turn_capture_generations_session;
CREATE INDEX idx_memory_turn_capture_generations_session
  ON memory_turn_capture_generations(tenant_id, project_key, session_id, generation);
`,
		},
		{
			Version: 31,
			Name:    "memory_v31_dream_reflection_preview",
			UpSQL: `
ALTER TABLE memory_dream_runs ADD COLUMN reflection_text TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_dream_runs ADD COLUMN model TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_dream_runs ADD COLUMN shadow INTEGER NOT NULL DEFAULT 0;
`,
		},
		{
			Version: 32,
			Name:    "memory_v32_dream_source_registry",
			UpSQL: `
CREATE TABLE memory_dream_sources (
    tenant_id    TEXT NOT NULL DEFAULT '',
    project_key  TEXT NOT NULL,
    source_hash  TEXT NOT NULL,
    dream_run_id TEXT NOT NULL,
    patch_id     TEXT NOT NULL,
    created_at   TEXT NOT NULL,
    PRIMARY KEY(tenant_id, project_key, source_hash, dream_run_id)
);
CREATE INDEX idx_memory_dream_sources_lookup
  ON memory_dream_sources(tenant_id, project_key, source_hash, created_at DESC);
CREATE INDEX idx_memory_dream_sources_patch
  ON memory_dream_sources(tenant_id, project_key, patch_id);
`,
		},
		{
			Version: 33,
			Name:    "memory_v33_backfill_dream_source_registry",
			UpSQL: `
INSERT OR IGNORE INTO memory_dream_runs (
    id, tenant_id, project_key, status, window_start, window_end,
    input_count, patch_count, token_cost, reflection_text, model, shadow,
    error, started_at, finished_at, created_at
)
SELECT 'dream_legacy_' || p.id, p.tenant_id, p.project_key, 'succeeded',
       NULL, NULL, 0, 1, 0, p.proposed_content,
       COALESCE(json_extract(p.proposed_metadata_json, '$.dream_model'), 'legacy'),
       0, 'migrated legacy Dreaming patch', p.created_at, p.created_at, p.created_at
FROM memory_patches p
WHERE COALESCE(json_extract(p.proposed_metadata_json, '$.dreaming_source_hash'), '') <> '';

INSERT OR IGNORE INTO memory_dream_sources (
    tenant_id, project_key, source_hash, dream_run_id, patch_id, created_at
)
SELECT p.tenant_id, p.project_key,
       json_extract(p.proposed_metadata_json, '$.dreaming_source_hash'),
       'dream_legacy_' || p.id, p.id, p.created_at
FROM memory_patches p
WHERE COALESCE(json_extract(p.proposed_metadata_json, '$.dreaming_source_hash'), '') <> '';
`,
		},
		{
			Version: 34,
			Name:    "memory_v34_dream_provider_usage",
			UpSQL: `
ALTER TABLE memory_dream_runs ADD COLUMN prompt_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE memory_dream_runs ADD COLUMN completion_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE memory_dream_runs ADD COLUMN total_tokens INTEGER NOT NULL DEFAULT 0;
`,
		},
		{
			Version: 35,
			Name:    "memory_v35_local_recovery_review",
			UpSQL: `
CREATE TABLE memory_recovery_review (
    tenant_id TEXT NOT NULL,
    project_key TEXT NOT NULL,
    source_key TEXT NOT NULL,
    queue TEXT NOT NULL,
    subject_id TEXT NOT NULL,
    review_id TEXT NOT NULL UNIQUE,
    reason TEXT NOT NULL,
    misses INTEGER NOT NULL,
    first_ms INTEGER NOT NULL,
    last_ms INTEGER NOT NULL,
    until_ms INTEGER NOT NULL,
    released_ms INTEGER,
    PRIMARY KEY (tenant_id, project_key, source_key, queue, subject_id)
);
CREATE INDEX memory_recovery_review_active
    ON memory_recovery_review(tenant_id, project_key, source_key, queue, until_ms);
CREATE INDEX memory_recovery_review_retention
    ON memory_recovery_review(tenant_id, project_key, last_ms);
`,
		},
	}
}

func initMemorySchema(ctx context.Context, db *sql.DB) error {
	if err := migrate.Apply(ctx, db, memoryMigrations()); err != nil {
		return fmt.Errorf("memory v2 schema: %w", err)
	}
	if err := backfillMemoryScopeColumns(ctx, db); err != nil {
		return fmt.Errorf("memory v2 scope backfill: %w", err)
	}
	if err := backfillRecordVersionBaselines(ctx, db); err != nil {
		return fmt.Errorf("memory v2 record version baseline: %w", err)
	}
	// 04 §3.6 contract: expose the generic migration ledger under the memory
	// name for status/readiness queries. The write ledger remains
	// schema_migrations (internal/migrate).
	if _, err := db.ExecContext(ctx, `
CREATE VIEW IF NOT EXISTS memory_schema_version AS
SELECT version, applied_at FROM schema_migrations
`); err != nil {
		// Older SQLite builds can reject views created from a table while it is
		// locked; schema version is diagnostic only, so do not fail the store.
		if !strings.Contains(strings.ToLower(err.Error()), "already exists") {
			return fmt.Errorf("memory schema version view: %w", err)
		}
	}
	return nil
}
