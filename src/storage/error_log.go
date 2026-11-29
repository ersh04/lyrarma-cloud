package storage

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"

	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// ErrorLogAttrs extracts diagnostic metadata without logging error messages or request URLs.
// Provider messages, database details and network errors may contain credentials or signatures.
func ErrorLogAttrs(err error) []slog.Attr {
	if err == nil {
		return nil
	}
	var api smithy.APIError
	var operation *smithy.OperationError
	var response *smithyhttp.ResponseError
	var requestID interface{ ServiceRequestID() string }
	var database interface{ SQLState() string }
	var dns *net.DNSError
	var network *net.OpError
	var timeout net.Error
	var authority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var certificate x509.CertificateInvalidError
	category := "storage_error"
	switch {
	case errors.Is(err, context.Canceled):
		category = "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		category = "timeout"
	case errors.As(err, &timeout) && timeout.Timeout():
		category = "timeout"
	case errors.As(err, &dns):
		category = "dns_error"
	case errors.As(err, &authority), errors.As(err, &hostname), errors.As(err, &certificate):
		category = "tls_error"
	case errors.As(err, &database):
		category = "database_error"
	case errors.Is(err, ErrUploadSessionMismatch):
		category = "object_invalid"
	case errors.Is(err, ErrObjectMissing):
		category = "object_missing"
	case errors.As(err, &api):
		category = "s3_error"
	case errors.As(err, &network):
		category = "network_error"
	}
	attrs := []slog.Attr{slog.String("error_type", category)}
	if errors.Is(err, ErrUploadSessionMismatch) {
		attrs = append(attrs, slog.String("validation_code", "upload_session_mismatch"))
	}
	appendToken := func(name, value string) {
		if diagnosticToken(value) {
			attrs = append(attrs, slog.String(name, value))
		}
	}
	if errors.As(err, &operation) {
		appendToken("service", operation.Service())
		appendToken("operation", operation.Operation())
	}
	if errors.As(err, &api) {
		appendToken("api_code", api.ErrorCode())
	}
	if errors.As(err, &database) {
		appendToken("sql_state", database.SQLState())
	}
	id := ""
	if errors.As(err, &requestID) {
		id = requestID.ServiceRequestID()
	}
	if errors.As(err, &response) && response.Response != nil && response.Response.Response != nil {
		if status := response.Response.StatusCode; status >= 100 && status <= 599 {
			attrs = append(attrs, slog.Int("http_status", status))
		}
		if id == "" {
			id = response.Response.Header.Get("X-Amz-Request-Id")
		}
		appendToken("storage_trans_id", response.Response.Header.Get("X-Trans-Id"))
	}
	appendToken("request_id", id)
	// The concrete cause type is useful for serialization and credential-provider failures.
	// Formatting a type never invokes Error(), which could disclose private request data.
	cause := err
	for depth := 0; depth < 16; depth++ {
		next := errors.Unwrap(cause)
		if next == nil {
			break
		}
		cause = next
	}
	attrs = append(attrs, slog.String("cause_type", fmt.Sprintf("%T", cause)))
	return attrs
}

func diagnosticToken(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for _, c := range value {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == ':') {
			return false
		}
	}
	return true
}
