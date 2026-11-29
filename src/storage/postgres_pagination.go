package storage

import (
	"context"
	"fmt"

	"github.com/lyrarma/cloud-api/src/models"
)

// ListFilesPage returns a stable, bounded page and the total visible file count.
func (s *SQLStore) ListFilesPage(ctx context.Context, owner, folder string, limit, offset int) ([]models.FileEntry, int, error) {
	if limit < 1 || limit > 1000 || offset < 0 {
		return nil, 0, fmt.Errorf("invalid pagination")
	}
	rows, err := s.db.Query(ctx, listOwnedFilesSQL+` LIMIT $3 OFFSET $4`, owner, models.NormalizeFolderID(folder), limit, offset)
	if err != nil {
		return nil, 0, err
	}
	entries := make([]models.FileEntry, 0)
	for rows.Next() {
		entry, err := scanFile(rows)
		if err != nil {
			rows.Close()
			return nil, 0, err
		}
		entries = append(entries, entry)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, 0, err
	}
	var total int
	err = s.db.QueryRow(ctx, `SELECT COUNT(*) FROM files WHERE owner_id=$1 AND folder_id=$2 AND status <> 'deleting'`, owner, models.NormalizeFolderID(folder)).Scan(&total)
	return entries, total, err
}

// FilesInFolderTree avoids loading every user file for a public folder archive.
func (s *SQLStore) FilesInFolderTree(ctx context.Context, owner, folder string) ([]models.FileEntry, error) {
	rows, err := s.db.Query(ctx, `WITH RECURSIVE tree AS (SELECT id FROM folders WHERE id=$2 AND owner_id=$1 UNION SELECT f.id FROM folders f JOIN tree t ON f.parent_id=t.id WHERE f.owner_id=$1) SELECT id,owner_id,folder_id,original_name,size,content_type,is_public,status,detected_content_type,sha256,status_reason,uploaded_at FROM files WHERE owner_id=$1 AND status='approved' AND folder_id IN (SELECT id FROM tree) ORDER BY uploaded_at,id`, owner, folder)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	files := make([]models.FileEntry, 0)
	for rows.Next() {
		file, err := scanFile(rows)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	return files, rows.Err()
}
