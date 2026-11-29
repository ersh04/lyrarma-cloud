package services

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/lyrarma/cloud-api/src/config"
	"github.com/lyrarma/cloud-api/src/models"
	"github.com/lyrarma/cloud-api/src/storage"
)

type integrationPlans struct{}

func (integrationPlans) GetUserPlans(context.Context, string) ([]string, error) {
	return []string{"test"}, nil
}

type integrationEnvironment struct {
	service             *UploadService
	repo                *storage.SQLStore
	objects             *storage.S3Store
	admin               *pgxpool.Pool
	schema              string
	client              *s3.Client
	primary, quarantine string
}

func directUploadEnvironment(t *testing.T, checksums bool) *integrationEnvironment {
	t.Helper()
	dsn := os.Getenv("LYRARMA_TEST_DATABASE_URL")
	endpoint := os.Getenv("LYRARMA_TEST_S3_ENDPOINT")
	if dsn == "" || endpoint == "" {
		t.Skip("set LYRARMA_TEST_DATABASE_URL and LYRARMA_TEST_S3_ENDPOINT for real PostgreSQL/S3 upload tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	id, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	schema := "direct_test_" + id
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.Exec(cleanup, "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	repo, err := storage.New("", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(repo.Close)
	access, secret := os.Getenv("LYRARMA_TEST_S3_ACCESS_KEY"), os.Getenv("LYRARMA_TEST_S3_SECRET_KEY")
	if access == "" || secret == "" {
		t.Fatal("explicit test S3 credentials are required")
	}
	primary, quarantine := "lyrarma-test-"+id, "lyrarma-quarantine-"+id
	client := s3.NewFromConfig(aws.Config{Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider(access, secret, ""), RetryMaxAttempts: 1}, func(o *s3.Options) { o.BaseEndpoint = aws.String(endpoint); o.UsePathStyle = true })
	createdBuckets := make([]string, 0, 2)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, bucket := range createdBuckets {
			uploads, err := client.ListMultipartUploads(ctx, &s3.ListMultipartUploadsInput{Bucket: aws.String(bucket)})
			if err != nil {
				t.Error(err)
			} else {
				for _, u := range uploads.Uploads {
					if _, err := client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: aws.String(bucket), Key: u.Key, UploadId: u.UploadId}); err != nil {
						t.Error(err)
					}
				}
			}
			list, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(bucket)})
			if err != nil {
				t.Error(err)
			} else {
				for _, o := range list.Contents {
					if _, err := client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(bucket), Key: o.Key}); err != nil {
						t.Error(err)
					}
				}
			}
			if _, err := client.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: aws.String(bucket)}); err != nil {
				t.Error(err)
			}
		}
	})
	for _, bucket := range []string{primary, quarantine} {
		if _, err := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bucket)}); err != nil {
			t.Fatal(err)
		}
		createdBuckets = append(createdBuckets, bucket)
	}
	objects, err := storage.NewS3Store(ctx, storage.S3StoreConfig{Bucket: primary, QuarantineBucket: quarantine, Region: "us-east-1", Endpoint: endpoint, UsePathStyle: true, AccessKeyID: access, SecretAccessKey: secret})
	if err != nil {
		t.Fatal(err)
	}
	limits, _ := config.NewUserLimits(100<<20, 64<<20)
	catalog, _ := config.NewUserLimitSet(100<<20, 64<<20, "test", map[string]config.UserLimits{"test": limits})
	settings := config.DefaultUploadConfig()
	settings.MultipartThreshold = 5 << 20
	settings.PartSize = 5 << 20
	settings.ChecksumSHA256 = checksums
	service := NewUploadService(repo, objects, integrationPlans{}, catalog, settings)
	if _, err := repo.EnsureUserProfile(models.UserProfile{ID: "owner", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	env := &integrationEnvironment{service: service, repo: repo, objects: objects, admin: admin, schema: schema, client: client, primary: primary, quarantine: quarantine}

	return env
}

func putTestPart(t *testing.T, s *UploadService, u models.UploadSession, number int, data []byte) models.SignedUpload {
	t.Helper()
	digest := sha256.Sum256(data)
	signed, err := s.Sign(context.Background(), "owner", u.ID, number, base64.StdEncoding.EncodeToString(digest[:]))
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(signed.Method, signed.URL, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range signed.Headers {
		request.Header.Set(key, value)
	}
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(io.LimitReader(response.Body, 2048))
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("S3 upload returned %d: %s", response.StatusCode, body)
	}
	return signed
}

func TestDirectSmallUploadIntegration(t *testing.T) {
	for _, checksums := range []bool{false, true} {
		t.Run(fmt.Sprintf("checksums=%t", checksums), func(t *testing.T) {
			env := directUploadEnvironment(t, checksums)
			ctx := context.Background()
			data := []byte("hello, quarantined world")
			digest := sha256.Sum256(data)
			u, err := env.service.Create(ctx, "owner", models.UploadRequest{Name: "../../hello.txt", Size: int64(len(data)), SHA256: hex.EncodeToString(digest[:])})
			if err != nil {
				t.Fatal(err)
			}
			if u.Mode != "put" || u.OriginalName != "hello.txt" {
				t.Fatal("incorrect small-upload mode")
			}
			signed := putTestPart(t, env.service, u, 1, data)
			entry, err := env.service.Complete(ctx, "owner", u.ID)
			if err != nil || entry.Status != models.FileUploading {
				t.Fatalf("completion: %+v %v", entry, err)
			}
			if _, err := env.repo.GetPublicFile(ctx, entry.ID); !errors.Is(err, storage.ErrFileNotFound) {
				t.Fatal("quarantine escaped")
			}
			if _, err := env.service.Complete(ctx, "owner", u.ID); err != nil {
				t.Fatal("completion retry", err)
			}
			// Replaying a valid PUT must never overwrite the canonical scanner object.
			replacement := bytes.Repeat([]byte("x"), len(data))
			request, _ := http.NewRequest("PUT", signed.URL, bytes.NewReader(replacement))
			for key, value := range signed.Headers {
				request.Header.Set(key, value)
			}
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			if !checksums && response.StatusCode != 200 {
				t.Fatal("replay setup failed")
			}
			body, _, err := env.objects.DownloadQuarantineFile(ctx, models.FileObjectKey("owner", entry.ID))
			if err != nil {
				t.Fatal(err)
			}
			actual, err := io.ReadAll(body)
			body.Close()
			if err != nil || !bytes.Equal(actual, data) {
				t.Fatal("presigned replay changed scanner bytes")
			}
			used, reserved, err := env.repo.StorageUsage(ctx, "owner")
			if err != nil || used != int64(len(data)) || reserved != 0 {
				t.Fatal("quota conversion failed")
			}
		})
	}
}

func TestDirectMultipartIntegration(t *testing.T) {
	for _, checksums := range []bool{false, true} {
		t.Run(fmt.Sprintf("checksums=%t", checksums), func(t *testing.T) {
			env := directUploadEnvironment(t, checksums)
			ctx := context.Background()
			data := bytes.Repeat([]byte("m"), (5<<20)+17)
			u, err := env.service.Create(ctx, "owner", models.UploadRequest{Name: "multipart.bin", Size: int64(len(data))})
			if err != nil {
				t.Fatal(err)
			}
			if u.Mode != "multipart" || u.PartCount() != 2 {
				t.Fatal("incorrect part geometry")
			}
			if _, err := env.service.Sign(ctx, "foreign", u.ID, 1, ""); !errors.Is(err, storage.ErrUploadNotFound) {
				t.Fatal("foreign capability issued", err)
			}
			if _, err := env.service.Sign(ctx, "owner", u.ID, 3, ""); !errors.Is(err, ErrInvalidUpload) {
				t.Fatal("invalid part accepted", err)
			}
			putTestPart(t, env.service, u, 1, data[:5<<20])
			if _, err := env.service.Complete(ctx, "owner", u.ID); !errors.Is(err, ErrInvalidUpload) {
				t.Fatal("partial upload completed", err)
			}
			parts, err := env.service.Parts(ctx, "owner", u.ID)
			if err != nil || len(parts) != 1 {
				t.Fatal("resume lost uploaded part", err)
			}
			putTestPart(t, env.service, u, 1, data[:5<<20])
			putTestPart(t, env.service, u, 2, data[5<<20:])
			var workers sync.WaitGroup
			results := make(chan error, 8)
			for range 8 {
				workers.Add(1)
				go func() { defer workers.Done(); _, err := env.service.Complete(ctx, "owner", u.ID); results <- err }()
			}
			workers.Wait()
			close(results)
			successes := 0
			for err := range results {
				if err == nil {
					successes++
				} else if !errors.Is(err, storage.ErrUploadConflict) {
					t.Fatal(err)
				}
			}
			if successes == 0 {
				t.Fatal("no completion succeeded")
			}
			body, _, err := env.objects.DownloadQuarantineFile(ctx, models.FileObjectKey("owner", u.FileID))
			if err != nil {
				t.Fatal(err)
			}
			actual, err := io.ReadAll(body)
			body.Close()
			if err != nil || !bytes.Equal(actual, data) {
				t.Fatal("multipart content corrupted")
			}
			used, reserved, err := env.repo.StorageUsage(ctx, "owner")
			if err != nil || used != int64(len(data)) || reserved != 0 {
				t.Fatal("multipart quota charged incorrectly")
			}
		})
	}
}

type lostCommitAck struct {
	UploadRepository
	once bool
}

func (r *lostCommitAck) CommitUpload(ctx context.Context, u models.UploadSession, size int64) (models.FileEntry, error) {
	entry, err := r.UploadRepository.CommitUpload(ctx, u, size)
	if err == nil && r.once {
		r.once = false
		return models.FileEntry{}, errors.New("injected lost database acknowledgement")
	}
	return entry, err
}

type lostCompleteAck struct {
	UploadObjects
	once bool
}

func (o *lostCompleteAck) CompleteMultipart(ctx context.Context, u models.UploadSession) error {
	err := o.UploadObjects.CompleteMultipart(ctx, u)
	if err == nil && o.once {
		o.once = false
		return errors.New("injected lost S3 acknowledgement")
	}
	return err
}

func TestDirectRecoveryAfterCompletionIntegration(t *testing.T) {
	env := directUploadEnvironment(t, false)
	ctx := context.Background()
	u, err := env.service.Create(ctx, "owner", models.UploadRequest{Name: "recover.bin", Size: 5 << 20})
	if err != nil {
		t.Fatal(err)
	}
	putTestPart(t, env.service, u, 1, bytes.Repeat([]byte("r"), 5<<20))
	env.service.repo = &lostCommitAck{UploadRepository: env.repo, once: true}
	env.service.objects = &lostCompleteAck{UploadObjects: env.objects, once: true}
	if _, err := env.service.Complete(ctx, "owner", u.ID); err == nil {
		t.Fatal("lost acknowledgement not injected")
	}
	if _, _, err := env.objects.HeadUpload(ctx, u, u.ObjectKey); err != nil {
		t.Fatal("ambiguous commit destroyed data", err)
	}
	if _, err := env.service.Complete(ctx, "owner", u.ID); err != nil {
		t.Fatal("lost acknowledgement not recoverable", err)
	}
	// Physical deletion is deferred until the durable outbox has hidden the record.
	if err := env.repo.RequestFileDeletion(ctx, "owner", u.FileID); err != nil {
		t.Fatal(err)
	}
	jobs, err := env.repo.PendingDeletions(ctx, 10)
	if err != nil || len(jobs) != 1 {
		t.Fatal("missing outbox job", err)
	}
	maintenance := NewMaintenance(env.service, env.repo, env.objects, slog.Default())
	if err := maintenance.deleteObject(ctx, jobs[0]); err != nil {
		t.Fatal("deletion failed", err)
	}
	if err := env.objects.ConfirmObjectDeleted(ctx, u.ObjectKey); err != nil {
		t.Fatal("deleted object survived", err)
	}
	if err := maintenance.deleteObject(ctx, jobs[0]); err != nil {
		t.Fatal("physical deletion not idempotent", err)
	}
}

func TestDirectAbortAndUnknownInitiationIntegration(t *testing.T) {
	env := directUploadEnvironment(t, false)
	ctx := context.Background()
	for _, unknownID := range []bool{false, true} {
		u, err := env.service.Create(ctx, "owner", models.UploadRequest{Name: "abort.bin", Size: 5 << 20})
		if err != nil {
			t.Fatal(err)
		}
		putTestPart(t, env.service, u, 1, bytes.Repeat([]byte("a"), 5<<20))
		if unknownID {
			if _, err := env.admin.Exec(ctx, `UPDATE `+pgx.Identifier{env.schema, "upload_sessions"}.Sanitize()+` SET s3_upload_id=NULL,status='initializing' WHERE id=$1`, u.ID); err != nil {
				t.Fatal(err)
			}
		}
		if err := env.service.Abort(ctx, "owner", u.ID); err != nil {
			t.Fatal(err)
		}
		if _, reserved, _ := env.repo.StorageUsage(ctx, "owner"); reserved == 0 {
			t.Fatal("quota released before abort confirmation")
		}
		if _, err := env.admin.Exec(ctx, `UPDATE `+pgx.Identifier{env.schema, "upload_sessions"}.Sanitize()+` SET cleanup_after=NOW()-INTERVAL '1 second' WHERE id=$1`, u.ID); err != nil {
			t.Fatal(err)
		}
		if err := env.service.RecoverUpload(ctx, "owner", u.ID); err != nil {
			t.Fatal("abort recovery", err)
		}
		if _, reserved, _ := env.repo.StorageUsage(ctx, "owner"); reserved != 0 {
			t.Fatal("verified cleanup retained reservation")
		}
	}
}

func TestDirectSignedLengthEnforcementIntegration(t *testing.T) {
	env := directUploadEnvironment(t, false)
	ctx := context.Background()
	u, err := env.service.Create(ctx, "owner", models.UploadRequest{Name: "bounded.bin", Size: 4})
	if err != nil {
		t.Fatal(err)
	}
	signed, err := env.service.Sign(ctx, "owner", u.ID, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequest("PUT", signed.URL, strings.NewReader("too many bytes"))
	for key, value := range signed.Headers {
		request.Header.Set(key, value)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		t.Fatal("S3 provider did not enforce the signed Content-Length; unsafe for direct uploads")
	}
}
