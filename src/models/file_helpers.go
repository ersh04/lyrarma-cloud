package models

// FileStatus describes the current file state
type FileStatus string

const (
	// FileDeleting hides files while durable cleanup is pending.
	FileDeleting  FileStatus = "deleting"
	FileUploading FileStatus = "uploading"
	FileScanning  FileStatus = "scanning"
	FileApproved  FileStatus = "approved"
	FileBlocked   FileStatus = "blocked"
	FileFailed    FileStatus = "scan_failed"
)

// Valid reports whether the file status can be stored
func (status FileStatus) Valid() bool {
	switch status {
	case FileDeleting, FileUploading, FileScanning, FileApproved, FileBlocked, FileFailed:
		return true
	default:
		return false
	}
}
