package storage

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/lyrarma/cloud-api/src/models"
)

// ObjectCleanupJob records a scanner's persistent obligation for one bucket copy.
type ObjectCleanupJob struct {
	FileID  string
	OwnerID string
	Bucket  string
}

// PendingObjectCleanups lists a bounded batch independently of file deletion jobs.
func (s *SQLStore) PendingObjectCleanups(ctx context.Context, limit int) ([]ObjectCleanupJob, error) {
	rows, err := s.db.Query(ctx, `SELECT file_id,owner_id,bucket FROM object_cleanup_jobs WHERE next_attempt_at<=NOW() ORDER BY next_attempt_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]ObjectCleanupJob, 0)
	for rows.Next() {
		var job ObjectCleanupJob
		if err := rows.Scan(&job.FileID, &job.OwnerID, &job.Bucket); err != nil {
			return nil, err
		}
		result = append(result, job)
	}
	return result, rows.Err()
}

// ObjectCleanupAllowed protects a file if its scan state changed after the job was created.
func (s *SQLStore) ObjectCleanupAllowed(ctx context.Context, job ObjectCleanupJob) (bool, error) {
	var status models.FileStatus
	err := s.db.QueryRow(ctx, `SELECT status FROM files WHERE id=$1 AND owner_id=$2`, job.FileID, job.OwnerID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if status == models.FileScanning || status == models.FileUploading {
		return false, ErrUploadConflict
	}
	if job.Bucket == "primary" && status == models.FileApproved {
		return false, nil
	}
	return true, nil
}

// FinishObjectCleanup removes an obligation only after successful S3 confirmation.
func (s *SQLStore) FinishObjectCleanup(ctx context.Context, job ObjectCleanupJob) error {
	_, err := s.db.Exec(ctx, `DELETE FROM object_cleanup_jobs WHERE file_id=$1 AND owner_id=$2 AND bucket=$3`, job.FileID, job.OwnerID, job.Bucket)
	return err
}

// RetryObjectCleanup persists the same bounded backoff as other recovery queues.
func (s *SQLStore) RetryObjectCleanup(ctx context.Context, job ObjectCleanupJob) error {
	_, err := s.db.Exec(ctx, `UPDATE object_cleanup_jobs SET attempts=LEAST(attempts+1,16),next_attempt_at=NOW()+make_interval(secs=>LEAST(3600,5*power(2,LEAST(attempts,10)))::double precision) WHERE file_id=$1 AND owner_id=$2 AND bucket=$3`, job.FileID, job.OwnerID, job.Bucket)
	return err
}
