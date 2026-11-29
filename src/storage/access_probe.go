package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// ErrStorageProbeFailed сообщает о неполном доступе для чтения, не раскрывая сообщения провайдера.
var ErrStorageProbeFailed = errors.New("storage read access was not confirmed")

// ProbeUploadAccess проверяет только объект карантина, используемый сессией PUT.
// Выполняет ограниченные запросы GET/HEAD, не записывает и не удаляет объекты и не меняет настройки бакета.
func (s *S3Store) ProbeUploadAccess(ctx context.Context, uploadID string, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	if uploadID == "" {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return err
		}
		uploadID = hex.EncodeToString(id[:])
	}
	id, err := hex.DecodeString(uploadID)
	if err != nil || len(id) != 16 {
		return errors.New("storage upload ID must contain 32 hexadecimal characters")
	}
	key := "uploads/" + uploadID + "/object"
	logger.InfoContext(ctx, "storage access probe", "bucket", s.quarantineBucket, "upload_id", uploadID, "read_only", true)
	failed := false
	report := func(operation string, err error, attrs ...slog.Attr) {
		outcome := "ok"
		if operation != "ListObjectsV2" && errors.Is(classifyS3(err), ErrObjectMissing) {
			outcome = "missing"
		} else if err != nil {
			outcome = "failed"
			failed = true
		}
		fields := []slog.Attr{slog.String("operation", operation), slog.String("outcome", outcome)}
		fields = append(fields, attrs...)
		// Операция уже указана проверкой; добавляем метаданные SDK без дубликатов.
		for _, field := range ErrorLogAttrs(err) {
			if field.Key != "operation" {
				fields = append(fields, field)
			}
		}
		logger.LogAttrs(ctx, slog.LevelInfo, "storage access probe result", fields...)
	}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	listing, listErr := s.client.ListObjectsV2(probe, &s3.ListObjectsV2Input{Bucket: aws.String(s.quarantineBucket), Prefix: aws.String(key), MaxKeys: aws.Int32(1)})
	cancel()
	var listAttrs []slog.Attr
	if listErr == nil {
		found := false
		for _, object := range listing.Contents {
			if aws.ToString(object.Key) == key {
				found = true
			}
		}
		listAttrs = append(listAttrs, slog.Bool("exact_object_found", found), slog.Bool("list_truncated", aws.ToBool(listing.IsTruncated)))
	}
	report("ListObjectsV2", listErr, listAttrs...)
	probe, cancel = context.WithTimeout(ctx, 5*time.Second)
	head, headErr := s.client.HeadObject(probe, &s3.HeadObjectInput{Bucket: aws.String(s.quarantineBucket), Key: aws.String(key)})
	cancel()
	var headAttrs []slog.Attr
	if headErr == nil {
		headAttrs = append(headAttrs, slog.Int64("object_size_bytes", aws.ToInt64(head.ContentLength)), slog.Bool("session_marker_matches", head.Metadata["upload-session"] == uploadID))
	}
	report("HeadObject", headErr, headAttrs...)
	// GET раскрывает код ошибки S3, который HEAD может скрыть за общим Forbidden.
	// Читаем не более одного байта и сразу закрываем ответ, даже если провайдер игнорирует Range.
	probe, cancel = context.WithTimeout(ctx, 5*time.Second)
	getInput := &s3.GetObjectInput{Bucket: aws.String(s.quarantineBucket), Key: aws.String(key), Range: aws.String("bytes=0-0")}
	if headErr == nil && aws.ToInt64(head.ContentLength) == 0 {
		getInput.Range = nil
	}
	object, getErr := s.client.GetObject(probe, getInput)
	if getErr == nil {
		_, getErr = io.CopyN(io.Discard, object.Body, 1)
		if errors.Is(getErr, io.EOF) {
			getErr = nil
		}
		closeErr := object.Body.Close()
		if getErr == nil {
			getErr = closeErr
		}
	}
	cancel()
	report("GetObject", getErr)
	if failed {
		return ErrStorageProbeFailed
	}
	return nil
}
