package handlers

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/smithy-go"
	"github.com/gofiber/fiber/v3"
)

func TestUpload503LogsOperationWithoutPrivateMessagesOrURL(t *testing.T) {
	var logs bytes.Buffer
	handler := &FileHandler{logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	const secret = "PRIVATE-SIGNED-URL-TOKEN"
	cause := &smithy.OperationError{ServiceID: "S3", OperationName: "HeadObject", Err: &smithy.GenericAPIError{Code: "AccessDenied", Message: "https://storage.test/object?X-Amz-Signature=" + secret}}
	app := fiber.New()
	app.Get("/uploads/:id/parts", func(c fiber.Ctx) error { handler.uploadError(c, cause); return nil })
	response, err := app.Test(httptest.NewRequest("GET", "/uploads/"+strings.Repeat("a", 32)+"/parts?X-Amz-Signature="+secret, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 503 || !bytes.Contains(body, []byte("storage_unavailable")) {
		t.Fatal("client error contract changed")
	}
	var record map[string]any
	if err := json.Unmarshal(logs.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if record["operation"] != "HeadObject" || record["api_code"] != "AccessDenied" || record["route"] != "/uploads/:id/parts" || record["method"] != "GET" {
		t.Fatal("safe failure context missing")
	}
	if strings.Contains(logs.String(), secret) || bytes.Contains(body, []byte("AccessDenied")) {
		t.Fatal("private details leaked to logs or client")
	}
}
