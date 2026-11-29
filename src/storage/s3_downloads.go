package storage

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// DownloadRange opens the complete object or one inclusive byte range without buffering.
func (s *S3Store) DownloadRange(ctx context.Context, key, byteRange string) (io.ReadCloser, int64, error) {
	input := &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)}
	if byteRange != "" {
		input.Range = aws.String(byteRange)
	}
	result, err := s.client.GetObject(ctx, input)
	if err != nil {
		return nil, 0, fmt.Errorf("get object range: %w", classifyS3(err))
	}
	return result.Body, aws.ToInt64(result.ContentLength), nil
}

// ConfirmObjectDeleted verifies that neither bucket retains a readable current object.
// Versioned buckets require a separate provider lifecycle for noncurrent versions.
func (s *S3Store) ConfirmObjectDeleted(ctx context.Context, key string) error {
	for _, bucket := range []string{s.bucket, s.quarantineBucket} {
		_, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
		if errors.Is(classifyS3(err), ErrObjectMissing) {
			continue
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("deleted object still exists")
	}
	return nil
}

// CleanupBucketObject deletes and verifies one explicitly selected private bucket copy.
func (s *S3Store) CleanupBucketObject(ctx context.Context, target, key string) error {
	bucket := s.quarantineBucket
	if target == "primary" {
		bucket = s.bucket
	} else if target != "quarantine" {
		return fmt.Errorf("invalid cleanup bucket")
	}
	if err := s.deleteFile(ctx, bucket, key); err != nil {
		return err
	}
	_, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if errors.Is(classifyS3(err), ErrObjectMissing) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("cleanup object still exists")
}
