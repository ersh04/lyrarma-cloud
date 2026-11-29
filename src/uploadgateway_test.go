package main

import (
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/lyrarma/cloud-api/src/config"
)

func TestUploadGatewayConfigurationAndMissingProxy(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.env")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"CONFIG_FILE": file, "DATABASE_URL": "postgres://127.0.0.1:1/cloud", "USERS_DATABASE_URL": "postgres://127.0.0.1:1/users",
		"JWT_SECRET": strings.Repeat("x", 32), "BETA_TEST_KEY": "", "REGISTRATION_CONFIRMATION_URL": "", "SESSION_COOKIE_SAME_SITE": "Lax",
		"S3_BUCKET": "lyrarma-cloud", "S3_QUARANTINE_BUCKET": "lyrarma-cloud-quarantine", "AWS_REGION": "ru-1",
		"S3_ENDPOINT": "https://s3.buckets.ru/", "S3_USE_PATH_STYLE": "true", "AWS_ACCESS_KEY_ID": "", "AWS_SECRET_ACCESS_KEY": "",
		"MAX_UPLOAD_MB": "1024", "MAX_STORAGE_MB": "10240", "DEFAULT_USER_PLAN": "user", "USER_PLANS_JSON": `[{"name":"user","max_upload_mb":1024,"max_storage_mb":10240}]`,
		"UPLOAD_GATEWAY_URL": "https://cloud.lyrarma.com/_s3-upload/",
	} {
		t.Setenv(name, value)
	}
	for _, context := range []string{"http", "server"} {
		output, err := os.CreateTemp(t.TempDir(), "nginx-*.conf")
		if err != nil {
			t.Fatal(err)
		}
		previous := os.Stdout
		os.Stdout = output
		err = printNginxConfig(context)
		os.Stdout = previous
		output.Close()
		if err != nil {
			t.Fatalf("renderer contacted unavailable dependencies or failed: %v", err)
		}
		rendered, err := os.ReadFile(output.Name())
		if err != nil {
			t.Fatal(err)
		}
		example, err := os.ReadFile("../deploy/nginx/lyrarma-upload-" + context + ".conf")
		if err != nil {
			t.Fatal(err)
		}
		if string(rendered) != string(example) {
			t.Fatal("CLI output differs from deployment example")
		}
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	router := newRouter(cfg, fiber.New())
	defer router.Shutdown()
	request := httptest.NewRequest("PUT", "/_s3-upload/lyrarma-cloud-quarantine/uploads/"+strings.Repeat("a", 32)+"/object", strings.NewReader("x"))
	response, err := router.Test(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != 503 || !strings.Contains(string(body), "Nginx") {
		t.Fatalf("missing Nginx did not produce a clear error: %d", response.StatusCode)
	}
}
