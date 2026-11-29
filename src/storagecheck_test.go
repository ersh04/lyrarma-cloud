package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStorageCheckUsesConfiguredCredentialsWithoutDatabases(t *testing.T) {
	const secret = "FAKE-SECRET-DO-NOT-PRINT"
	const uploadID = "c4cb2e341f1b47e5869a854a020dfe1a"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Authorization"), "Credential=fixture-access/") {
			t.Error("probe did not use configured credentials")
		}
		if r.Method == "GET" && r.URL.Query().Get("list-type") == "2" {
			w.Header().Set("Content-Type", "application/xml")
			w.Write([]byte("<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>"))
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			t.Error("probe attempted a mutation")
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(404)
		w.Write([]byte("<Error><Code>NoSuchKey</Code><Message>" + secret + "</Message></Error>"))
	}))
	defer server.Close()
	file := filepath.Join(t.TempDir(), "config.env")
	contents := "DATABASE_URL=postgres://127.0.0.1:1/cloud\nUSERS_DATABASE_URL=postgres://127.0.0.1:1/users\nJWT_SECRET=" + strings.Repeat("x", 32) + "\nS3_BUCKET=files\nS3_QUARANTINE_BUCKET=quarantine\nAWS_REGION=test-region\nS3_ENDPOINT=" + server.URL + "\nAWS_ACCESS_KEY_ID=fixture-access\nAWS_SECRET_ACCESS_KEY=" + secret + "\nMAX_UPLOAD_MB=100\nMAX_STORAGE_MB=1000\nDEFAULT_USER_PLAN=user\nUSER_PLANS_JSON=[{\"name\":\"user\",\"max_upload_mb\":100,\"max_storage_mb\":1000}]\n"
	if err := os.WriteFile(file, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONFIG_FILE", file)
	for _, name := range []string{"DATABASE_URL", "USERS_DATABASE_URL", "JWT_SECRET", "S3_BUCKET", "S3_QUARANTINE_BUCKET", "AWS_REGION", "S3_ENDPOINT", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "UPLOAD_GATEWAY_URL", "BETA_TEST_KEY", "REGISTRATION_CONFIRMATION_URL", "MAX_UPLOAD_MB", "MAX_STORAGE_MB", "DEFAULT_USER_PLAN", "USER_PLANS_JSON", "SCANNER_PAUSED"} {
		t.Setenv(name, "")
	}
	t.Setenv("S3_USE_PATH_STYLE", "true")
	var output bytes.Buffer
	if err := checkUploadStorage(uploadID, &output); err != nil {
		t.Fatalf("storage probe contacted unavailable databases or failed: %v", err)
	}
	if !strings.Contains(output.String(), "outcome=missing") {
		t.Fatal("probe did not report the missing object")
	}
	for _, value := range []string{secret, "fixture-access", "postgres://", "Authorization"} {
		if strings.Contains(output.String(), value) {
			t.Fatal("probe leaked private configuration")
		}
	}
}
