package storage

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/jackc/pgx/v5/pgconn"
)

func logDiagnosticAttrs(t *testing.T, err error) map[string]any {
	t.Helper()
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	logger.LogAttrs(context.Background(), slog.LevelWarn, "operation failed", ErrorLogAttrs(err)...)
	var got map[string]any
	if err := json.Unmarshal(output.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestStorageErrorDiagnosticsPreserveSafeMetadata(t *testing.T) {
	const secret = "DO-NOT-LOG-THIS-SECRET"
	response := &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: 403, Header: http.Header{"X-Trans-Id": []string{"tx-test-123"}}}},
		Err:      &smithy.GenericAPIError{Code: "SignatureDoesNotMatch", Message: "https://storage.example.test/object?X-Amz-Signature=" + secret},
	}, RequestID: "request-123"}
	err := fmt.Errorf("private context %s: %w", secret, &smithy.OperationError{ServiceID: "S3", OperationName: "HeadObject", Err: response})
	got := logDiagnosticAttrs(t, err)
	for key, want := range map[string]any{"error_type": "s3_error", "service": "S3", "operation": "HeadObject", "api_code": "SignatureDoesNotMatch", "http_status": float64(403), "request_id": "request-123", "storage_trans_id": "tx-test-123"} {
		if got[key] != want {
			t.Errorf("%s = %v, want %v", key, got[key], want)
		}
	}
	encoded, _ := json.Marshal(got)
	if strings.Contains(string(encoded), secret) || strings.Contains(string(encoded), "X-Amz-") || strings.Contains(string(encoded), "https://") {
		t.Fatal("private error content leaked")
	}
}

func TestStorageErrorDiagnosticsClassifyWithoutPrivateMessages(t *testing.T) {
	for _, tc := range []struct {
		err      error
		category string
	}{
		{fmt.Errorf("secret: %w", context.DeadlineExceeded), "timeout"},
		{context.Canceled, "canceled"},
		{&url.Error{Op: "Get", URL: "https://secret.example.test?token=secret", Err: &net.DNSError{Name: "private-host", IsNotFound: true}}, "dns_error"},
		{&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("private address")}, "network_error"},
		{x509.UnknownAuthorityError{}, "tls_error"},
		{&pgconn.PgError{Code: "53300", Message: "private details", Detail: "secret"}, "database_error"},
		{ErrObjectMissing, "object_missing"},
		{ErrUploadSessionMismatch, "object_invalid"},
		{errors.New("https://secret.example.test?token=secret"), "storage_error"},
	} {
		got := logDiagnosticAttrs(t, tc.err)
		if got["error_type"] != tc.category {
			t.Fatalf("category = %v, want %s", got["error_type"], tc.category)
		}
		encoded, _ := json.Marshal(got)
		if strings.Contains(string(encoded), "secret") || strings.Contains(string(encoded), "private") {
			t.Fatal("private cause leaked")
		}
		if tc.category == "database_error" && got["sql_state"] != "53300" {
			t.Fatal("SQLSTATE missing")
		}
	}
}

func TestStorageErrorDiagnosticsRejectUnsafeProviderFields(t *testing.T) {
	for _, value := range []string{"https://storage.test/?X-Amz-Signature=secret", "request\nforged=secret", strings.Repeat("x", 129)} {
		err := &smithy.OperationError{ServiceID: value, OperationName: value, Err: &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{Response: &smithyhttp.Response{Response: &http.Response{StatusCode: 503}}, Err: &smithy.GenericAPIError{Code: value, Message: value}}, RequestID: value}}
		got := logDiagnosticAttrs(t, err)
		for _, name := range []string{"service", "operation", "api_code", "request_id"} {
			if _, ok := got[name]; ok {
				t.Fatalf("unsafe %s logged", name)
			}
		}
	}
	if len(ErrorLogAttrs(nil)) != 0 {
		t.Fatal("nil error produced diagnostics")
	}
}
