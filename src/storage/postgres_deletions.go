package storage

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/lyrarma/cloud-api/src/models"
)

// DeletionJob retains the object key until both buckets confirm physical deletion.
type DeletionJob struct {
	FileID    string
	OwnerID   string
	ObjectKey string
}

// RequestFileDeletion atomically hides a file and creates a durable cleanup obligation.
// Completed tombstones make repeated requests idempotent without exposing other owners.
func (s *SQLStore) RequestFileDeletion(ctx context.Context, owner, id string) error {
	return s.WithTransaction(ctx, func(tx pgx.Tx) error {
		if err := lockQuotaOwner(ctx, tx, owner); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE files SET status='deleting',is_public=FALSE WHERE owner_id=$1 AND id=$2`, owner, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM file_deletions WHERE owner_id=$1 AND file_id=$2)`, owner, id).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return ErrFileNotFound
			}
			return nil
		}
		_, err = tx.Exec(ctx, `INSERT INTO file_deletions(file_id,owner_id,object_key) VALUES($1,$2,$3) ON CONFLICT(file_id) DO NOTHING`, id, owner, models.FileObjectKey(owner, id))
		return err
	})
}

// PendingDeletions returns a bounded batch; file advisory locks fence scanner promotion.
func (s *SQLStore) PendingDeletions(ctx context.Context, limit int) ([]DeletionJob, error) {
	rows, err := s.db.Query(ctx, `SELECT file_id,owner_id,object_key FROM file_deletions WHERE completed_at IS NULL AND next_attempt_at<=NOW() ORDER BY next_attempt_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := make([]DeletionJob, 0)
	for rows.Next() {
		var job DeletionJob
		if err := rows.Scan(&job.FileID, &job.OwnerID, &job.ObjectKey); err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

// FinishDeletion releases used space only after S3 deletion has been confirmed.
func (s *SQLStore) FinishDeletion(ctx context.Context, job DeletionJob) error {
	return s.WithTransaction(ctx, func(tx pgx.Tx) error {
		if err := lockQuotaOwner(ctx, tx, job.OwnerID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM files WHERE owner_id=$1 AND id=$2 AND status='deleting'`, job.OwnerID, job.FileID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE file_deletions SET completed_at=NOW() WHERE owner_id=$1 AND file_id=$2`, job.OwnerID, job.FileID)
		return err
	})
}

// RetryDeletion persists bounded exponential retry delays without abandoning the obligation.
func (s *SQLStore) RetryDeletion(ctx context.Context, job DeletionJob) error {
	_, err := s.db.Exec(ctx, `UPDATE file_deletions SET attempts=LEAST(attempts+1,16),next_attempt_at=NOW()+make_interval(secs=>LEAST(3600,5*power(2,LEAST(attempts,10)))::double precision) WHERE file_id=$1 AND owner_id=$2`, job.FileID, job.OwnerID)
	return err
}

// DeleteFolder queues every contained object before removing the folder hierarchy.
// All folder creation and upload commits take the same user lock to avoid lost children.
func (s *SQLStore) DeleteFolder(ctx context.Context, owner, id string, grace time.Duration) ([]models.FileEntry, error) {
	files := make([]models.FileEntry, 0)
	err := s.WithTransaction(ctx, func(tx pgx.Tx) error {
		if err := lockQuotaOwner(ctx, tx, owner); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, selectFolderTreeSQL, id, owner)
		if err != nil {
			return err
		}
		ids := make([]string, 0)
		for rows.Next() {
			f, err := scanFolder(rows)
			if err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, f.ID)
		}
		rowErr := rows.Err()
		rows.Close()
		if rowErr != nil {
			return rowErr
		}
		if len(ids) == 0 {
			return ErrFolderNotFound
		}
		rows, err = tx.Query(ctx, selectFilesInFoldersSQL, owner, ids)
		if err != nil {
			return err
		}
		for rows.Next() {
			file, err := scanFile(rows)
			if err != nil {
				rows.Close()
				return err
			}
			files = append(files, file)
		}
		rowErr = rows.Err()
		rows.Close()
		if rowErr != nil {
			return rowErr
		}
		if _, err := tx.Exec(ctx, `INSERT INTO file_deletions(file_id,owner_id,object_key) SELECT id,owner_id,'users/'||owner_id||'/files/'||id FROM files WHERE owner_id=$1 AND folder_id=ANY($2) ON CONFLICT(file_id) DO NOTHING`, owner, ids); err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, `UPDATE files SET status='deleting',is_public=FALSE WHERE owner_id=$1 AND folder_id=ANY($2)`, owner, ids); err != nil {
			return err
		}
		// Preserve finalizing uploads: they reconcile into root instead of losing completed data.
		if _, err := tx.Exec(ctx, `UPDATE upload_sessions SET status='aborted',cleanup_after=GREATEST(signed_until,NOW())+make_interval(secs=>$3::double precision),updated_at=NOW(),next_attempt_at=NOW() WHERE owner_id=$1 AND folder_id=ANY($2) AND status IN ('initializing','uploading')`, owner, ids, grace.Seconds()); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, deleteFolderTreeSQL, owner, ids)
		return err
	})
	return files, err
}

// FileScanCurrent prevents a queued scanner from promoting a logically deleted file.
func (s *SQLStore) FileScanCurrent(ctx context.Context, id string, started time.Time) (bool, error) {
	var current bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM files WHERE id=$1 AND status='scanning' AND scan_started_at=$2)`, id, started).Scan(&current)
	return current, err
}

// FileDeletionPending can be checked again after acquiring a scanner coordination lock.
func (s *SQLStore) FileDeletionPending(ctx context.Context, job DeletionJob) (bool, error) {
	var pending bool
	err := s.db.QueryRow(ctx, `SELECT completed_at IS NULL FROM file_deletions WHERE file_id=$1 AND owner_id=$2`, job.FileID, job.OwnerID).Scan(&pending)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return pending, err
}
