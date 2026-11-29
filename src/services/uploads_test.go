package services

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyrarma/cloud-api/src/config"
	"github.com/lyrarma/cloud-api/src/models"
	"github.com/lyrarma/cloud-api/src/storage"
)

func TestValidateUploadRequest(t *testing.T) {
	for _, test := range []struct {
		name string
		r    models.UploadRequest
		bad  bool
	}{
		{"safe basename", models.UploadRequest{Name: "../../photo.jpg", Size: 1}, false},
		{"windows basename", models.UploadRequest{Name: `C:\folder\photo.jpg`, Size: 1}, false},
		{"empty file", models.UploadRequest{Name: "empty", Size: 0}, false},
		{"control characters", models.UploadRequest{Name: "photo\n.jpg", Size: 1}, true},
		{"invalid MIME", models.UploadRequest{Name: "file", ContentType: "bad\r\ntype"}, true},
		{"negative", models.UploadRequest{Name: "file", Size: -1}, true},
		{"bad digest", models.UploadRequest{Name: "file", SHA256: "etag"}, true},
		{"foreign folder path", models.UploadRequest{Name: "file", FolderID: "../root"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			r, err := ValidateUploadRequest(test.r)
			if (err != nil) != test.bad {
				t.Fatalf("%+v: %v", r, err)
			}
			if err == nil && strings.ContainsAny(r.Name, "/\\") {
				t.Fatal("filename retained path")
			}
		})
	}
}

func TestPartGeometry(t *testing.T) {
	for _, size := range []int64{0, 1, 64 << 20, 5 << 40} {
		part, err := ChoosePartSize(size, 32<<20)
		if err != nil {
			t.Fatal(err)
		}
		u := models.UploadSession{Mode: "multipart", PartSize: part, ExpectedSize: max(size, 1)}
		if u.PartCount() > 10000 || part < 5<<20 || part > 5<<30 {
			t.Fatal("S3 limits violated")
		}
		var total int64
		for i := 1; i <= u.PartCount(); i++ {
			n, ok := u.PartBytes(i)
			if !ok || n <= 0 {
				t.Fatal("invalid part")
			}
			total += n
		}
		if total != max(size, 1) {
			t.Fatal("incorrect total")
		}
		for _, i := range []int{-1, 0, u.PartCount() + 1} {
			if _, ok := u.PartBytes(i); ok {
				t.Fatal("invalid part accepted")
			}
		}
	}
	if _, err := ChoosePartSize((5<<40)+1, 32<<20); !errors.Is(err, ErrFileTooLarge) {
		t.Fatal("oversized accepted")
	}
}

func TestValidateManifest(t *testing.T) {
	u := models.UploadSession{Mode: "multipart", PartSize: 5 << 20, ExpectedSize: (5 << 20) + 2}
	good := []models.UploadPart{{Number: 1, Size: 5 << 20, ETag: `"opaque-one"`}, {Number: 2, Size: 2, ETag: `"opaque-two"`}}
	if err := ValidateUploadParts(u, good); err != nil {
		t.Fatal(err)
	}
	for _, parts := range [][]models.UploadPart{good[:1], {good[1], good[0]}, {{Number: 1, Size: 1, ETag: "x"}, good[1]}, {{Number: 1, Size: 5 << 20}, good[1]}} {
		if err := ValidateUploadParts(u, parts); err == nil {
			t.Fatal("invalid manifest accepted")
		}
	}
	u.ChecksumSHA256 = true
	if err := ValidateUploadParts(u, good); err == nil {
		t.Fatal("missing part checksums accepted")
	}
}

// workflowRepo injects lost acknowledgements at the persistence boundary.
// Real PostgreSQL isolation and S3 interoperability are verified by separate integration tests.
type workflowRepo struct {
	UploadRepository
	mu          sync.Mutex
	session     models.UploadSession
	entry       models.FileEntry
	commits     int
	released    bool
	commitError error
	loseAck     bool
	lock        sync.Mutex
}

func (r *workflowRepo) GetUpload(_ context.Context, owner, id string) (models.UploadSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if owner != r.session.OwnerID || id != r.session.ID {
		return models.UploadSession{}, storage.ErrUploadNotFound
	}
	return r.session, nil
}
func (r *workflowRepo) LockOperation(context.Context, string) (func(), error) {
	if !r.lock.TryLock() {
		return nil, storage.ErrUploadConflict
	}
	return r.lock.Unlock, nil
}
func (r *workflowRepo) GetFile(context.Context, string, string) (models.FileEntry, error) {
	return r.entry, nil
}
func (r *workflowRepo) BeginUploadCompletion(_ context.Context, u models.UploadSession, parts []models.UploadPart) error {
	r.session.Status = models.UploadFinalizing
	r.session.Parts = parts
	return nil
}
func (r *workflowRepo) CommitUpload(_ context.Context, u models.UploadSession, size int64) (models.FileEntry, error) {
	r.commits++
	if r.commitError != nil && !r.loseAck {
		return models.FileEntry{}, r.commitError
	}
	r.session.Status = models.UploadCompleted
	r.entry = models.FileEntry{ID: u.FileID, OwnerID: u.OwnerID, Size: size, Status: models.FileUploading}
	if r.loseAck {
		r.loseAck = false
		return models.FileEntry{}, r.commitError
	}
	return r.entry, nil
}
func (r *workflowRepo) StopUpload(_ context.Context, u models.UploadSession, next models.UploadStatus, _ time.Duration) error {
	if !u.Status.CanTransition(next) {
		return storage.ErrUploadConflict
	}
	r.session.Status = next
	return nil
}
func (r *workflowRepo) FinishUploadCleanup(context.Context, models.UploadSession) error {
	r.released = true
	return nil
}

