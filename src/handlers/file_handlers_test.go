package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/lyrarma/cloud-api/src/middleware"
	"github.com/lyrarma/cloud-api/src/models"
	"github.com/lyrarma/cloud-api/src/storage"
)

type handlerMetadata struct {
	fileMetadata
	entry   models.FileEntry
	deleted []string
}

func (m *handlerMetadata) GetFile(_ context.Context, owner, id string) (models.FileEntry, error) {
	if owner != m.entry.OwnerID || id != m.entry.ID {
		return models.FileEntry{}, storage.ErrFileNotFound
	}
	return m.entry, nil
}
func (m *handlerMetadata) GetPublicFile(_ context.Context, id string) (models.FileEntry, error) {
	if !m.entry.IsPublic || m.entry.Status != models.FileApproved || id != m.entry.ID {
		return models.FileEntry{}, storage.ErrFileNotFound
	}
	return m.entry, nil
}
func (m *handlerMetadata) RequestFileDeletion(_ context.Context, owner, id string) error {
	if id == strings.Repeat("c", 32) {
		return storage.ErrFileNotFound
	}
	m.deleted = append(m.deleted, id)
	return nil
}

func handlerApp(t *testing.T, metadata *handlerMetadata, objects *storage.S3Store) *fiber.App {
	t.Helper()
	h := &FileHandler{metadataStore: metadata, s3Storage: objects, logger: slog.Default()}
	app := fiber.New()
	app.Use(func(c fiber.Ctx) error {
		c.SetContext(context.WithValue(c.Context(), middleware.ContextKeyUserID, "owner"))
		return c.Next()
	})
	app.Get("/files/:fileID/download", h.DownloadFile)
	app.Get("/public/:fileID/download", h.DownloadPublicFile)
	app.Delete("/files/:fileIDs", h.DeleteFiles)
	return app
}

func TestDownloadHTTPRange(t *testing.T) {
	payload := "0123456789"
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		value := r.Header.Get("Range")
		start, end := 0, len(payload)-1
		if value != "" {
			if _, err := fmt.Sscanf(value, "bytes=%d-%d", &start, &end); err != nil {
				t.Error(err)
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			w.WriteHeader(206)
		}
		io.WriteString(w, payload[start:end+1])
	}))
	defer remote.Close()
	objects, err := storage.NewS3Store(context.Background(), storage.S3StoreConfig{Bucket: "files", QuarantineBucket: "quarantine", Region: "test", Endpoint: remote.URL, UsePathStyle: true, AccessKeyID: "test", SecretAccessKey: "test"})
	if err != nil {
		t.Fatal(err)
	}
	metadata := &handlerMetadata{entry: models.FileEntry{ID: strings.Repeat("a", 32), OwnerID: "owner", Status: models.FileApproved, Size: 10, OriginalName: "file.txt", ContentType: "text/plain", UploadedAt: time.Now()}}
	app := handlerApp(t, metadata, objects)
	for _, test := range []struct {
		value                 string
		status                int
		content, contentRange string
	}{
		{"", 200, payload, ""}, {"bytes=2-5", 206, "2345", "bytes 2-5/10"}, {"bytes=-3", 206, "789", "bytes 7-9/10"}, {"bytes=7-", 206, "789", "bytes 7-9/10"}, {"bytes=10-", 416, "", "bytes */10"},
	} {
		request := httptest.NewRequest("GET", "/files/"+metadata.entry.ID+"/download", nil)
		request.Header.Set("Range", test.value)
		response, err := app.Test(request)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != test.status || response.Header.Get("Content-Range") != test.contentRange {
			t.Fatalf("%s status=%d range=%s err=%v", test.value, response.StatusCode, response.Header.Get("Content-Range"), err)
		}
		if test.status != 416 && (string(body) != test.content || response.Header.Get("Content-Length") != strconv.Itoa(len(test.content))) {
			t.Fatalf("%s body=%q length=%s", test.value, body, response.Header.Get("Content-Length"))
		}
	}
}

func TestDownloadBlocksUnapprovedAndPrivateFiles(t *testing.T) {
	metadata := &handlerMetadata{entry: models.FileEntry{ID: strings.Repeat("a", 32), OwnerID: "owner", Status: models.FileBlocked, IsPublic: true}}
	app := handlerApp(t, metadata, nil)
	for _, test := range []struct {
		path   string
		status int
	}{{"/files/", 409}, {"/public/", 404}} {
		response, err := app.Test(httptest.NewRequest("GET", test.path+metadata.entry.ID+"/download", nil))
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != test.status {
			t.Fatalf("status %d", response.StatusCode)
		}
	}
}

func TestBatchDeleteReturnsOnePartialResult(t *testing.T) {
	metadata := &handlerMetadata{}
	app := handlerApp(t, metadata, nil)
	a, b, c := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	response, err := app.Test(httptest.NewRequest("DELETE", "/files/"+strings.Join([]string{a, c, b}, ","), nil))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var result struct {
		Results []struct {
			ID     string `json:"id"`
			Status int    `json:"status"`
		} `json:"results"`
	}
	decoder := json.NewDecoder(response.Body)
	if err := decoder.Decode(&result); err != nil {
		t.Fatal(err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		t.Fatal("more than one HTTP JSON response")
	}
	if response.StatusCode != 207 || len(result.Results) != 3 || result.Results[1].Status != 404 || len(metadata.deleted) != 2 {
		t.Fatalf("partial delete status=%d %+v", response.StatusCode, result)
	}
}
