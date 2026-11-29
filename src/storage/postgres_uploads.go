package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/lyrarma/cloud-api/src/models"
)

var (
	// ErrUploadNotFound hides both absent sessions and ownership mismatches.
	ErrUploadNotFound = errors.New("upload session not found")
	// ErrUploadConflict rejects invalid state transitions and concurrent operations.
	ErrUploadConflict = errors.New("upload operation conflicts with current state")
	// ErrTooManyUploads limits outstanding capabilities even for unlimited plans.
	ErrTooManyUploads = errors.New("too many active uploads")
)

const uploadColumns = `id,file_id,owner_id,folder_id,reservation_id,original_name,content_type,expected_size,part_size,object_key,COALESCE(s3_upload_id,''),status,created_at,updated_at,expires_at,completed_at,mode,expected_sha256,checksum_sha256,manifest,signed_until,cleanup_after,attempts`

func scanUpload(row rowScanner) (models.UploadSession, error) {
	var s models.UploadSession
	var manifest []byte
	err := row.Scan(&s.ID, &s.FileID, &s.OwnerID, &s.FolderID, &s.ReservationID, &s.OriginalName, &s.ContentType, &s.ExpectedSize, &s.PartSize, &s.ObjectKey, &s.S3UploadID, &s.Status, &s.CreatedAt, &s.UpdatedAt, &s.ExpiresAt, &s.CompletedAt, &s.Mode, &s.ExpectedSHA256, &s.ChecksumSHA256, &manifest, &s.SignedUntil, &s.CleanupAfter, &s.Attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrUploadNotFound
	}
	if err != nil {
		return s, fmt.Errorf("read upload: %w", err)
	}
	if err = json.Unmarshal(manifest, &s.Parts); err != nil {
		return s, fmt.Errorf("decode upload manifest: %w", err)
	}
	return s, nil
}

// GetUpload enforces ownership at the database boundary.
func (s *SQLStore) GetUpload(ctx context.Context, owner, id string) (models.UploadSession, error) {
	return scanUpload(s.db.QueryRow(ctx, `SELECT `+uploadColumns+` FROM upload_sessions WHERE owner_id=$1 AND id=$2`, owner, id))
}

// WithTransaction centralizes rollback and preserves ambiguous commit errors for reconciliation.
func (s *SQLStore) WithTransaction(ctx context.Context, work func(pgx.Tx) error) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer rollbackTransaction(tx)
	if err = work(tx); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit transaction (outcome may be unknown): %w", err)
	}
	return nil
}

func rollbackTransaction(tx pgx.Tx) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = tx.Rollback(ctx)
}

// LockOperation uses a transaction-scoped advisory lock on a pinned connection.
// The lock cannot expire while a healthy worker is still performing an S3 call.
// Callers bound concurrency to leave pool capacity for the actual transactions.
func (s *SQLStore) LockOperation(ctx context.Context, key string) (func(), error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	var locked bool
	if err = tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1,817394222))`, key).Scan(&locked); err != nil || !locked {
		rollbackTransaction(tx)
		if err != nil {
			return nil, err
		}
		return nil, ErrUploadConflict
	}
	return func() { rollbackTransaction(tx) }, nil
}

func lockQuotaOwner(ctx context.Context, tx pgx.Tx, owner string) error {
	var id string
	err := tx.QueryRow(ctx, lockUserForUploadSQL, owner).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUserNotFound
	}
	return err
}

func validateUploadFolder(ctx context.Context, tx pgx.Tx, owner, folder string) error {
	if folder == "root" {
		return nil
	}
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM folders WHERE owner_id=$1 AND id=$2 FOR SHARE`, owner, folder).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrFolderNotFound
	}
	return err
}

