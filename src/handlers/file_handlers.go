package handlers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/lyrarma/cloud-api/src/config"
	"github.com/lyrarma/cloud-api/src/httpresponse"
	"github.com/lyrarma/cloud-api/src/middleware"
	"github.com/lyrarma/cloud-api/src/models"
	"github.com/lyrarma/cloud-api/src/services"
	"github.com/lyrarma/cloud-api/src/storage"
)

type fileMetadata interface {
	GetFile(context.Context, string, string) (models.FileEntry, error)
	GetPublicFile(context.Context, string) (models.FileEntry, error)
	ListFilesPage(context.Context, string, string, int, int) ([]models.FileEntry, int, error)
	RequestFileDeletion(context.Context, string, string) error
	UpdateFilePermission(context.Context, string, string, bool) error
}

type uploadWorkflow interface {
	Settings() config.UploadConfig
	Create(context.Context, string, models.UploadRequest) (models.UploadSession, error)
	Get(context.Context, string, string) (models.UploadSession, error)
	Sign(context.Context, string, string, int, string) (models.SignedUpload, error)
	Parts(context.Context, string, string) ([]models.UploadPart, error)
	Complete(context.Context, string, string) (models.FileEntry, error)
	Abort(context.Context, string, string) error
	LegacyUpload(context.Context, string, models.UploadRequest, io.Reader) (models.FileEntry, error)
}

// FileHandler connects HTTP file operations to business and persistence boundaries.
type FileHandler struct {
	legacySlots   chan struct{}
	uploads       uploadWorkflow
	metadataStore fileMetadata
	s3Storage     *storage.S3Store
	logger        *slog.Logger
}

// NewFileHandler creates a file handler with the provided dependencies
func NewFileHandler(
	metadataStore fileMetadata,
	s3Storage *storage.S3Store,
	logger *slog.Logger,
	uploads *services.UploadService,
) *FileHandler {
	return &FileHandler{
		legacySlots:   make(chan struct{}, 8),
		uploads:       uploads,
		metadataStore: metadataStore,
		s3Storage:     s3Storage,
		logger:        logger,
	}
}

// FileList returns authenticated user files with optional folder filtering
func (h *FileHandler) FileList(c fiber.Ctx) error {
	userID := middleware.UserIDFromContext(c.Context())
	folderID := models.NormalizeFolderID(c.Query("folder_id"))

	limit, offset := 200, 0
	if raw := c.Query("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 1000 {
			httpresponse.WriteError(c, 400, "validation_error", "limit must be between 1 and 1000")
			return nil
		}
		limit = value
	}
	if raw := c.Query("offset"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 0 || value > 1000000 {
			httpresponse.WriteError(c, 400, "validation_error", "invalid offset")
			return nil
		}
		offset = value
	}
	entries, total, err := h.metadataStore.ListFilesPage(c.Context(), userID, folderID, limit, offset)
	if err != nil {
		h.logger.Error("failed to retrieve file list", "user_id", userID, "folder_id", folderID, "err", err)
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
			"error":   "internal_error",
			"message": "failed to retrieve file list",
		})
	}

	return c.Status(fiber.StatusOK).JSON(models.FileListResponse{
		Files: entries,
		Total: total,
		Limit: limit, Offset: offset,
	})
}

// UploadFile preserves the legacy multipart contract for small uploads only.
func (h *FileHandler) UploadFile(c fiber.Ctx) {
	select {
	case h.legacySlots <- struct{}{}:
		defer func() { <-h.legacySlots }()
	case <-c.Context().Done():
		httpresponse.WriteError(c, 503, "upload_busy", "upload capacity is busy")
		return
	}
	c.Set("Deprecation", "true")
	c.Set("Link", "</api/files/uploads>; rel=\"successor-version\"")

	limit := h.uploads.Settings().LegacyMaxBytes
	req := c.Request()
	// Limit parsing before MultipartForm can spill a large request to disk.
	if req.Header.ContentLength() < 0 || int64(req.Header.ContentLength()) > limit+(1<<20) {
		httpresponse.WriteError(c, 413, "too_large", "use /api/files/uploads for large files")
		return
	}
	form, err := req.MultipartForm()
	if err != nil {
		httpresponse.WriteError(c, 400, "invalid_body", "invalid multipart form")
		return
	}
	defer form.RemoveAll()
	header, err := c.FormFile("file")
	if err != nil {
		httpresponse.WriteError(c, 400, "missing_file", "file is required")
		return
	}
	if header.Size > limit {
		h.uploadError(c, services.ErrFileTooLarge)
		return
	}
	file, err := header.Open()
	if err != nil {
		h.uploadError(c, err)
		return
	}
	defer file.Close()
	sample := make([]byte, 512)
	n, err := file.Read(sample)
	if err != nil && !errors.Is(err, io.EOF) {
		h.uploadError(c, err)
		return
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		h.uploadError(c, err)
		return
	}
	entry, err := h.uploads.LegacyUpload(c.Context(), middleware.UserIDFromContext(c.Context()), models.UploadRequest{Name: header.Filename, FolderID: c.Query("folder_id"), Size: header.Size, ContentType: http.DetectContentType(sample[:n])}, file)
	if err != nil {
		h.uploadError(c, err)
		return
	}
	httpresponse.WriteJSON(c, 201, entry)
}

