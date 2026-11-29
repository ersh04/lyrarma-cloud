package storage

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/lyrarma/cloud-api/src/models"
)

func TestUploadCapabilitiesSignLengthAndPartIdentity(t *testing.T) {
	corsJSON, err := os.ReadFile("../../deploy/quarantine-cors.json")
	if err != nil {
		t.Fatal(err)
	}
	var cors struct {
		Rules []struct {
			AllowedHeaders []string `json:"AllowedHeaders"`
		} `json:"CORSRules"`
	}
	if err := json.Unmarshal(corsJSON, &cors); err != nil {
		t.Fatal(err)
	}
	if len(cors.Rules) != 1 {
		t.Fatal("expected one upload CORS rule")
	}
	allowedHeaders := make(map[string]bool)
	for _, name := range cors.Rules[0].AllowedHeaders {
		allowedHeaders[strings.ToLower(name)] = true
	}

	client := s3.NewFromConfig(aws.Config{Region: "test-region", Credentials: credentials.NewStaticCredentialsProvider("test-id", "test-secret", "")}, func(o *s3.Options) {
		o.BaseEndpoint = aws.String("https://objects.example.test")
		o.UsePathStyle = true
	})
	store := &S3Store{client: client, presigner: s3.NewPresignClient(client), quarantineBucket: "private-quarantine"}
	for _, mode := range []string{"put", "multipart"} {
		for _, checksums := range []bool{false, true} {
			session := models.UploadSession{ID: strings.Repeat("a", 32), Mode: mode, ExpectedSize: 6 << 20, PartSize: 5 << 20, ObjectKey: "uploads/opaque-object", S3UploadID: "opaque-upload", ContentType: "application/octet-stream", ChecksumSHA256: checksums}
			number := 1
			if mode == "multipart" {
				number = 2
			}
			signed, err := store.SignUpload(context.Background(), session, number, base64.StdEncoding.EncodeToString(make([]byte, 32)), time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := url.Parse(signed.URL)
			if err != nil {
				t.Fatal(err)
			}
			signedHeaders := strings.Split(parsed.Query().Get("X-Amz-SignedHeaders"), ";")
			found := false
			for _, name := range signedHeaders {
				if name == "content-length" {
					found = true
				}
			}
			if !found {
				t.Fatal("upload capability does not bind Content-Length")
			}
			if mode == "multipart" && (parsed.Query().Get("partNumber") != "2" || parsed.Query().Get("uploadId") != "opaque-upload" || signed.Size != 1<<20) {
				t.Fatal("multipart capability escaped its layout")
			}
			for name := range signed.Headers {
				if !allowedHeaders[strings.ToLower(name)] {
					t.Fatalf("mode=%s checksums=%t: CORS template does not allow signed header %q", mode, checksums, name)
				}
			}
			if _, exists := signed.Headers["Content-Length"]; exists {
				t.Fatal("browser cannot set Content-Length manually")
			}
		}
	}
}