// CreateUpload reserves quota and persists the recovery record in the same transaction.
func (s *SQLStore) CreateUpload(ctx context.Context, u models.UploadSession, limit int64, maxActive int) error {
	return s.WithTransaction(ctx, func(tx pgx.Tx) error {
		if err := lockQuotaOwner(ctx, tx, u.OwnerID); err != nil {
			return err
		}
		if err := validateUploadFolder(ctx, tx, u.OwnerID, u.FolderID); err != nil {
			return err
		}
		var active int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM upload_sessions WHERE owner_id=$1 AND cleaned_at IS NULL AND status <> 'completed'`, u.OwnerID).Scan(&active); err != nil {
			return err
		}
		if active >= maxActive {
			return ErrTooManyUploads
		}
		var used, reserved int64
		if err := tx.QueryRow(ctx, selectStorageUsageSQL, u.OwnerID).Scan(&used, &reserved); err != nil {
			return err
		}
		if limit == -1 {
			limit = math.MaxInt64
		}
		if u.ExpectedSize < 0 || limit <= 0 || used < 0 || reserved < 0 || u.ExpectedSize > limit || used > limit-u.ExpectedSize || reserved > limit-u.ExpectedSize-used {
			return ErrStorageQuotaExceeded
		}
		if _, err := tx.Exec(ctx, insertUploadReservationSQL, u.ReservationID, u.OwnerID, u.ExpectedSize, u.CreatedAt); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO upload_sessions (id,file_id,owner_id,folder_id,reservation_id,original_name,content_type,expected_size,part_size,object_key,mode,expected_sha256,checksum_sha256,created_at,updated_at,expires_at,signed_until,cleanup_after) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$14,$15,$14,$15)`, u.ID, u.FileID, u.OwnerID, u.FolderID, u.ReservationID, u.OriginalName, u.ContentType, u.ExpectedSize, u.PartSize, u.ObjectKey, u.Mode, u.ExpectedSHA256, u.ChecksumSHA256, u.CreatedAt, u.ExpiresAt)
		return err
	})
}

// SetUploadReady records the S3 identifier before exposing any signed capabilities.
func (s *SQLStore) SetUploadReady(ctx context.Context, u models.UploadSession, uploadID string) error {
	tag, err := s.db.Exec(ctx, `UPDATE upload_sessions SET s3_upload_id=NULLIF($3,''),status='uploading',updated_at=NOW() WHERE owner_id=$1 AND id=$2 AND status='initializing'`, u.OwnerID, u.ID, uploadID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrUploadConflict
	}
	return nil
}

// RecordUploadCapability persists the latest possible expiry before returning a URL.
func (s *SQLStore) RecordUploadCapability(ctx context.Context, u models.UploadSession, until time.Time) error {
	tag, err := s.db.Exec(ctx, `UPDATE upload_sessions SET signed_until=GREATEST(signed_until,$3),updated_at=NOW() WHERE owner_id=$1 AND id=$2 AND status='uploading' AND expires_at>NOW()`, u.OwnerID, u.ID, until)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrUploadConflict
	}
	return nil
}

// BeginUploadCompletion freezes S3's manifest; retries use exactly the same ETags.
func (s *SQLStore) BeginUploadCompletion(ctx context.Context, u models.UploadSession, parts []models.UploadPart) error {
	manifest, err := json.Marshal(parts)
	if err != nil {
		return err
	}
	return s.WithTransaction(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE upload_sessions SET status='finalizing',manifest=$3,updated_at=NOW() WHERE owner_id=$1 AND id=$2 AND status='uploading' AND expires_at>NOW()`, u.OwnerID, u.ID, manifest)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrUploadConflict
		}
		// Replace the authoritative manifest in bulk instead of issuing up to 10,000 round trips.
		if _, err := tx.Exec(ctx, `DELETE FROM file_parts WHERE file_id=$1`, u.FileID); err != nil {
			return err
		}
		if len(parts) > 0 {
			rows := make([][]any, len(parts))
			now := time.Now().UTC()
			for index, part := range parts {
				rows[index] = []any{u.FileID, part.Number, part.ETag, now}
			}
			if _, err := tx.CopyFrom(ctx, pgx.Identifier{"file_parts"}, []string{"file_id", "part_number", "etag", "created_at"}, pgx.CopyFromRows(rows)); err != nil {
				return err
			}
		}

		return nil
	})
}

// CommitUpload converts the reservation to scanner-visible metadata exactly once.
// An error never authorizes object deletion: COMMIT may already have succeeded.
func (s *SQLStore) CommitUpload(ctx context.Context, u models.UploadSession, size int64) (models.FileEntry, error) {
	var entry models.FileEntry
	err := s.WithTransaction(ctx, func(tx pgx.Tx) error {
		if err := lockQuotaOwner(ctx, tx, u.OwnerID); err != nil {
			return err
		}
		current, err := scanUpload(tx.QueryRow(ctx, `SELECT `+uploadColumns+` FROM upload_sessions WHERE owner_id=$1 AND id=$2 FOR UPDATE`, u.OwnerID, u.ID))
		if err != nil {
			return err
		}
		if current.Status == models.UploadCompleted {
			entry, err = scanFile(tx.QueryRow(ctx, selectOwnedFileSQL, u.FileID, u.OwnerID))
			return err
		}
		if current.Status != models.UploadFinalizing {
			return ErrUploadConflict
		}
		var reserved int64
		if err := tx.QueryRow(ctx, selectUploadReservationSQL, u.ReservationID, u.OwnerID).Scan(&reserved); err != nil {
			return err
		}
		if size != reserved || size != u.ExpectedSize {
			return fmt.Errorf("object size does not match reservation")
		}
		// Folder deletion serializes on the user row; a removed destination falls back to root.
		folder := u.FolderID
		if err := validateUploadFolder(ctx, tx, u.OwnerID, folder); errors.Is(err, ErrFolderNotFound) {
			folder = "root"
		} else if err != nil {
			return err
		}
		entry = models.FileEntry{ID: u.FileID, OwnerID: u.OwnerID, FolderID: folder, OriginalName: u.OriginalName, Size: size, ContentType: u.ContentType, Status: models.FileUploading, UploadedAt: time.Now().UTC()}
		if _, err := tx.Exec(ctx, insertFileSQL, entry.ID, entry.OwnerID, entry.FolderID, entry.OriginalName, entry.Size, entry.ContentType, false, entry.Status, entry.UploadedAt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE files SET expected_sha256=$2 WHERE id=$1`, entry.ID, u.ExpectedSHA256); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, deleteUploadReservationSQL, u.ReservationID, u.OwnerID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, completeUploadSessionSQL, u.ID, u.OwnerID)
		return err
	})
	return entry, err
}

