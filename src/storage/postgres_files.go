package storage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/lyrarma/cloud-api/src/models"
)

var (
	ErrFileNotFound       = errors.New("file not found")
	ErrFileScanNotPending = errors.New("file is not pending a scan result")
)

type rowScanner interface {
	Scan(dest ...any) error
}

func scanFile(row rowScanner) (models.FileEntry, error) {
	var entry models.FileEntry
	err := row.Scan(
		&entry.ID,
		&entry.OwnerID,
		&entry.FolderID,
		&entry.OriginalName,
		&entry.Size,
		&entry.ContentType,
		&entry.IsPublic,
		&entry.Status,
		&entry.DetectedContentType,
		&entry.SHA256,
		&entry.StatusReason,
		&entry.UploadedAt,
	)
	return entry, err
}

// GetFile returns metadata for a file owned by a user
func (s *SQLStore) GetFile(ctx context.Context, userID, fileID string) (models.FileEntry, error) {
	entry, err := scanFile(s.db.QueryRow(ctx, selectOwnedFileSQL, fileID, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return models.FileEntry{}, ErrFileNotFound
	}
	if err != nil {
		return models.FileEntry{}, fmt.Errorf("get file: %w", err)
	}
	return entry, nil
}

// GetPublicFile returns metadata for a public file
func (s *SQLStore) GetPublicFile(ctx context.Context, fileID string) (models.FileEntry, error) {
	entry, err := scanFile(s.db.QueryRow(ctx, selectPublicFileSQL, fileID))
	if errors.Is(err, pgx.ErrNoRows) {
		return models.FileEntry{}, ErrFileNotFound
	}
	if err != nil {
		return models.FileEntry{}, fmt.Errorf("get public file: %w", err)
	}
	return entry, nil
}

// ClaimFileForScan atomically moves the next file into the scanning state
func (s *SQLStore) ClaimFileForScan(ctx context.Context, staleBefore time.Time) (models.FileEntry, time.Time, bool, error) {
	var entry models.FileEntry
	var scanStartedAt time.Time
	err := s.db.QueryRow(ctx, claimFileForScanSQL, staleBefore).Scan(
		&entry.ID,
		&entry.OwnerID,
		&entry.FolderID,
		&entry.OriginalName,
		&entry.Size,
		&entry.ContentType,
		&entry.IsPublic,
		&entry.Status,
		&entry.DetectedContentType,
		&entry.SHA256,
		&entry.StatusReason,
		&entry.UploadedAt,
		&scanStartedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return models.FileEntry{}, time.Time{}, false, nil
	}
	if err != nil {
		return models.FileEntry{}, time.Time{}, false, fmt.Errorf("claim file for scan: %w", err)
	}
	return entry, scanStartedAt, true, nil
}

// CompleteFileScan stores the scan result without exposing utility details
func (s *SQLStore) CompleteFileScan(
	ctx context.Context,
	fileID string,
	status models.FileStatus,
	detectedContentType, sha256, reason string,
	scanStartedAt time.Time,
) error {
	if status != models.FileApproved && status != models.FileBlocked && status != models.FileFailed {
		return fmt.Errorf("unsupported final file status %q", status)
	}
	return s.WithTransaction(ctx, func(tx pgx.Tx) error {
		result, err := tx.Exec(ctx, completeFileScanSQL, fileID, status, detectedContentType, sha256, reason, scanStartedAt)
		if err != nil {
			return fmt.Errorf("complete file scan: %w", err)
		}
		if result.RowsAffected() == 0 {
			var exists bool
			if err := tx.QueryRow(ctx, selectFileExistsSQL, fileID).Scan(&exists); err != nil {
				return err
			}
			if exists {
				return ErrFileScanNotPending
			}
			return ErrFileNotFound
		}
		buckets := []string{"primary"}
		if status == models.FileApproved {
			buckets = []string{"quarantine"}
		} else if status == models.FileBlocked {
			buckets = append(buckets, "quarantine")
		}
		for _, bucket := range buckets {
			if _, err := tx.Exec(ctx, `INSERT INTO object_cleanup_jobs(file_id,owner_id,bucket) SELECT id,owner_id,$2 FROM files WHERE id=$1 ON CONFLICT(file_id,bucket) DO UPDATE SET attempts=0,next_attempt_at=NOW()`, fileID, bucket); err != nil {
				return err
			}
		}
		return nil
	})
}

// UpdateFilePermission changes whether a file is public
func (s *SQLStore) UpdateFilePermission(ctx context.Context, userID, fileID string, isPublic bool) error {
	result, err := s.db.Exec(ctx, updateFilePermissionSQL, fileID, userID, isPublic)
	if err != nil {
		return fmt.Errorf("change file permission: %w", err)
	}
	if result.RowsAffected() == 0 {
		return ErrFileNotFound
	}
	return nil
}
