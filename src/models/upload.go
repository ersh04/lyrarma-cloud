package models

import (
	"path"
	"time"
)

// UploadStatus describes the durable upload state, independently of scanning.
type UploadStatus string

const (
	// UploadInitializing reserves quota before any S3 mutation.
	UploadInitializing UploadStatus = "initializing"
	// UploadUploading permits issuing new upload capabilities.
	UploadUploading UploadStatus = "uploading"
	// UploadFinalizing freezes the manifest and permits idempotent reconciliation.
	UploadFinalizing UploadStatus = "finalizing"
	// UploadCompleted means metadata and quota were committed atomically.
	UploadCompleted UploadStatus = "completed"
	// UploadAborted disables new capabilities while cleanup retains the reservation.
	UploadAborted UploadStatus = "aborted"
	// UploadFailed retains recoverable state for cleanup after validation failure.
	UploadFailed UploadStatus = "failed"
)

// CanTransition checks the upload state machine; terminal states cannot be reopened.
func (s UploadStatus) CanTransition(next UploadStatus) bool {
	switch s {
	case UploadInitializing:
		return next == UploadUploading || next == UploadAborted || next == UploadFailed
	case UploadUploading:
		return next == UploadFinalizing || next == UploadAborted || next == UploadFailed
	case UploadFinalizing:
		return next == UploadCompleted || next == UploadFailed
	}
	return false
}

// UploadSession stores everything required to recover without the originating client.
type UploadSession struct {
	ID             string       `json:"id"`
	FileID         string       `json:"file_id"`
	OwnerID        string       `json:"-"`
	FolderID       string       `json:"folder_id"`
	ReservationID  string       `json:"-"`
	OriginalName   string       `json:"original_name"`
	ContentType    string       `json:"content_type"`
	ExpectedSize   int64        `json:"expected_size"`
	PartSize       int64        `json:"part_size"`
	ObjectKey      string       `json:"-"`
	S3UploadID     string       `json:"-"`
	Status         UploadStatus `json:"status"`
	CreatedAt      time.Time    `json:"created_at"`
	UpdatedAt      time.Time    `json:"updated_at"`
	ExpiresAt      time.Time    `json:"expires_at"`
	CompletedAt    *time.Time   `json:"completed_at,omitempty"`
	Mode           string       `json:"mode"`
	ExpectedSHA256 string       `json:"sha256,omitempty"`
	ChecksumSHA256 bool         `json:"checksum_sha256"`
	Parts          []UploadPart `json:"-"`
	SignedUntil    time.Time    `json:"-"`
	CleanupAfter   time.Time    `json:"-"`
	Attempts       int          `json:"-"`
}

// PartCount returns the required number of consecutive parts, including an empty PUT.
func (s UploadSession) PartCount() int {
	if s.Mode != "multipart" {
		return 1
	}
	return int(1 + (s.ExpectedSize-1)/s.PartSize)
}

// PartBytes returns the exact signed length for a validated part number.
func (s UploadSession) PartBytes(number int) (int64, bool) {
	if number < 1 || number > s.PartCount() {
		return 0, false
	}
	if s.Mode != "multipart" {
		return s.ExpectedSize, true
	}
	if number == s.PartCount() {
		return s.ExpectedSize - int64(number-1)*s.PartSize, true
	}
	return s.PartSize, true
}

// UploadPart is S3's authoritative part metadata; ETag is an opaque identifier.
type UploadPart struct {
	Number int    `json:"number"`
	Size   int64  `json:"size"`
	ETag   string `json:"etag"`
	SHA256 string `json:"sha256,omitempty"`
}

// UploadRequest contains untrusted client metadata; size is verified against S3.
type UploadRequest struct {
	Name        string `json:"name"`
	FolderID    string `json:"folder_id"`
	Size        int64  `json:"size"`
	ContentType string `json:"content_type"`
	SHA256      string `json:"sha256,omitempty"`
}

// SignedUpload describes an expiring capability without persisting its URL.
type SignedUpload struct {
	URL       string            `json:"url"`
	Method    string            `json:"method"`
	Headers   map[string]string `json:"headers"`
	ExpiresAt time.Time         `json:"expires_at"`
	Size      int64             `json:"size"`
}

// FileObjectKey generates server-controlled keys shared by scanning and deletion.
func FileObjectKey(ownerID, fileID string) string {
	return path.Join("users", ownerID, "files", fileID)
}