// StopUpload disables capabilities immediately but retains quota until verified cleanup.
func (s *SQLStore) StopUpload(ctx context.Context, u models.UploadSession, next models.UploadStatus, grace time.Duration) error {
	if !u.Status.CanTransition(next) {
		return ErrUploadConflict
	}
	tag, err := s.db.Exec(ctx, `UPDATE upload_sessions SET status=$3,updated_at=NOW(),cleanup_after=GREATEST(signed_until,NOW())+make_interval(secs=>$4::double precision),next_attempt_at=NOW() WHERE owner_id=$1 AND id=$2 AND status=$5`, u.OwnerID, u.ID, next, grace.Seconds(), u.Status)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrUploadConflict
	}
	return nil
}

// UploadRecoveryCandidates returns bounded work; advisory locks coordinate instances.
func (s *SQLStore) UploadRecoveryCandidates(ctx context.Context, limit int) ([]models.UploadSession, error) {
	rows, err := s.db.Query(ctx, `SELECT `+uploadColumns+` FROM upload_sessions WHERE cleaned_at IS NULL AND next_attempt_at<=NOW() AND (status IN ('finalizing','completed','aborted','failed') OR expires_at<=NOW() OR (status='initializing' AND updated_at<NOW()-INTERVAL '5 minutes')) ORDER BY next_attempt_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]models.UploadSession, 0)
	for rows.Next() {
		u, err := scanUpload(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, u)
	}
	return result, rows.Err()
}

// RetryUpload persists capped exponential backoff, including across process restarts.
func (s *SQLStore) RetryUpload(ctx context.Context, u models.UploadSession) error {
	_, err := s.db.Exec(ctx, `UPDATE upload_sessions SET attempts=LEAST(attempts+1,16), next_attempt_at=NOW()+make_interval(secs=>LEAST(3600,5*power(2,LEAST(attempts,10)))::double precision) WHERE id=$1`, u.ID)
	return err
}

// FinishUploadCleanup releases only confirmed terminal reservations, never active ones.
func (s *SQLStore) FinishUploadCleanup(ctx context.Context, u models.UploadSession) error {
	return s.WithTransaction(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE upload_sessions SET cleaned_at=NOW() WHERE id=$1 AND owner_id=$2 AND status IN ('completed','aborted','failed') AND (status='completed' OR cleanup_after<=NOW())`, u.ID, u.OwnerID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrUploadConflict
		}
		if u.Status == models.UploadCompleted {
			return nil
		}
		_, err = tx.Exec(ctx, deleteUploadReservationSQL, u.ReservationID, u.OwnerID)
		return err
	})
}

// ExpectedFileSHA256 retrieves an optional full-object digest independently of S3 ETags.
func (s *SQLStore) ExpectedFileSHA256(ctx context.Context, id string) (string, error) {
	var digest string
	err := s.db.QueryRow(ctx, `SELECT expected_sha256 FROM files WHERE id=$1`, id).Scan(&digest)
	return digest, err
}