type workflowObjects struct {
	UploadObjects
	exists      bool
	completeErr error
	abortErr    error
	deleteErr   error
	deletes     int
	parts       []models.UploadPart
}

func (o *workflowObjects) HeadUpload(_ context.Context, u models.UploadSession, _ string) (int64, string, error) {
	if !o.exists {
		return 0, "", storage.ErrObjectMissing
	}
	return u.ExpectedSize, "etag", nil
}
func (o *workflowObjects) ListUploadParts(context.Context, models.UploadSession) ([]models.UploadPart, error) {
	return o.parts, nil
}
func (o *workflowObjects) CompleteMultipart(context.Context, models.UploadSession) error {
	if o.completeErr == nil {
		o.exists = true
	}
	return o.completeErr
}
func (o *workflowObjects) AbortMultipart(context.Context, models.UploadSession) error {
	return o.abortErr
}
func (o *workflowObjects) DeleteQuarantineFile(context.Context, string) error {
	o.deletes++
	if o.deleteErr == nil {
		o.exists = false
	}
	return o.deleteErr
}
func (o *workflowObjects) UploadQuarantineFile(context.Context, string, io.Reader, string) error {
	return nil
}

func workflow(t *testing.T) (*UploadService, *workflowRepo, *workflowObjects) {
	t.Helper()
	id := strings.Repeat("a", 32)
	repo := &workflowRepo{session: models.UploadSession{ID: id, FileID: strings.Repeat("b", 32), OwnerID: "owner", Mode: "multipart", S3UploadID: "upload", ObjectKey: models.FileObjectKey("owner", strings.Repeat("b", 32)), PartSize: 5 << 20, ExpectedSize: 5 << 20, Status: models.UploadUploading, ExpiresAt: time.Now().Add(time.Hour)}}
	objects := &workflowObjects{parts: []models.UploadPart{{Number: 1, Size: 5 << 20, ETag: "opaque"}}}
	return NewUploadService(repo, objects, nil, config.UserLimitSet{}, config.DefaultUploadConfig()), repo, objects
}

func TestCompletionLostDatabaseAcknowledgement(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(map[bool]string{true: "committed", false: "not committed"}[committed], func(t *testing.T) {
			s, r, o := workflow(t)
			r.commitError = errors.New("connection lost after COMMIT")
			r.loseAck = committed
			if _, err := s.Complete(context.Background(), "owner", r.session.ID); err == nil {
				t.Fatal("fault was not injected")
			}
			if !o.exists || o.deletes != 0 || r.released {
				t.Fatal("uncertain commit caused destructive cleanup")
			}
			r.commitError = nil
			entry, err := s.Complete(context.Background(), "owner", r.session.ID)
			if err != nil || entry.Status != models.FileUploading {
				t.Fatalf("retry: %+v %v", entry, err)
			}
			expectedCommits := 2
			if committed {
				expectedCommits = 1
			}
			if r.commits != expectedCommits {
				t.Fatal("completed session was committed twice")
			}
		})
	}
}

func TestCompletionS3FailureRemainsRecoverable(t *testing.T) {
	s, r, o := workflow(t)
	o.completeErr = errors.New("S3 unavailable")
	if _, err := s.Complete(context.Background(), "owner", r.session.ID); err == nil {
		t.Fatal("expected failure")
	}
	if r.session.Status != models.UploadFinalizing || r.commits != 0 || o.deletes != 0 {
		t.Fatal("lost recovery state")
	}
	o.completeErr = nil
	if err := s.RecoverUpload(context.Background(), "owner", r.session.ID); err != nil || r.session.Status != models.UploadCompleted {
		t.Fatalf("recovery: %v", err)
	}
}

func TestCleanupFailureRetainsQuota(t *testing.T) {
	for _, abortFailure := range []bool{false, true} {
		s, r, o := workflow(t)
		r.session.Status = models.UploadAborted
		r.session.CleanupAfter = time.Now().Add(-time.Hour)
		if abortFailure {
			o.abortErr = errors.New("abort unavailable")
		} else {
			o.exists = true
			o.deleteErr = errors.New("delete unavailable")
		}
		if err := s.RecoverUpload(context.Background(), "owner", r.session.ID); err == nil || r.released {
			t.Fatal("failed cleanup released quota")
		}
		o.abortErr = nil
		o.deleteErr = nil
		if err := s.RecoverUpload(context.Background(), "owner", r.session.ID); err != nil || !r.released {
			t.Fatalf("cleanup retry: %v", err)
		}
	}
}