// DownloadFile sends the contents of a file to its owner
func (h *FileHandler) DownloadFile(c fiber.Ctx) {
	userID := middleware.UserIDFromContext(c.Context())
	fileID := strings.TrimSpace(c.Params("fileID"))
	if fileID == "" {
		httpresponse.WriteError(c, fiber.StatusBadRequest, "missing_param", "fileID is missing")
		return
	}

	entry, err := h.metadataStore.GetFile(c.Context(), userID, fileID)
	if err != nil {
		h.handleFileLookupError(c, "failed to retrieve file", fileID, err)
		return
	}
	if entry.Status != models.FileApproved {
		httpresponse.WriteError(c, fiber.StatusConflict, "file_unavailable", "file is not approved")
		return
	}
	h.streamFile(c, entry)
}

// DownloadPublicFile sends a public file without authentication
func (h *FileHandler) DownloadPublicFile(c fiber.Ctx) {
	fileID := strings.TrimSpace(c.Params("fileID"))
	if fileID == "" {
		httpresponse.WriteError(c, fiber.StatusBadRequest, "missing_param", "fileID is missing")
		return
	}

	entry, err := h.metadataStore.GetPublicFile(c.Context(), fileID)
	if err != nil {
		h.handleFileLookupError(c, "failed to retrieve public file", fileID, err)
		return
	}
	h.streamFile(c, entry)
}

func (h *FileHandler) streamFile(c fiber.Ctx, entry models.FileEntry) {
	rangeHeader := c.Get("Range")
	etag := ""
	if entry.SHA256 != "" {
		etag = "\"" + entry.SHA256 + "\""
		c.Set("ETag", etag)
	}
	if value := c.Get("If-Range"); value != "" && value != etag && value != entry.UploadedAt.UTC().Format(http.TimeFormat) {
		rangeHeader = ""
	}
	requested, err := services.ParseByteRange(rangeHeader, entry.Size)
	c.Set("Accept-Ranges", "bytes")
	if err != nil {
		c.Set("Content-Range", fmt.Sprintf("bytes */%d", entry.Size))
		httpresponse.WriteError(c, 416, "invalid_range", "range not satisfiable")
		return
	}
	rangeValue := ""
	length := entry.Size
	if requested != nil {
		rangeValue = fmt.Sprintf("bytes=%d-%d", requested.Start, requested.End)
		length = requested.End - requested.Start + 1
	}
	ctx, cancel := context.WithTimeout(c.Context(), 6*time.Hour)
	body, size, err := h.s3Storage.DownloadRange(ctx, fileObjectKey(entry.OwnerID, entry.ID), rangeValue)
	if err != nil {
		cancel()
		h.logger.LogAttrs(c.Context(), slog.LevelError, "failed to open download", append(storage.ErrorLogAttrs(err), slog.String("file_id", entry.ID))...)
		httpresponse.WriteError(c, 503, "storage_unavailable", "failed to open download")
		return
	}
	if size != length {
		body.Close()
		cancel()
		httpresponse.WriteError(c, 503, "size_mismatch", "stored object length mismatch")
		return
	}
	stream := &downloadStream{ReadCloser: body, cancel: cancel}
	contentType := entry.ContentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	c.Set("Content-Type", contentType)
	c.Set("X-Content-Type-Options", "nosniff")
	c.Set("Cache-Control", "private, no-store")
	c.Set("Last-Modified", entry.UploadedAt.UTC().Format(http.TimeFormat))
	c.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": entry.OriginalName}))
	if requested != nil {
		c.Status(206)
		c.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", requested.Start, requested.End, entry.Size))
	}
	if err := c.SendStream(stream, int(length)); err != nil {
		stream.Close()
		h.logger.Error("file streaming failed", "file_id", entry.ID)
	}
}

type downloadStream struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (s *downloadStream) Close() error { s.cancel(); return s.ReadCloser.Close() }

