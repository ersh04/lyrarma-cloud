package storage

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/lyrarma/cloud-api/src/models"
)

func uploadTestStore(t *testing.T, legacy bool) *SQLStore {
	t.Helper()
	dsn := os.Getenv("LYRARMA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set LYRARMA_TEST_DATABASE_URL for real PostgreSQL upload tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	id, err := randomUserID()
	if err != nil {
		t.Fatal(err)
	}
	name := "upload_test_" + id
	schema := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = name
	cfg.MaxConns = 32
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
		admin.Close()
	})
	if legacy {
		_, err := pool.Exec(ctx, `CREATE TABLE users(id TEXT PRIMARY KEY,created_at TIMESTAMPTZ NOT NULL);INSERT INTO users VALUES('legacy',NOW());CREATE TABLE files(id TEXT PRIMARY KEY,owner_id TEXT NOT NULL REFERENCES users(id),folder_id TEXT NOT NULL DEFAULT 'root',original_name TEXT NOT NULL,size BIGINT NOT NULL,content_type TEXT NOT NULL,is_public BOOLEAN NOT NULL DEFAULT FALSE,uploaded_at TIMESTAMPTZ NOT NULL);INSERT INTO files VALUES('old','legacy','root','existing.txt',12,'text/plain',TRUE,NOW())`)
		if err != nil {
			t.Fatal(err)
		}
	}
	if legacy {
		for _, sql := range []string{createUploadReservationsTableSQL, createUploadSessionsTableSQL, createFilePartsTableSQL} {
			if _, err := pool.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := pool.Exec(ctx, `INSERT INTO upload_reservations VALUES('legacy-reservation','legacy',8,NOW());INSERT INTO upload_sessions(id,file_id,owner_id,reservation_id,original_name,content_type,expected_size,part_size,object_key) VALUES('legacy-session','legacy-file','legacy','legacy-reservation','partial.bin','application/octet-stream',8,5242880,'legacy-partial-key');INSERT INTO file_parts(file_id,part_number,etag) VALUES('legacy-file',1,'opaque-etag')`); err != nil {
			t.Fatal(err)
		}
	}

	store := &SQLStore{db: pool}
	if err := store.init(); err != nil {
		t.Fatal(err)
	}
	return store
}

func testSession(t *testing.T, owner string, size int64) models.UploadSession {
	t.Helper()
	id, err := randomUserID()
	if err != nil {
		t.Fatal(err)
	}
	fileID, err := randomUserID()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	return models.UploadSession{ID: id, FileID: fileID, OwnerID: owner, FolderID: "root", ReservationID: id, OriginalName: "test.bin", ContentType: "application/octet-stream", ExpectedSize: size, PartSize: 5 << 20, ObjectKey: models.FileObjectKey(owner, fileID), Mode: "multipart", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
}

func TestPostgresUploadMigrationsPreserveLegacyData(t *testing.T) {
	s := uploadTestStore(t, true)
	ctx := context.Background()
	if err := s.init(); err != nil {
		t.Fatal("migration replay", err)
	}
	file, err := s.GetPublicFile(ctx, "old")
	if err != nil || file.Size != 12 || file.Status != models.FileApproved {
		t.Fatalf("legacy data changed: %+v %v", file, err)
	}

	existing, err := s.GetUpload(ctx, "legacy", "legacy-session")
	if err != nil || existing.Status != models.UploadInitializing || existing.ExpectedSize != 8 {
		t.Fatal("existing upload metadata lost", err)
	}
	empty := testSession(t, "legacy", 0)
	empty.Mode = "put"
	if err := s.CreateUpload(ctx, empty, 100, 32); err != nil {
		t.Fatal("existing positive-only size constraint was not migrated", err)
	}
	var versions int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&versions); err != nil || versions != 1 {
		t.Fatalf("migration ledger: %d %v", versions, err)
	}
}

