package storage

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/lyrarma/cloud-api/src/models"
)

func TestMultipartSDKPaginationAndAbortConfirmation(t *testing.T) {
	var mu sync.Mutex
	calls := make([]string, 0)
	record := func(value string) { mu.Lock(); defer mu.Unlock(); calls = append(calls, value) }
	aborted := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		switch r.Method {
		case "POST":
			record("initiate")
			if r.Header.Get("X-Amz-Meta-Upload-Session") != "session" {
				t.Error("session marker not authored by server")
			}
			fmt.Fprint(w, `<InitiateMultipartUploadResult><Bucket>quarantine</Bucket><Key>object</Key><UploadId>upload</UploadId></InitiateMultipartUploadResult>`)
		case "GET":
			record("list")
			if aborted {
				w.WriteHeader(404)
				fmt.Fprint(w, `<Error><Code>NoSuchUpload</Code></Error>`)
				return
			}
			if r.URL.Query().Get("part-number-marker") == "1" {
				fmt.Fprint(w, `<ListPartsResult><Bucket>quarantine</Bucket><Key>object</Key><UploadId>upload</UploadId><IsTruncated>false</IsTruncated><Part><PartNumber>2</PartNumber><Size>7</Size><ETag>&quot;opaque-2&quot;</ETag></Part></ListPartsResult>`)
			} else {
				fmt.Fprint(w, `<ListPartsResult><Bucket>quarantine</Bucket><Key>object</Key><UploadId>upload</UploadId><IsTruncated>true</IsTruncated><NextPartNumberMarker>1</NextPartNumberMarker><Part><PartNumber>1</PartNumber><Size>5242880</Size><ETag>&quot;opaque-1&quot;</ETag></Part></ListPartsResult>`)
			}
		case "DELETE":
			record("abort")
			aborted = true
			w.WriteHeader(204)
		default:
			t.Error("unexpected operation", r.Method)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	store, err := NewS3Store(context.Background(), S3StoreConfig{Bucket: "files", QuarantineBucket: "quarantine", Region: "test", Endpoint: server.URL, UsePathStyle: true, AccessKeyID: "test", SecretAccessKey: "test"})
	if err != nil {
		t.Fatal(err)
	}
	u := models.UploadSession{ID: "session", ObjectKey: "object", ContentType: "application/octet-stream", Mode: "multipart"}
	u.S3UploadID, err = store.StartMultipart(context.Background(), u)
	if err != nil || u.S3UploadID != "upload" {
		t.Fatal("initiate", err)
	}
	parts, err := store.ListUploadParts(context.Background(), u)
	if err != nil || len(parts) != 2 || parts[1].Number != 2 || parts[1].ETag != `"opaque-2"` {
		t.Fatalf("paginated parts %+v %v", parts, err)
	}
	if err := store.AbortMultipart(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(calls, ",") != "initiate,list,list,abort,list" {
		t.Fatalf("abort not confirmed: %v", calls)
	}
}

func TestS3CompletionErrorInsideSuccessfulHTTPResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, `<Error><Code>InvalidPart</Code><Message>Part changed before completion</Message></Error>`)
	}))
	defer server.Close()
	store, err := NewS3Store(context.Background(), S3StoreConfig{Bucket: "files", QuarantineBucket: "quarantine", Region: "test", Endpoint: server.URL, UsePathStyle: true, AccessKeyID: "test", SecretAccessKey: "test"})
	if err != nil {
		t.Fatal(err)
	}
	u := models.UploadSession{ID: "session", ObjectKey: "object", S3UploadID: "upload", Parts: []models.UploadPart{{Number: 1, ETag: "opaque"}}, ExpectedSize: 1}
	if err := store.CompleteMultipart(context.Background(), u); err == nil {
		t.Fatal("embedded S3 error treated as successful completion")
	}
}