// GetPublicFileInfo returns metadata for a public file
func (h *FileHandler) GetPublicFileInfo(c fiber.Ctx) {
	fileID := strings.TrimSpace(c.Params("fileID"))
	if fileID == "" {
		httpresponse.WriteError(c, fiber.StatusBadRequest, "missing_param", "fileID is missing")
		return
	}

	entry, err := h.metadataStore.GetPublicFile(c.Context(), fileID)
	if err != nil {
		h.handleFileLookupError(c, "failed to retrieve public file info", fileID, err)
		return
	}
	httpresponse.WriteJSON(c, fiber.StatusOK, entry)
}

// FileInfo returns metadata for a file owned by the user
func (h *FileHandler) FileInfo(c fiber.Ctx) {
	userID := middleware.UserIDFromContext(c.Context())
	fileID := strings.TrimSpace(c.Params("fileID"))
	if fileID == "" {
		httpresponse.WriteError(c, fiber.StatusBadRequest, "missing_param", "fileID is missing")
		return
	}

	entry, err := h.metadataStore.GetFile(c.Context(), userID, fileID)
	if err != nil {
		h.handleFileLookupError(c, "failed to retrieve file info", fileID, err)
		return
	}
	httpresponse.WriteJSON(c, fiber.StatusOK, entry)
}

// DeleteFiles returns one result per item after durable logical deletion.
func (h *FileHandler) DeleteFiles(c fiber.Ctx) {
	ids := strings.Split(c.Params("fileIDs"), ",")
	if len(ids) > 100 {
		httpresponse.WriteError(c, 400, "validation_error", "at most 100 files per request")
		return
	}
	results := make([]map[string]any, 0, len(ids))
	failed := false
	for _, id := range ids {
		id = strings.TrimSpace(id)
		code := 202
		var err error
		if !services.ValidID(id) {
			code = 400
		} else {
			err = h.metadataStore.RequestFileDeletion(c.Context(), middleware.UserIDFromContext(c.Context()), id)
			if errors.Is(err, storage.ErrFileNotFound) {
				code = 404
			} else if err != nil {
				code = 503
			}
		}
		if code >= 400 {
			failed = true
		}
		results = append(results, map[string]any{"id": id, "status": code})
	}
	status := fiber.StatusOK
	if failed {
		status = 207
		if len(results) == 1 {
			status = results[0]["status"].(int)
		}
	}
	httpresponse.WriteJSON(c, status, fiber.Map{"message": "deletion results", "results": results})
}

// ChangeFilePermission changes whether an owned file is public
func (h *FileHandler) ChangeFilePermission(c fiber.Ctx) {
	userID := middleware.UserIDFromContext(c.Context())
	fileID := strings.TrimSpace(c.Params("fileID"))
	if fileID == "" {
		httpresponse.WriteError(c, fiber.StatusBadRequest, "missing_param", "fileID is missing")
		return
	}

	isPublic, err := strconv.ParseBool(strings.TrimSpace(c.Params("isPublic")))
	if err != nil {
		httpresponse.WriteError(c, fiber.StatusBadRequest, "validation_error", "isPublic must be true or false")
		return
	}

	entry, err := h.metadataStore.GetFile(c.Context(), userID, fileID)
	if err != nil {
		h.handleFileLookupError(c, "failed to retrieve file", fileID, err)
		return
	}
	if entry.Status != models.FileApproved {
		httpresponse.WriteError(c, fiber.StatusConflict, "file_unavailable", "file is not approved")
		return
	}

	if err := h.metadataStore.UpdateFilePermission(c.Context(), userID, fileID, isPublic); err != nil {
		h.handleFileLookupError(c, "file permission update failed", fileID, err)
		return
	}

	h.logger.Info("file permissions updated", "file_id", fileID, "user_id", userID, "is_public", isPublic)
	httpresponse.WriteJSON(c, fiber.StatusOK, models.SuccessResponse{Message: "access permissions updated"})
}

func (h *FileHandler) handleFileLookupError(
	c fiber.Ctx,
	logMessage string,
	fileID string,
	err error,
) {
	if errors.Is(err, storage.ErrFileNotFound) {
		httpresponse.WriteError(c, fiber.StatusNotFound, "not_found", "file not found")
		return
	}
	h.logger.Error(logMessage, "file_id", fileID, "err", err)
	httpresponse.WriteError(c, fiber.StatusInternalServerError, "internal_error", "internal server error")
}

func fileObjectKey(ownerID, fileID string) string {
	return path.Join("users", ownerID, "files", fileID)
}

func safeName(value, fallback string) string {
	value = strings.TrimSpace(filepath.Base(strings.ReplaceAll(value, "\\", "/")))
	if value == "" || value == "." || value == ".." {
		return fallback
	}
	return value
}
