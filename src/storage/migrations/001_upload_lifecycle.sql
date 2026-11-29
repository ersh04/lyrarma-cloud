-- Additive migration for existing cloud databases. No user objects are removed.
ALTER TABLE upload_sessions ADD COLUMN IF NOT EXISTS mode TEXT NOT NULL DEFAULT 'multipart';
ALTER TABLE upload_sessions ADD COLUMN IF NOT EXISTS expected_sha256 TEXT NOT NULL DEFAULT '';
ALTER TABLE upload_sessions ADD COLUMN IF NOT EXISTS checksum_sha256 BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE upload_sessions ADD COLUMN IF NOT EXISTS manifest JSONB NOT NULL DEFAULT '[]';
ALTER TABLE upload_sessions ADD COLUMN IF NOT EXISTS signed_until TIMESTAMPTZ NOT NULL DEFAULT NOW();
ALTER TABLE upload_sessions ADD COLUMN IF NOT EXISTS cleanup_after TIMESTAMPTZ NOT NULL DEFAULT NOW();
ALTER TABLE upload_sessions ADD COLUMN IF NOT EXISTS attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE upload_sessions ADD COLUMN IF NOT EXISTS next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW();
ALTER TABLE upload_sessions ADD COLUMN IF NOT EXISTS cleaned_at TIMESTAMPTZ;
ALTER TABLE upload_sessions DROP CONSTRAINT IF EXISTS upload_sessions_expected_size_check;
ALTER TABLE upload_sessions ADD CONSTRAINT upload_sessions_expected_size_check CHECK (expected_size >= 0);
ALTER TABLE files ADD COLUMN IF NOT EXISTS expected_sha256 TEXT NOT NULL DEFAULT '';
ALTER TABLE files DROP CONSTRAINT IF EXISTS files_status_valid;
ALTER TABLE files ADD CONSTRAINT files_status_valid CHECK (status IN ('uploading','scanning','approved','blocked','scan_failed','deleting'));
CREATE INDEX IF NOT EXISTS upload_sessions_recovery_idx ON upload_sessions(next_attempt_at, updated_at) WHERE cleaned_at IS NULL;
-- A durable outbox makes logical deletion atomic with the retry obligation.
CREATE TABLE IF NOT EXISTS file_deletions (
 file_id TEXT PRIMARY KEY,
 owner_id TEXT NOT NULL,
 object_key TEXT NOT NULL,
 attempts INTEGER NOT NULL DEFAULT 0,
 next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS file_deletions_retry_idx ON file_deletions(next_attempt_at);
CREATE INDEX IF NOT EXISTS files_owner_page_idx ON files(owner_id,folder_id,uploaded_at DESC,id) WHERE status <> 'deleting';
ALTER TABLE file_deletions ADD COLUMN IF NOT EXISTS completed_at TIMESTAMPTZ;
-- Scanner cleanup is committed together with the scan result, never only logged.
CREATE TABLE IF NOT EXISTS object_cleanup_jobs (
 file_id TEXT NOT NULL,
 owner_id TEXT NOT NULL,
 bucket TEXT NOT NULL CHECK (bucket IN ('primary','quarantine')),
 attempts INTEGER NOT NULL DEFAULT 0,
 next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 PRIMARY KEY(file_id,bucket)
);
CREATE INDEX IF NOT EXISTS object_cleanup_retry_idx ON object_cleanup_jobs(next_attempt_at);
