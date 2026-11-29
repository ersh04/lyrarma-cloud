package main

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"time"

	"github.com/lyrarma/cloud-api/src/config"
	"github.com/lyrarma/cloud-api/src/storage"
)

// checkUploadStorage использует учётные данные приложения, не подключаясь к базам данных.
func checkUploadStorage(uploadID string, output io.Writer) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	settings := cfg.Storage()
	logger := slog.New(slog.NewTextHandler(output, nil))
	endpointHost := "AWS-default"
	if settings.Endpoint() != "" {
		endpoint, parseErr := url.Parse(settings.Endpoint())
		if parseErr != nil {
			return parseErr
		}
		endpointHost = endpoint.Hostname()
	}
	logger.Info("storage probe configuration", "endpoint_host", endpointHost, "region", settings.Region(), "path_style", settings.UsePathStyle())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	objects, err := storage.NewS3Store(ctx, storage.S3StoreConfig{
		Bucket: settings.Bucket(), QuarantineBucket: settings.QuarantineBucket(), Region: settings.Region(), Endpoint: settings.Endpoint(),
		AccessKeyID: settings.AccessKeyID(), SecretAccessKey: settings.SecretAccessKey(), UsePathStyle: settings.UsePathStyle(),
	})
	if err != nil {
		return err
	}
	return objects.ProbeUploadAccess(ctx, uploadID, logger)
}
