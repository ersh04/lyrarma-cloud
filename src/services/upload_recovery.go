package services

import (
	"context"
	"errors"
	"time"

	"github.com/lyrarma/cloud-api/src/models"
	"github.com/lyrarma/cloud-api/src/storage"
)

// RecoverUpload retries persisted obligations; unknown outcomes never trigger blind deletion.
func (s *UploadService) RecoverUpload(ctx context.Context, owner, id string) error {
	return s.locked(ctx, owner, id, func(ctx context.Context, u models.UploadSession) error {
		switch u.Status {
		case models.UploadFinalizing:
			_, err := s.finalize(ctx, u)
			if err == nil {
				return nil
			}
			if errors.Is(err, ErrInvalidUpload) {
				return s.repo.StopUpload(ctx, u, models.UploadFailed, s.settings.CleanupGrace)
			}
			if (errors.Is(err, storage.ErrObjectMissing) || errors.Is(err, storage.ErrMultipartInvalid)) && time.Now().After(u.ExpiresAt.Add(s.settings.CleanupGrace)) {
				return s.repo.StopUpload(ctx, u, models.UploadFailed, s.settings.CleanupGrace)
			}
			return err
		case models.UploadInitializing, models.UploadUploading:
			if u.Status == models.UploadUploading && time.Now().Before(u.ExpiresAt) {
				return nil
			}
			return s.repo.StopUpload(ctx, u, models.UploadAborted, s.settings.CleanupGrace)
		case models.UploadCompleted:
			// Multipart capabilities die with completion; PUT capabilities can still be replayed.
			if u.Mode == "put" {
				if time.Now().Before(u.SignedUntil.Add(s.settings.CleanupGrace)) {
					return nil
				}
				if err := s.objects.DeleteQuarantineFile(ctx, u.ObjectKey); err != nil {
					return err
				}
				if _, _, err := s.objects.HeadUpload(ctx, u, u.ObjectKey); !errors.Is(err, storage.ErrObjectMissing) {
					if err != nil {
						return err
					}
					return storage.ErrUploadConflict
				}
			}
			return s.repo.FinishUploadCleanup(ctx, u)
		case models.UploadAborted, models.UploadFailed:
			return s.cleanupUpload(ctx, u)
		}
		return nil
	})
}

func (s *UploadService) cleanupUpload(ctx context.Context, u models.UploadSession) error {
	if u.Mode == "multipart" {
		if u.S3UploadID != "" {
			if err := s.objects.AbortMultipart(ctx, u); err != nil {
				return err
			}
		} else {
			if err := s.objects.AbortUnknownMultiparts(ctx, u); err != nil {
				return err
			}
		}
	}
	// Recheck after expiry and grace: in-flight UploadPart/PUT calls can outlive their URL.
	if time.Now().Before(u.CleanupAfter) {
		return nil
	}
	if err := s.objects.DeleteQuarantineFile(ctx, u.ObjectKey); err != nil {
		return err
	}
	canonical := models.FileObjectKey(u.OwnerID, u.FileID)
	if canonical != u.ObjectKey {
		if err := s.objects.DeleteQuarantineFile(ctx, canonical); err != nil {
			return err
		}
	}
	if canonical != u.ObjectKey {
		if _, _, err := s.objects.HeadUpload(ctx, u, canonical); !errors.Is(err, storage.ErrObjectMissing) {
			if err != nil {
				return err
			}
			return storage.ErrUploadConflict
		}
	}
	// DELETE success alone is insufficient if the provider is eventually consistent.
	if _, _, err := s.objects.HeadUpload(ctx, u, u.ObjectKey); !errors.Is(err, storage.ErrObjectMissing) {
		if err != nil {
			return err
		}
		return storage.ErrUploadConflict
	}
	return s.repo.FinishUploadCleanup(ctx, u)
}
