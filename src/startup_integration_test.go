package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5"
	"github.com/lyrarma/cloud-api/src/config"
)

func TestApplicationStartupAndRestartPostgres(t *testing.T) {
	dsn := os.Getenv("LYRARMA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set LYRARMA_TEST_DATABASE_URL for PostgreSQL startup tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	cloudSchema := fmt.Sprintf("startup_%d", time.Now().UnixNano())
	authSchema := cloudSchema + "_auth"
	for _, name := range []string{cloudSchema, authSchema} {
		schema := pgx.Identifier{name}.Sanitize()
		if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
			t.Fatal(err)
		}
		defer func() {
			cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			if _, err := admin.Exec(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
				t.Error(err)
			}
		}()
	}
	withSchema := func(name string) string {
		cfg, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
			parsed, err := url.Parse(cfg.ConnString())
			if err != nil {
				t.Fatal(err)
			}
			query := parsed.Query()
			query.Set("search_path", name)
			parsed.RawQuery = query.Encode()
			return parsed.String()
		}
		return cfg.ConnString() + " search_path=" + name
	}
	configFile := filepath.Join(t.TempDir(), "test.env")
	if err := os.WriteFile(configFile, nil, 0600); err != nil {
		t.Fatal(err)
	}
	values := map[string]string{
		"CONFIG_FILE":              configFile,
		"DATABASE_URL":             withSchema(cloudSchema),
		"USERS_DATABASE_URL":       withSchema(authSchema),
		"WEB_TEMPLATES_DIR":        "../web/templates",
		"WEB_TRANSLATIONS_FILE":    "../web/static/translations.json",
		"JWT_SECRET":               "0123456789abcdef0123456789abcdef",
		"BETA_TEST_KEY":            "",
		"POST_CONTROLLER_BASE_URL": "", "POST_CONTROLLER_TOKEN": "", "REGISTRATION_CONFIRMATION_URL": "",
		"S3_BUCKET": "test-primary", "S3_QUARANTINE_BUCKET": "test-quarantine",
		"AWS_REGION": "test-region", "S3_ENDPOINT": "http://127.0.0.1:1",
		"AWS_ACCESS_KEY_ID": "test-key", "AWS_SECRET_ACCESS_KEY": "test-secret",
		"SCANNER_ENABLED": "false", "MAX_UPLOAD_MB": "20", "MAX_STORAGE_MB": "1000",
		"DEFAULT_USER_PLAN": "user", "USER_PLANS_JSON": `[{"name":"user","max_upload_mb":20,"max_storage_mb":1000}]`,
	}
	for name, value := range values {
		t.Setenv(name, value)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for attempt := 0; attempt < 2; attempt++ {
		t.Run(fmt.Sprintf("start_%d", attempt), func(t *testing.T) {
			api, app, err := newCloudApplication(cfg, logger)
			if err != nil {
				t.Fatal(err)
			}
			defer api.Close()
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			stopped := make(chan error, 1)
			go func() { stopped <- app.Listener(listener, fiber.ListenConfig{DisableStartupMessage: true}) }()
			defer func() {
				if err := app.ShutdownWithTimeout(3 * time.Second); err != nil {
					t.Error(err)
				}
				select {
				case err := <-stopped:
					if err != nil {
						t.Error(err)
					}
				case <-time.After(4 * time.Second):
					t.Error("HTTP server did not stop")
				}
			}()
			if err := checkServerHealth(listener.Addr().String(), os.Getpid()); err != nil {
				t.Fatal(err)
			}
			if err := checkServerHealth(listener.Addr().String(), os.Getpid()+1); err == nil {
				t.Fatal("another process accepted as ready")
			}
			client := &http.Client{Timeout: 2 * time.Second}
			for _, path := range []string{"/login", "/api/info/max_upload_size"} {
				resp, err := client.Get("http://" + listener.Addr().String() + path)
				if err != nil {
					t.Fatal(err)
				}
				_, err = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if err != nil || resp.StatusCode != http.StatusOK {
					t.Fatalf("%s: status %d, err %v", path, resp.StatusCode, err)
				}
			}
		})
	}
}
