package services

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/lyrarma/cloud-api/src/models"
	"github.com/lyrarma/cloud-api/src/storage"
)

// Maintenance retries upload reconciliation and physical deletions with bounded concurrency.
type Maintenance struct {
	uploads *UploadService
	repo    *storage.SQLStore
	objects *storage.S3Store
	logger  *slog.Logger
	cancel  context.CancelFunc
	workers sync.WaitGroup
}

// NewMaintenance connects durable recovery to the API lifecycle.
func NewMaintenance(uploads *UploadService, repo *storage.SQLStore, objects *storage.S3Store, logger *slog.Logger) *Maintenance {
	return &Maintenance{uploads: uploads, repo: repo, objects: objects, logger: logger}
}

// Start launches one bounded worker per queue; database locks coordinate API instances.
func (s *Maintenance) Start(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	s.cancel = cancel
	for _, run := range []func(context.Context){s.recoverUploads, s.deleteFiles, s.cleanupScanObjects} {
		s.workers.Add(1)
		go s.worker(ctx, run)
	}
}

func (s *Maintenance) worker(ctx context.Context, run func(context.Context)) {
	defer s.workers.Done()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		run(ctx)
		timer.Reset(s.uploads.settings.RecoveryInterval)
	}
}

// Close cancels network operations before closing database pools.
func (s *Maintenance) Close() {
	if s == nil || s.cancel == nil {
		return
	}
	s.cancel()
	s.workers.Wait()
}

func (s *Maintenance) recoverUploads(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	candidates, err := s.repo.UploadRecoveryCandidates(ctx, 20)
	cancel()
	if err != nil {
		if parent.Err() == nil {
			s.logger.Error("read upload recovery queue", "err", err)
		}
		return
	}
	for _, u := range candidates {
		if parent.Err() != nil {
			return
		}
		err := s.uploads.RecoverUpload(parent, u.OwnerID, u.ID)
		if errors.Is(err, storage.ErrUploadConflict) {
			continue
		}
		if err != nil {
			s.logger.LogAttrs(parent, slog.LevelWarn, "upload reconciliation deferred", append(storage.ErrorLogAttrs(err), slog.String("upload_id", u.ID), slog.String("upload_status", string(u.Status)))...)
		}
		// Persist backoff on success too: some successful passes only wait for capability expiry.
		ctx, cancel := context.WithTimeout(parent, 10*time.Second)
		if err := s.repo.RetryUpload(ctx, u); err != nil {
			s.logger.Error("persist upload retry", "upload_id", u.ID, "err", err)
		}
		cancel()
	}
}

func (s *Maintenance) deleteFiles(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	jobs, err := s.repo.PendingDeletions(ctx, 20)
	cancel()
	if err != nil {
		s.logger.Error("read deletion queue", "err", err)
		return
	}
	for _, job := range jobs {
		if parent.Err() != nil {
			return
		}
		ctx, cancel := context.WithTimeout(parent, s.uploads.settings.OperationTimeout)
		err := s.deleteObject(ctx, job)
		cancel()
		if errors.Is(err, storage.ErrUploadConflict) {
			continue
		}
		if err != nil {
			s.logger.LogAttrs(parent, slog.LevelWarn, "file deletion deferred", append(storage.ErrorLogAttrs(err), slog.String("file_id", job.FileID))...)
			ctx, cancel := context.WithTimeout(parent, 10*time.Second)
			if err := s.repo.RetryDeletion(ctx, job); err != nil {
				s.logger.Error("persist deletion retry", "file_id", job.FileID, "err", err)
			}
			cancel()
		}
	}
}

func (s *Maintenance) deleteObject(ctx context.Context, job storage.DeletionJob) error {
	unlock, err := s.repo.LockOperation(ctx, "file:"+job.FileID)
	if err != nil {
		return err
	}
	defer unlock()
	pending, err := s.repo.FileDeletionPending(ctx, job)
	if err != nil || !pending {
		return err
	}
	if err := s.objects.DeleteFile(ctx, job.ObjectKey); err != nil {
		return err
	}
	if err := s.objects.DeleteQuarantineFile(ctx, job.ObjectKey); err != nil {
		return err
	}
	if err := s.objects.ConfirmObjectDeleted(ctx, job.ObjectKey); err != nil {
		return err
	}
	return s.repo.FinishDeletion(ctx, job)
}

func (s *Maintenance) cleanupScanObjects(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	jobs, err := s.repo.PendingObjectCleanups(ctx, 20)
	cancel()
	if err != nil {
		s.logger.Error("read scan cleanup queue", "err", err)
		return
	}
	for _, job := range jobs {
		ctx, cancel := context.WithTimeout(parent, s.uploads.settings.OperationTimeout)
		err := s.cleanupScanObject(ctx, job)
		cancel()
		if errors.Is(err, storage.ErrUploadConflict) {
			continue
		}
		if err != nil {
			s.logger.LogAttrs(parent, slog.LevelWarn, "scan object cleanup deferred", append(storage.ErrorLogAttrs(err), slog.String("file_id", job.FileID), slog.String("bucket", job.Bucket))...)
			ctx, cancel := context.WithTimeout(parent, 10*time.Second)
			if err := s.repo.RetryObjectCleanup(ctx, job); err != nil {
				s.logger.Error("persist scan cleanup retry", "file_id", job.FileID, "err", err)
			}
			cancel()
		}
	}
}

func (s *Maintenance) cleanupScanObject(ctx context.Context, job storage.ObjectCleanupJob) error {
	unlock, err := s.repo.LockOperation(ctx, "file:"+job.FileID)
	if err != nil {
		return err
	}
	defer unlock()
	allowed, err := s.repo.ObjectCleanupAllowed(ctx, job)
	if err != nil {
		return err
	}
	if allowed {
		key := models.FileObjectKey(job.OwnerID, job.FileID)
		if err := s.objects.CleanupBucketObject(ctx, job.Bucket, key); err != nil {
			return err
		}
	}
	return s.repo.FinishObjectCleanup(ctx, job)
}