func TestCancellationAndOwnership(t *testing.T) {
	s, r, o := workflow(t)
	if _, err := s.Complete(context.Background(), "another-owner", r.session.ID); !errors.Is(err, storage.ErrUploadNotFound) {
		t.Fatal("foreign session accessible")
	}
	if err := s.Abort(context.Background(), "owner", r.session.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Abort(context.Background(), "owner", r.session.ID); err != nil {
		t.Fatal("cancellation is not idempotent")
	}
	if r.released || o.deletes != 0 {
		t.Fatal("cancellation prematurely released quota")
	}
	if _, err := s.Complete(context.Background(), "owner", r.session.ID); !errors.Is(err, storage.ErrUploadConflict) {
		t.Fatal("aborted upload finalized")
	}
}

func TestConcurrentCompletions(t *testing.T) {
	s, r, _ := workflow(t)
	var workers sync.WaitGroup
	results := make(chan error, 16)
	for range 16 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			_, err := s.Complete(context.Background(), "owner", r.session.ID)
			results <- err
		}()
	}
	workers.Wait()
	close(results)
	for err := range results {
		if err != nil && !errors.Is(err, storage.ErrUploadConflict) {
			t.Fatal(err)
		}
	}
	if r.commits != 1 {
		t.Fatalf("got %d commits", r.commits)
	}
}

func TestExpiredInvalidManifestDoesNotLeakReservationForever(t *testing.T) {
	service, repo, objects := workflow(t)
	repo.session.Status = models.UploadFinalizing
	repo.session.Parts = objects.parts
	repo.session.ExpiresAt = time.Now().Add(-2 * time.Hour)
	objects.completeErr = storage.ErrMultipartInvalid
	if err := service.RecoverUpload(context.Background(), "owner", repo.session.ID); err != nil {
		t.Fatal(err)
	}
	if repo.session.Status != models.UploadFailed || repo.commits != 0 || objects.deletes != 0 {
		t.Fatal("invalid manifest was not safely scheduled for terminal cleanup")
	}
}

type resumeProbe struct {
	UploadObjects
	headCalls, listCalls int
	failure              error
}

func (p *resumeProbe) HeadUpload(context.Context, models.UploadSession, string) (int64, string, error) {
	p.headCalls++
	return 0, "", p.failure
}
func (p *resumeProbe) ListUploadParts(context.Context, models.UploadSession) ([]models.UploadPart, error) {
	p.listCalls++
	return nil, p.failure
}

func TestPartsSkipsOnlyUnsignedFreshPUT(t *testing.T) {
	denied := errors.New("storage permission denied")
	for _, tc := range []struct {
		name, mode      string
		issued, unknown bool
		head, list      int
		wantError       bool
	}{
		{name: "fresh PUT", mode: "put"},
		{name: "signed PUT still verifies S3", mode: "put", issued: true, head: 1, wantError: true},
		{name: "unknown legacy timestamps remain conservative", mode: "put", unknown: true, head: 1, wantError: true},
		{name: "multipart still lists S3 parts", mode: "multipart", list: 1, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, repo, objects := workflow(t)
			repo.session.Mode = tc.mode
			if !tc.unknown {
				repo.session.CreatedAt = time.Now().UTC()
				repo.session.SignedUntil = repo.session.CreatedAt
			}
			if tc.issued {
				repo.session.SignedUntil = repo.session.CreatedAt.Add(time.Minute)
			}
			probe := &resumeProbe{UploadObjects: objects, failure: denied}
			service.objects = probe
			parts, err := service.Parts(context.Background(), repo.session.OwnerID, repo.session.ID)
			if (err != nil) != tc.wantError || (err != nil && !errors.Is(err, denied)) {
				t.Fatalf("unexpected parts error: %v", err)
			}
			if len(parts) != 0 || probe.headCalls != tc.head || probe.listCalls != tc.list {
				t.Fatalf("unexpected S3 checks: head=%d list=%d", probe.headCalls, probe.listCalls)
			}
		})
	}
}

func TestFreshPUTCompletionStillRequiresStorageVerification(t *testing.T) {
	service, repo, objects := workflow(t)
	repo.session.Mode = "put"
	repo.session.CreatedAt = time.Now().UTC()
	repo.session.SignedUntil = repo.session.CreatedAt
	denied := errors.New("storage permission denied")
	probe := &resumeProbe{UploadObjects: objects, failure: denied}
	service.objects = probe
	if _, err := service.Complete(context.Background(), repo.session.OwnerID, repo.session.ID); !errors.Is(err, denied) {
		t.Fatalf("completion bypassed S3: %v", err)
	}
	if probe.headCalls != 1 || repo.commits != 0 {
		t.Fatal("unverified bytes were committed")
	}
}
