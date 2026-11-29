package scanner

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/lyrarma/cloud-api/src/config"
	"github.com/lyrarma/cloud-api/src/models"
)

func TestDisabledScannerFailsClosedWithoutObject(t *testing.T) {
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	service := New(nil, nil, config.ScannerConfig{}, nil)
	result := service.inspect(context.Background(), models.FileEntry{
		OriginalName: "program.exe",
		ContentType:  "application/x-dosexec",
	})
	if result.status != models.FileFailed || result.reason != reasonScannerError {
		t.Fatalf("expected failure without storage, got %+v", result)
	}
	if result.detectedContentType != "" || result.sha256 != "" {
		t.Fatalf("uninspected file must not have detected metadata, got %+v", result)
	}
}

func TestArchiveMetricsCountsOnlyFiles(t *testing.T) {
	listing := []byte("7-Zip 24.00\r\n\r\n----------\r\nPath = folder\r\nSize = 0\r\nFolder = +\r\n\r\nPath = folder/a.txt\r\nSize = 12\r\nFolder = -\r\n\r\nPath = b.bin\r\nSize = 30\r\nFolder = -\r\n")

	entries, err := parseArchiveEntries(listing)
	files := len(entries)
	var size int64
	for _, entry := range entries {
		size += entry.size
	}
	if err != nil {
		t.Fatal(err)
	}
	if files != 2 || size != 42 {
		t.Fatalf("unexpected archive metrics: files=%d size=%d", files, size)
	}
}

func TestArchiveMetricsRejectsInvalidSize(t *testing.T) {
	listing := []byte("----------\nPath = file\nSize = invalid\nFolder = -\n")
	if _, err := parseArchiveEntries(listing); err == nil {
		t.Fatal("expected invalid archive size to be rejected")
	}
}

func TestSafeReadLimit(t *testing.T) {
	if limit := safeReadLimit(10); limit != 11 {
		t.Fatalf("unexpected read limit: %d", limit)
	}
	if limit := safeReadLimit(math.MaxInt64); limit != math.MaxInt64 {
		t.Fatalf("unexpected maximum read limit: %d", limit)
	}
}

func TestArchiveDecodeBoundsActualOutput(t *testing.T) {
	for _, test := range []struct {
		name   string
		actual int
		bad    bool
	}{{"exact", 4, false}, {"short", 3, true}, {"oversized", 1000000, true}} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			script := filepath.Join(directory, "decoder.sh")
			if err := os.WriteFile(script, []byte("#!/bin/sh\nhead -c "+strconv.Itoa(test.actual)+" /dev/zero\n"), 0700); err != nil {
				t.Fatal(err)
			}
			settings := archiveTestSettings(t, script)
			service := New(nil, nil, settings, nil)
			staged, err := os.CreateTemp(directory, "member-*")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			err = service.decodeArchiveEntry(ctx, "ignored", archiveEntry{name: "entry", size: 4}, staged)
			if (err != nil) != test.bad {
				t.Fatalf("decode error: %v", err)
			}
			info, err := os.Stat(staged.Name())
			if err != nil || info.Size() > 5 {
				t.Fatalf("decoder exceeded disk bound: %v %v", info, err)
			}
		})
	}
}

func archiveTestSettings(t *testing.T, command string) config.ScannerConfig {
	t.Helper()
	file := filepath.Join(t.TempDir(), "config.env")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{"CONFIG_FILE": file, "DATABASE_URL": "postgres://localhost/test", "USERS_DATABASE_URL": "postgres://localhost/users", "JWT_SECRET": "test-signing-secret-with-at-least-32-bytes", "S3_BUCKET": "files", "S3_QUARANTINE_BUCKET": "quarantine", "AWS_REGION": "test", "MAX_UPLOAD_MB": "10", "MAX_STORAGE_MB": "100", "DEFAULT_USER_PLAN": "user", "USER_PLANS_JSON": `[{"name":"user","max_upload_mb":10,"max_storage_mb":100}]`, "SCANNER_ARCHIVE_COMMAND": command} {
		t.Setenv(key, value)
	}
	settings, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return settings.Scanner()
}

func TestCommandCancellationKillsWrapperChildren(t *testing.T) {
	script := filepath.Join(t.TempDir(), "wrapper.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 30 &\nwait\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, _, err := runCommand(ctx, script)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("cancellation was ignored")
	}
	if time.Since(started) > 3*time.Second {
		t.Fatal("descendant pipes blocked cancellation")
	}
}

func TestPausedScannerNeverClaimsOrPromotesFiles(t *testing.T) {
	archiveTestSettings(t, "unused")
	t.Setenv("SCANNER_PAUSED", "true")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	settings := cfg.Scanner()
	// Nil stores make any accidental queue claim fail the test immediately.
	service := New(nil, nil, settings, nil)
	if err := service.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	idle := make(chan struct{})
	go func() { service.workers.Wait(); close(idle) }()
	select {
	case <-idle:
	case <-time.After(time.Second):
		t.Fatal("paused scanner launched a worker")
	}
}
