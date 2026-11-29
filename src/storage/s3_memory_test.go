package storage

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type countedUploadReader struct{ reads atomic.Int32 }

func (r *countedUploadReader) Read([]byte) (int, error) { r.reads.Add(1); return 0, io.EOF }

func TestGoUploadsWaitBeforeBufferingAndReleaseAfterFailure(t *testing.T) {
	store, err := NewS3Store(context.Background(), S3StoreConfig{Bucket: "files", QuarantineBucket: "quarantine", Region: "test-region", Endpoint: "https://s3.test", AccessKeyID: "test-id", SecretAccessKey: "test-secret", UsePathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	client := s3.NewFromConfig(aws.Config{Region: "test-region", Credentials: credentials.NewStaticCredentialsProvider("test-id", "test-secret", ""), HTTPClient: &http.Client{Transport: promotionTransport(func(request *http.Request) (*http.Response, error) {
		if request.Body != nil {
			if _, err := io.Copy(io.Discard, request.Body); err != nil {
				return nil, err
			}
		}
		status, body := 200, ""
		if calls.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-request.Context().Done():
				return nil, request.Context().Err()
			}
			status, body = 403, "<Error><Code>AccessDenied</Code><Message>fixture failure</Message></Error>"
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Request: request, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}, nil
	})}}, func(options *s3.Options) {
		options.BaseEndpoint = aws.String("https://s3.test")
		options.UsePathStyle = true
		options.RetryMaxAttempts = 1
		options.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	})
	store.transferManagerClient = transfermanager.New(client)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	firstDone := make(chan error, 1)
	go func() { firstDone <- store.UploadFile(ctx, "first", strings.NewReader("x"), "text/plain") }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("first upload did not reach S3")
	}
	waiting, cancelWaiting := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancelWaiting()
	unread := &countedUploadReader{}
	if err := store.UploadQuarantineFile(waiting, "waiting", unread, "text/plain"); err != context.DeadlineExceeded {
		t.Fatalf("waiting upload ignored cancellation: %v", err)
	}
	if unread.reads.Load() != 0 || calls.Load() != 1 {
		t.Fatal("waiting upload allocated or read its body before acquiring the slot")
	}
	close(release)
	if err := <-firstDone; err == nil {
		t.Fatal("first upload should report the S3 failure")
	}
	if err := store.UploadFile(ctx, "next", strings.NewReader("x"), "text/plain"); err != nil {
		t.Fatalf("failed upload did not release its slot: %v", err)
	}
}
