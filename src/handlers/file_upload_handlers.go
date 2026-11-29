package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strconv"

	"github.com/gofiber/fiber/v3"
	"github.com/lyrarma/cloud-api/src/httpresponse"
	"github.com/lyrarma/cloud-api/src/middleware"
	"github.com/lyrarma/cloud-api/src/models"
	"github.com/lyrarma/cloud-api/src/services"
	"github.com/lyrarma/cloud-api/src/storage"
)

func decodeUploadJSON(c fiber.Ctx, target any) error {
	if c.Request().Header.ContentLength() > 16<<10 {
		return services.ErrInvalidUpload
	}
	var reader io.Reader = c.Request().BodyStream()
	if reader == nil {
		reader = bytes.NewReader(c.Body())
	}
	data, err := io.ReadAll(io.LimitReader(reader, (16<<10)+1))
	if err != nil || len(data) > 16<<10 {
		return services.ErrInvalidUpload
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return services.ErrInvalidUpload
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return services.ErrInvalidUpload
	}
	return nil
}

// CreateUpload creates a durable session without accepting file content.
func (h *FileHandler) CreateUpload(c fiber.Ctx) {
	c.Set("Cache-Control", "no-store")
	var request models.UploadRequest
	if err := decodeUploadJSON(c, &request); err != nil {
		h.uploadError(c, err)
		return
	}
	session, err := h.uploads.Create(c.Context(), middleware.UserIDFromContext(c.Context()), request)
	if err != nil {
		h.uploadError(c, err)
		return
	}
	httpresponse.WriteJSON(c, 201, fiber.Map{"upload": session, "part_count": session.PartCount(), "parallel_parts": h.uploads.Settings().ParallelParts})
}

// SignUploadPart issues a capability only for an owned, active session.
func (h *FileHandler) SignUploadPart(c fiber.Ctx) {
	c.Set("Cache-Control", "no-store")
	number, err := strconv.Atoi(c.Params("number"))
	if err != nil {
		h.uploadError(c, services.ErrInvalidUpload)
		return
	}
	var request struct {
		SHA256 string `json:"sha256"`
	}
	if c.Request().Header.ContentLength() != 0 {
		if err := decodeUploadJSON(c, &request); err != nil {
			h.uploadError(c, err)
			return
		}
	}
	signed, err := h.uploads.Sign(c.Context(), middleware.UserIDFromContext(c.Context()), c.Params("id"), number, request.SHA256)
	if err != nil {
		h.uploadError(c, err)
		return
	}
	httpresponse.WriteJSON(c, 200, signed)
}

// UploadInfo returns persistent state suitable for resuming a client upload.
func (h *FileHandler) UploadInfo(c fiber.Ctx) {
	c.Set("Cache-Control", "no-store")
	session, err := h.uploads.Get(c.Context(), middleware.UserIDFromContext(c.Context()), c.Params("id"))
	if err != nil {
		h.uploadError(c, err)
		return
	}
	httpresponse.WriteJSON(c, 200, fiber.Map{"upload": session, "part_count": session.PartCount(), "parallel_parts": h.uploads.Settings().ParallelParts})
}

// UploadedParts lists S3-confirmed parts, including replacements sent after a retry.
func (h *FileHandler) UploadedParts(c fiber.Ctx) {
	c.Set("Cache-Control", "no-store")
	parts, err := h.uploads.Parts(c.Context(), middleware.UserIDFromContext(c.Context()), c.Params("id"))
	if err != nil {
		h.uploadError(c, err)
		return
	}
	httpresponse.WriteJSON(c, 200, fiber.Map{"parts": parts})
}

// CompleteUpload verifies S3 before atomically submitting the file for scanning.
func (h *FileHandler) CompleteUpload(c fiber.Ctx) {
	entry, err := h.uploads.Complete(c.Context(), middleware.UserIDFromContext(c.Context()), c.Params("id"))
	if err != nil {
		h.uploadError(c, err)
		return
	}
	httpresponse.WriteJSON(c, 200, entry)
}

// AbortUpload accepts logical cancellation; reservation release follows confirmed cleanup.
func (h *FileHandler) AbortUpload(c fiber.Ctx) {
	err := h.uploads.Abort(c.Context(), middleware.UserIDFromContext(c.Context()), c.Params("id"))
	if err != nil {
		h.uploadError(c, err)
		return
	}
	httpresponse.WriteJSON(c, 202, models.SuccessResponse{Message: "upload cancellation queued"})
}

func (h *FileHandler) uploadError(c fiber.Ctx, err error) {
	status, code, message := 503, "storage_unavailable", "operation deferred; retry using the same session"
	switch {
	case errors.Is(err, services.ErrInvalidUpload):
		status, code, message = 400, "validation_error", "invalid upload metadata or part layout"
	case errors.Is(err, services.ErrFileTooLarge):
		status, code, message = 413, "too_large", "file exceeds upload limit"
	case errors.Is(err, storage.ErrUploadNotFound), errors.Is(err, storage.ErrFileNotFound):
		status, code, message = 404, "not_found", "upload or file not found"
	case errors.Is(err, storage.ErrFolderNotFound):
		status, code, message = 404, "folder_not_found", "folder not found"
	case errors.Is(err, storage.ErrUserNotFound):
		status, code, message = 401, "unauthorized", "user no longer exists"
	case errors.Is(err, storage.ErrStorageQuotaExceeded):
		status, code, message = 507, "storage_quota_exceeded", "storage quota exceeded"
	case errors.Is(err, storage.ErrTooManyUploads):
		status, code, message = 429, "too_many_uploads", "active upload limit exceeded"
	case errors.Is(err, storage.ErrUploadConflict):
		status, code, message = 409, "upload_conflict", "upload is busy, expired, or in an incompatible state"
	case errors.Is(err, storage.ErrObjectMissing):
		status, code, message = 409, "upload_incomplete", "uploaded data is not available yet"
	}
	if status == 503 {
		h.logger.LogAttrs(c.Context(), slog.LevelError, "upload operation deferred", append(storage.ErrorLogAttrs(err), slog.String("method", c.Method()), slog.String("route", c.Route().Path))...)
	}
	httpresponse.WriteError(c, status, code, message)
}
