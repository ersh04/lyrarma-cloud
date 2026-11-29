package config

import (
	"testing"
	"time"
)

func TestUploadConfigurationBounds(t *testing.T) {
	if err := DefaultUploadConfig().Validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*UploadConfig){
		func(c *UploadConfig) { c.PartSize = 1 }, func(c *UploadConfig) { c.PartSize = (5 << 30) + 1 }, func(c *UploadConfig) { c.URLTTL = 2 * time.Hour },
		func(c *UploadConfig) { c.SessionTTL = c.URLTTL }, func(c *UploadConfig) { c.CleanupGrace = time.Second }, func(c *UploadConfig) { c.ParallelParts = 100 }, func(c *UploadConfig) { c.LegacyMaxBytes = 1 << 30 },
	} {
		c := DefaultUploadConfig()
		change(&c)
		if c.Validate() == nil {
			t.Fatal("unsafe configuration accepted")
		}
	}
	cfg, err := loadUploads(map[string]string{"UPLOAD_PART_SIZE_MB": "64", "UPLOAD_PARALLEL_PARTS": "3", "UPLOAD_CHECKSUM_SHA256": "true"})
	if err != nil || cfg.PartSize != 64<<20 || cfg.ParallelParts != 3 || !cfg.ChecksumSHA256 {
		t.Fatalf("configuration override: %+v %v", cfg, err)
	}
}

func TestLoadUploadGateway(t *testing.T) {
	setValidEnvironment(t)
	t.Setenv("UPLOAD_GATEWAY_URL", "https://cloud.example.test/_s3-upload/")
	t.Setenv("S3_ENDPOINT", "https://s3.example.test/")
	t.Setenv("S3_USE_PATH_STYLE", "true")
	cfg, err := Load()
	if err != nil || cfg.Uploads().GatewayURL != "https://cloud.example.test/_s3-upload/" {
		t.Fatalf("gateway settings not loaded: %v", err)
	}
	t.Setenv("S3_USE_PATH_STYLE", "false")
	if _, err := Load(); err == nil {
		t.Fatal("gateway accepted virtual-hosted S3 addressing")
	}
	t.Setenv("UPLOAD_GATEWAY_URL", "")
	if _, err := Load(); err != nil {
		t.Fatalf("direct mode became incompatible: %v", err)
	}
}

func TestRuntimeAndScannerMemorySettings(t *testing.T) {
	setValidEnvironment(t)
	t.Setenv("RUNTIME_MEMORY_MB", "")
	t.Setenv("SCANNER_WORKERS", "")
	t.Setenv("SCANNER_PAUSED", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RuntimeMemoryBytes() != 256<<20 || cfg.Scanner().WorkerCount() != 1 || cfg.Scanner().Paused() {
		t.Fatal("unexpected low-memory defaults")
	}
	t.Setenv("RUNTIME_MEMORY_MB", "128")
	t.Setenv("SCANNER_PAUSED", "true")
	cfg, err = Load()
	if err != nil || cfg.RuntimeMemoryBytes() != 128<<20 || !cfg.Scanner().Paused() || !cfg.Scanner().Enabled() {
		t.Fatalf("pause must preserve scanner policy: %v", err)
	}
	t.Setenv("RUNTIME_MEMORY_MB", "63")
	if _, err := Load(); err == nil {
		t.Fatal("unsafe Go memory target accepted")
	}
	t.Setenv("RUNTIME_MEMORY_MB", "256")
	t.Setenv("SCANNER_PAUSED", "invalid")
	if _, err := Load(); err == nil {
		t.Fatal("invalid scanner pause accepted")
	}
}