func TestPostgresConcurrentUploadQuota(t *testing.T) {
	s := uploadTestStore(t, false)
	ctx := context.Background()
	if _, err := s.EnsureUserProfile(models.UserProfile{ID: "owner", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	sessions := make([]models.UploadSession, 24)
	for i := range sessions {
		sessions[i] = testSession(t, "owner", 10)
	}
	var workers sync.WaitGroup
	results := make(chan error, len(sessions))
	start := make(chan struct{})
	for _, u := range sessions {
		workers.Add(1)
		go func() { defer workers.Done(); <-start; results <- s.CreateUpload(ctx, u, 100, 32) }()
	}
	close(start)
	workers.Wait()
	close(results)
	accepted := 0
	for err := range results {
		if err == nil {
			accepted++
		} else if !errors.Is(err, ErrStorageQuotaExceeded) {
			t.Fatal(err)
		}
	}
	used, reserved, err := s.StorageUsage(ctx, "owner")
	if err != nil || accepted != 10 || used != 0 || reserved != 100 {
		t.Fatalf("quota race: accepted=%d used=%d reserved=%d %v", accepted, used, reserved, err)
	}
	var count int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM upload_sessions`).Scan(&count); err != nil || count != 10 {
		t.Fatal("session and reservation not atomic", count, err)
	}
}

func TestPostgresUploadCommitAndDeletion(t *testing.T) {
	s := uploadTestStore(t, false)
	ctx := context.Background()
	s.EnsureUserProfile(models.UserProfile{ID: "owner", CreatedAt: time.Now()})
	u := testSession(t, "owner", 10)
	if err := s.CreateUpload(ctx, u, 100, 2); err != nil {
		t.Fatal(err)
	}
	if err := s.ReleaseUploadReservation(ctx, "owner", u.ReservationID); err != nil {
		t.Fatal(err)
	}
	_, reserved, _ := s.StorageUsage(ctx, "owner")
	if reserved != 10 {
		t.Fatal("active reservation was released")
	}
	if _, err := s.GetUpload(ctx, "foreign", u.ID); !errors.Is(err, ErrUploadNotFound) {
		t.Fatal("IDOR", err)
	}
	if err := s.SetUploadReady(ctx, u, "s3-test-upload"); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginUploadCompletion(ctx, u, []models.UploadPart{{Number: 1, ETag: "opaque", Size: 10}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitUpload(ctx, u, 11); err == nil {
		t.Fatal("size mismatch was committed")
	}
	var workers sync.WaitGroup
	results := make(chan error, 8)
	for range 8 {
		workers.Add(1)
		go func() { defer workers.Done(); _, err := s.CommitUpload(ctx, u, 10); results <- err }()
	}
	workers.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	used, reserved, err := s.StorageUsage(ctx, "owner")
	if err != nil || used != 10 || reserved != 0 {
		t.Fatal("duplicate quota charge", used, reserved, err)
	}
	file, err := s.GetFile(ctx, "owner", u.FileID)
	if err != nil || file.Status != models.FileUploading {
		t.Fatal("file bypassed quarantine", err)
	}
	if _, err := s.GetPublicFile(ctx, u.FileID); !errors.Is(err, ErrFileNotFound) {
		t.Fatal("unapproved file became public")
	}
	if err := s.RequestFileDeletion(ctx, "foreign", u.FileID); !errors.Is(err, ErrUserNotFound) {
		t.Fatal("foreign deletion", err)
	}
	if err := s.RequestFileDeletion(ctx, "owner", u.FileID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetFile(ctx, "owner", u.FileID); !errors.Is(err, ErrFileNotFound) {
		t.Fatal("deleting file remained accessible")
	}
	used, _, _ = s.StorageUsage(ctx, "owner")
	if used != 10 {
		t.Fatal("physical deletion did not retain quota")
	}
	jobs, err := s.PendingDeletions(ctx, 10)
	if err != nil || len(jobs) != 1 {
		t.Fatal("missing deletion obligation", err)
	}
	if err := s.FinishDeletion(ctx, jobs[0]); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishDeletion(ctx, jobs[0]); err != nil {
		t.Fatal("non-idempotent deletion", err)
	}
	if err := s.RequestFileDeletion(ctx, "owner", u.FileID); err != nil {
		t.Fatal("tombstone lost", err)
	}
	used, reserved, _ = s.StorageUsage(ctx, "owner")
	if used != 0 || reserved != 0 {
		t.Fatal("quota not released")
	}
}

func TestPostgresFolderDeletionAndFinalization(t *testing.T) {
	s := uploadTestStore(t, false)
	ctx := context.Background()
	s.EnsureUserProfile(models.UserProfile{ID: "owner", CreatedAt: time.Now()})
	folderID, _ := randomUserID()
	if err := s.CreateFolder(ctx, models.FolderEntry{ID: folderID, OwnerID: "owner", ParentID: "root", Name: "folder", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	a := testSession(t, "owner", 10)
	a.FolderID = folderID
	b := testSession(t, "owner", 20)
	b.FolderID = folderID
	for _, u := range []models.UploadSession{a, b} {
		if err := s.CreateUpload(ctx, u, 100, 10); err != nil {
			t.Fatal(err)
		}
		if err := s.SetUploadReady(ctx, u, u.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.BeginUploadCompletion(ctx, b, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteFolder(ctx, "owner", folderID, time.Hour); err != nil {
		t.Fatal(err)
	}
	current, err := s.GetUpload(ctx, "owner", a.ID)
	if err != nil || current.Status != models.UploadAborted {
		t.Fatal("active upload not canceled", err)
	}
	entry, err := s.CommitUpload(ctx, b, 20)
	if err != nil || entry.FolderID != "root" {
		t.Fatal("completed bytes lost with removed folder", err)
	}
	if err := s.CreateUpload(ctx, testSessionWithFolder(t, folderID), 100, 10); !errors.Is(err, ErrFolderNotFound) {
		t.Fatal("upload into removed folder", err)
	}
}
func testSessionWithFolder(t *testing.T, folder string) models.UploadSession {
	u := testSession(t, "owner", 10)
	u.FolderID = folder
	return u
}

func TestPostgresCrossInstanceOperationLock(t *testing.T) {
	s := uploadTestStore(t, false)
	ctx := context.Background()
	unlock, err := s.LockOperation(ctx, "shared-test")
	if err != nil {
		t.Fatal(err)
	}
	if release, err := s.LockOperation(ctx, "shared-test"); !errors.Is(err, ErrUploadConflict) {
		if release != nil {
			release()
		}
		t.Fatal("parallel worker obtained lock", err)
	}
	unlock()
	release, err := s.LockOperation(ctx, "shared-test")
	if err != nil {
		t.Fatal("released operation cannot resume", err)
	}
	release()
}

func TestPostgresScannerCleanupIsAtomic(t *testing.T) {
	s := uploadTestStore(t, false)
	ctx := context.Background()
	if _, err := s.EnsureUserProfile(models.UserProfile{ID: "owner", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for _, status := range []models.FileStatus{models.FileApproved, models.FileBlocked, models.FileFailed} {
		u := testSession(t, "owner", 10)
		if err := s.CreateUpload(ctx, u, 100, 32); err != nil {
			t.Fatal(err)
		}
		if err := s.SetUploadReady(ctx, u, u.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.BeginUploadCompletion(ctx, u, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CommitUpload(ctx, u, 10); err != nil {
			t.Fatal(err)
		}
		entry, started, found, err := s.ClaimFileForScan(ctx, time.Now().Add(-time.Hour))
		if err != nil || !found || entry.ID != u.FileID {
			t.Fatal("scan claim", err)
		}
		if err := s.CompleteFileScan(ctx, u.FileID, status, "text/plain", "digest", "", started); err != nil {
			t.Fatal(err)
		}
		jobs, err := s.PendingObjectCleanups(ctx, 10)
		if err != nil {
			t.Fatal(err)
		}
		expected := 1
		if status == models.FileBlocked {
			expected = 2
		}
		if len(jobs) != expected {
			t.Fatalf("status %s cleanup jobs %d", status, len(jobs))
		}
		for _, job := range jobs {
			allowed, err := s.ObjectCleanupAllowed(ctx, job)
			if err != nil || !allowed {
				t.Fatal("invalid cleanup protection", err)
			}
			if status == models.FileApproved && job.Bucket != "quarantine" {
				t.Fatal("approved production object queued for deletion")
			}
			if err := s.RetryObjectCleanup(ctx, job); err != nil {
				t.Fatal("retry SQL", err)
			}
			if err := s.FinishObjectCleanup(ctx, job); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.CompleteFileScan(ctx, u.FileID, status, "text/plain", "digest", "", started); !errors.Is(err, ErrFileScanNotPending) {
			t.Fatal("duplicate scan result accepted", err)
		}
	}
}

func TestPostgresAbortRetainsQuotaUntilCleanup(t *testing.T) {
	s := uploadTestStore(t, false)
	ctx := context.Background()
	if _, err := s.EnsureUserProfile(models.UserProfile{ID: "owner", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	u := testSession(t, "owner", 10)
	if err := s.CreateUpload(ctx, u, 100, 1); err != nil {
		t.Fatal(err)
	}
	u.Status = models.UploadInitializing
	if err := s.StopUpload(ctx, u, models.UploadAborted, time.Hour); err != nil {
		t.Fatal(err)
	}
	current, err := s.GetUpload(ctx, "owner", u.ID)
	if err != nil || current.Status != models.UploadAborted || time.Until(current.CleanupAfter) < 59*time.Minute {
		t.Fatal("abort grace", err)
	}
	if err := s.FinishUploadCleanup(ctx, current); !errors.Is(err, ErrUploadConflict) {
		t.Fatal("early cleanup released reservation", err)
	}
	if err := s.RetryUpload(ctx, current); err != nil {
		t.Fatal("upload retry SQL", err)
	}
	if _, err := s.db.Exec(ctx, `UPDATE upload_sessions SET cleanup_after=NOW()-INTERVAL '1 second' WHERE id=$1`, u.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishUploadCleanup(ctx, current); err != nil {
		t.Fatal(err)
	}
	_, reserved, err := s.StorageUsage(ctx, "owner")
	if err != nil || reserved != 0 {
		t.Fatal("cleanup failed to release quota", reserved, err)
	}
}

func TestPostgresLegacyProfileReconciliationIsOneTime(t *testing.T) {
	cloud := uploadTestStore(t, false)
	ctx := context.Background()
	nameID, err := randomUserID()
	if err != nil {
		t.Fatal(err)
	}
	schema := "legacy_auth_test_" + nameID
	if _, err := cloud.db.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	cfg := cloud.db.Config()
	cfg.ConnConfig.RuntimeParams = map[string]string{"search_path": schema}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := cloud.db.Exec(ctx, "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	users := &UserStore{db: pool, defaultPlan: "user", configuredPlans: []string{"user", "premium"}, planNames: map[string]struct{}{"user": {}, "premium": {}}}
	if err := users.init(); err != nil {
		t.Fatal(err)
	}
	if err := users.finalizeSchema(ctx); err != nil {
		t.Fatal(err)
	}
	owner, _ := randomUserID()
	if err := users.CreateUser(models.User{ID: owner, Username: "alice", Email: "alice@example.test", Password: "stored-hash", Plan: []string{"user"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := cloud.EnsureUserProfile(models.UserProfile{ID: owner, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := cloud.db.Exec(ctx, `ALTER TABLE users ADD COLUMN username TEXT,ADD COLUMN plan TEXT;UPDATE users SET username='alice',plan='premium'`); err != nil {
		t.Fatal(err)
	}
	if err := ReconcileUserProfiles(ctx, cloud, users); err != nil {
		t.Fatal(err)
	}
	if _, err := users.db.Exec(ctx, `UPDATE users SET username='renamed',plan=ARRAY['user'] WHERE id=$1`, owner); err != nil {
		t.Fatal(err)
	}
	if err := ReconcileUserProfiles(ctx, cloud, users); err != nil {
		t.Fatal("restart reapplied stale legacy identity", err)
	}
	plans, err := users.GetUserPlans(ctx, owner)
	if err != nil || len(plans) != 1 || plans[0] != "user" {
		t.Fatal("stale legacy privilege was restored", plans, err)
	}
	var retained string
	if err := cloud.db.QueryRow(ctx, `SELECT plan FROM users WHERE id=$1`, owner).Scan(&retained); err != nil || retained != "premium" {
		t.Fatal("legacy review data was destroyed", err)
	}
}
