package config

import (
	"fmt"
	"time"
)

// UploadConfig bounds uploads, recovery and the compatibility route.
type UploadConfig struct {
	GatewayURL         string
	MultipartThreshold int64
	PartSize           int64
	ParallelParts      int
	MaxActive          int
	URLTTL             time.Duration
	SessionTTL         time.Duration
	CleanupGrace       time.Duration
	RecoveryInterval   time.Duration
	OperationTimeout   time.Duration
	ChecksumSHA256     bool
	LegacyMaxBytes     int64
}

// DefaultUploadConfig provides conservative defaults independent of user plans.
func DefaultUploadConfig() UploadConfig {
	return UploadConfig{MultipartThreshold: 64 << 20, PartSize: 32 << 20, ParallelParts: 4, MaxActive: 32,
		URLTTL: 15 * time.Minute, SessionTTL: 24 * time.Hour, CleanupGrace: time.Hour,
		RecoveryInterval: 30 * time.Second, OperationTimeout: 2 * time.Minute, LegacyMaxBytes: 16 << 20}
}

// Uploads returns the validated upload settings.
func (c Config) Uploads() UploadConfig { return c.uploads }

func loadUploads(values map[string]string) (UploadConfig, error) {
	c := DefaultUploadConfig()
	c.GatewayURL = value(values, "UPLOAD_GATEWAY_URL", "")
	var err error
	for name, target := range map[string]*int64{"UPLOAD_MULTIPART_THRESHOLD_MB": &c.MultipartThreshold, "UPLOAD_PART_SIZE_MB": &c.PartSize, "UPLOAD_LEGACY_MAX_MB": &c.LegacyMaxBytes} {
		if *target, err = positiveMebibytesValue(values, name, *target); err != nil {
			return c, err
		}
	}
	for name, target := range map[string]*int{"UPLOAD_PARALLEL_PARTS": &c.ParallelParts, "UPLOAD_MAX_ACTIVE": &c.MaxActive} {
		if *target, err = positiveIntegerValue(values, name, *target); err != nil {
			return c, err
		}
	}
	for name, target := range map[string]*time.Duration{"UPLOAD_URL_TTL": &c.URLTTL, "UPLOAD_SESSION_TTL": &c.SessionTTL, "UPLOAD_CLEANUP_GRACE": &c.CleanupGrace, "UPLOAD_RECOVERY_INTERVAL": &c.RecoveryInterval, "UPLOAD_OPERATION_TIMEOUT": &c.OperationTimeout} {
		if *target, err = positiveDurationValue(values, name, *target); err != nil {
			return c, err
		}
	}
	if c.ChecksumSHA256, err = boolValue(values, "UPLOAD_CHECKSUM_SHA256", false); err != nil {
		return c, err
	}
	return c, c.Validate()
}

// Validate rejects settings that violate S3 limits or permit unbounded buffering.
func (c UploadConfig) Validate() error {
	if c.PartSize < 5<<20 || c.PartSize > 5<<30 || c.MultipartThreshold > 5<<30 || c.MultipartThreshold < 1 || c.LegacyMaxBytes > 64<<20 || c.LegacyMaxBytes < 1 {
		return fmt.Errorf("invalid upload sizes: parts must be 5 MiB–5 GiB, PUT at most 5 GiB, legacy at most 64 MiB")
	}
	if c.ParallelParts < 1 || c.ParallelParts > 16 || c.MaxActive < 1 || c.MaxActive > 1000 || c.URLTTL < time.Second || c.URLTTL > time.Hour || c.SessionTTL <= c.URLTTL || c.CleanupGrace < c.OperationTimeout || c.OperationTimeout < time.Second || c.RecoveryInterval < time.Second {
		return fmt.Errorf("invalid upload concurrency, expiry or recovery settings")
	}
	return nil
}
