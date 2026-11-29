package storage

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type probeBody struct {
	reads  atomic.Int64
	closed atomic.Bool
	size   int64
}

func (b *probeBody) Read(p []byte) (int, error) {
	if b.reads.Load() >= b.size {
		return 0, io.EOF
	}
	n := min(int64(len(p)), b.size-b.reads.Load())
	clear(p[:n])
	b.reads.Add(n)
	return int(n), nil
}
func (b *probeBody) Close() error { b.closed.Store(true); return nil }

func TestStorageProbeUsesOnlyBoundedReadRequests(t *testing.T) {
	const uploadID = "c4cb2e341f1b47e5869a854a020dfe1a"
	const secret = "PRIVATE-PROVIDER-MESSAGE"
	for _, tc := range []struct {
		name                              string
		listStatus, headStatus, getStatus int
		getCode                           string
		exists                            bool
		size                              int64
		wantError                         bool
	}{
		{name: "existing object and ignored Range", listStatus: 200, headStatus: 200, getStatus: 200, exists: true, size: 1 << 20},
		{name: "empty object", listStatus: 200, headStatus: 200, getStatus: 200, exists: true},
		{name: "confirmed missing object", listStatus: 200, headStatus: 404, getStatus: 404, getCode: "NoSuchKey"},
		{name: "HEAD forbidden on missing object", listStatus: 200, headStatus: 403, getStatus: 404, getCode: "NoSuchKey", wantError: true},
		{name: "key denied", listStatus: 403, headStatus: 403, getStatus: 403, getCode: "AccessDenied", wantError: true},
		{name: "invalid key exposed by GET", listStatus: 403, headStatus: 403, getStatus: 403, getCode: "InvalidAccessKeyId", wantError: true},
		{name: "missing bucket", listStatus: 404, headStatus: 404, getStatus: 404, getCode: "NoSuchBucket", wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := "uploads/" + uploadID + "/object"
			payload := &probeBody{size: tc.size}
			var calls int
			client := s3.NewFromConfig(aws.Config{Region: "test-region", Credentials: credentials.NewStaticCredentialsProvider("fixture-key", "fixture-secret", ""), HTTPClient: &http.Client{Transport: promotionTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				response := func(status int, body string) *http.Response {
					return &http.Response{StatusCode: status, Header: http.Header{"X-Amz-Request-Id": []string{"fixture-request"}}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: r}
				}
				failure := func(status int, code string) *http.Response {
					return response(status, "<Error><Code>"+code+"</Code><Message>"+secret+"</Message></Error>")
				}
				switch {
				case r.Method == "GET" && r.URL.Query().Get("list-type") == "2":
					if r.URL.Query().Get("prefix") != key || r.URL.Query().Get("max-keys") != "1" {
						t.Error("probe attempted an unrestricted listing")
					}
					if tc.listStatus != 200 {
						return failure(tc.listStatus, "AccessDenied"), nil
					}
					contents := ""
					if tc.exists {
						contents = "<Contents><Key>" + key + "</Key></Contents>"
					}
					return response(200, "<ListBucketResult><IsTruncated>false</IsTruncated>"+contents+"</ListBucketResult>"), nil
				case r.Method == "HEAD" && r.URL.Path == "/quarantine/"+key:
					if tc.headStatus != 200 {
						return response(tc.headStatus, ""), nil
					}
					result := response(200, "")
					result.Header.Set("Content-Length", fmt.Sprint(tc.size))
					result.ContentLength = tc.size
					result.Header.Set("X-Amz-Meta-Upload-Session", uploadID)
					return result, nil
				case r.Method == "GET" && r.URL.Path == "/quarantine/"+key:
					if tc.getStatus != 200 {
						return failure(tc.getStatus, tc.getCode), nil
					}
					if tc.size != 0 && r.Header.Get("Range") != "bytes=0-0" {
						t.Error("probe did not request a bounded range")
					}
					if tc.size == 0 && r.Header.Get("Range") != "" {
						t.Error("probe requested an invalid range on an empty object")
					}
					result := response(200, "")
					result.Body = payload
					result.ContentLength = tc.size
					return result, nil
				default:
					t.Error("probe attempted an unexpected or mutating request")
					return failure(400, "InvalidRequest"), nil
				}
			})}}, func(o *s3.Options) {
				o.BaseEndpoint = aws.String("https://s3.test")
				o.UsePathStyle = true
				o.RetryMaxAttempts = 1
			})
			store := &S3Store{client: client, quarantineBucket: "quarantine"}
			var output bytes.Buffer
			err := store.ProbeUploadAccess(context.Background(), uploadID, slog.New(slog.NewTextHandler(&output, nil)))
			if (err != nil) != tc.wantError {
				t.Fatalf("probe error = %v, want error %t", err, tc.wantError)
			}
			if calls != 3 {
				t.Fatalf("probe performed %d requests, want 3", calls)
			}
			if tc.getStatus == 200 && (payload.reads.Load() > 1 || !payload.closed.Load()) {
				t.Fatal("probe downloaded more than one byte or failed to close the response")
			}
			for _, private := range []string{secret, "fixture-key", "fixture-secret", "https://", "X-Amz-Signature"} {
				if strings.Contains(output.String(), private) {
					t.Fatalf("probe exposed private value %q", private)
				}
			}
			if tc.getStatus != 200 && !strings.Contains(output.String(), "api_code="+tc.getCode) {
				t.Fatal("GET did not expose the actionable S3 error code")
			}
		})
	}
}

func TestStorageProbeRejectsInvalidUploadIDsBeforeRequests(t *testing.T) {
	for _, id := range []string{"../object", "https://secret.test/?token=secret", strings.Repeat("a", 33)} {
		if err := (&S3Store{}).ProbeUploadAccess(context.Background(), id, slog.Default()); err == nil {
			t.Fatal("invalid probe ID accepted")
		}
	}
}
