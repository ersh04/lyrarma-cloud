package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/lyrarma/cloud-api/src/uploadgateway"
)

// S3StoreConfig contains the S3 connection settings.
type S3StoreConfig struct {
	Bucket           string
	QuarantineBucket string
	Region           string
	Endpoint         string
	AccessKeyID      string
	SecretAccessKey  string
	UsePathStyle     bool
	UploadGatewayURL string
}

// S3Store stores file contents in S3-compatible storage.
type S3Store struct {
	bucket                string
	quarantineBucket      string
	client                *s3.Client
	transferManagerClient *transfermanager.Client
	presigner             *s3.PresignClient
	uploadGateway         *uploadgateway.Gateway
	streamUploads         chan struct{}
}

// NewS3Store creates an S3-compatible storage client.
func NewS3Store(ctx context.Context, settings S3StoreConfig) (*S3Store, error) {
	settings.Bucket = strings.TrimSpace(settings.Bucket)
	settings.QuarantineBucket = strings.TrimSpace(settings.QuarantineBucket)
	settings.Region = strings.TrimSpace(settings.Region)
	settings.Endpoint = strings.TrimSpace(settings.Endpoint)
	settings.AccessKeyID = strings.TrimSpace(settings.AccessKeyID)
	settings.SecretAccessKey = strings.TrimSpace(settings.SecretAccessKey)

	if settings.Bucket == "" {
		return nil, fmt.Errorf("S3 bucket name is not set")
	}
	if settings.QuarantineBucket == "" {
		return nil, fmt.Errorf("S3 quarantine bucket name is not set")
	}
	if settings.QuarantineBucket == settings.Bucket {
		return nil, fmt.Errorf("S3 quarantine bucket must differ from the files bucket")
	}
	if settings.Region == "" {
		return nil, fmt.Errorf("S3 region is not set")
	}
	if (settings.AccessKeyID == "") != (settings.SecretAccessKey == "") {
		return nil, fmt.Errorf("S3 access key and secret must be set together")
	}

	gateway, err := uploadgateway.New(settings.UploadGatewayURL, settings.Endpoint, settings.QuarantineBucket, settings.UsePathStyle)
	if err != nil {
		return nil, err
	}

	options := []func(*awsconfig.LoadOptions) error{
		awsconfig.WithRegion(settings.Region),
		awsconfig.WithHTTPClient(&http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, ResponseHeaderTimeout: 30 * time.Second, TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: 90 * time.Second, MaxIdleConns: 100, MaxIdleConnsPerHost: 32}}),
		awsconfig.WithRetryMaxAttempts(3),
	}
	if settings.AccessKeyID != "" {
		options = append(options, awsconfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(
				settings.AccessKeyID,
				settings.SecretAccessKey,
				"",
			),
		))
	}

	cfg, err := awsconfig.LoadDefaultConfig(ctx, options...)
	if err != nil {
		return nil, fmt.Errorf("load S3 configuration: %w", err)
	}

	client := s3.NewFromConfig(cfg, func(options *s3.Options) {
		if settings.Endpoint != "" {
			options.BaseEndpoint = aws.String(settings.Endpoint)
		}
		options.UsePathStyle = settings.UsePathStyle
	})

	return &S3Store{
		bucket:           settings.Bucket,
		quarantineBucket: settings.QuarantineBucket,
		client:           client,
		transferManagerClient: transfermanager.New(client, func(o *transfermanager.Options) {
			o.PartSizeBytes = 32 * 1024 * 1024
			o.Concurrency = 1
		}),
		presigner:     s3.NewPresignClient(client),
		uploadGateway: gateway,
		streamUploads: make(chan struct{}, 1),
	}, nil
}

// UploadFile uploads file content to S3
func (storage *S3Store) UploadFile(
	ctx context.Context,
	key string,
	body io.Reader,
	contentType string,
) error {
	return storage.uploadFile(ctx, storage.bucket, key, body, contentType)
}

// UploadQuarantineFile uploads a new object to the isolated bucket
func (storage *S3Store) UploadQuarantineFile(
	ctx context.Context,
	key string,
	body io.Reader,
	contentType string,
) error {
	return storage.uploadFile(ctx, storage.quarantineBucket, key, body, contentType)
}

func (storage *S3Store) uploadFile(
	ctx context.Context,
	bucket, key string,
	body io.Reader,
	contentType string,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Serialize Go-mediated uploads so concurrent callers cannot multiply part buffers.
	// Browser uploads through Nginx and server-side S3 copies do not use this slot.
	if storage.streamUploads != nil {
		select {
		case storage.streamUploads <- struct{}{}:
			defer func() { <-storage.streamUploads }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := storage.transferManagerClient.UploadObject(ctx, &transfermanager.UploadObjectInput{
		Bucket:      aws.String(bucket),
		Key:         aws.String(key),
		Body:        body,
		ContentType: aws.String(contentType),
	})
	if err != nil {
		return fmt.Errorf("upload object %q to S3 bucket %q: %w", key, bucket, err)
	}
	return nil
}

// DownloadFile opens an S3 object for streaming reads
func (storage *S3Store) DownloadFile(
	ctx context.Context,
	key string,
) (io.ReadCloser, string, error) {
	return storage.downloadFile(ctx, storage.bucket, key)
}

// DownloadQuarantineFile opens an isolated bucket object for scanning
func (storage *S3Store) DownloadQuarantineFile(
	ctx context.Context,
	key string,
) (io.ReadCloser, string, error) {
	return storage.downloadFile(ctx, storage.quarantineBucket, key)
}

func (storage *S3Store) downloadFile(
	ctx context.Context,
	bucket, key string,
) (io.ReadCloser, string, error) {
	result, err := storage.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, "", fmt.Errorf("get object %q from S3 bucket %q: %w", key, bucket, err)
	}

	contentType := ""
	if result.ContentType != nil {
		contentType = *result.ContentType
	}
	return result.Body, contentType, nil
}

// DeleteFile removes an object from S3
func (storage *S3Store) DeleteFile(ctx context.Context, key string) error {
	return storage.deleteFile(ctx, storage.bucket, key)
}

// DeleteQuarantineFile removes an object from the isolated bucket
func (storage *S3Store) DeleteQuarantineFile(ctx context.Context, key string) error {
	return storage.deleteFile(ctx, storage.quarantineBucket, key)
}

func (storage *S3Store) deleteFile(ctx context.Context, bucket, key string) error {
	_, err := storage.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return fmt.Errorf("delete object %q from S3 bucket %q: %w", key, bucket, err)
	}
	return nil
}

// PromoteQuarantineFile moves an inspected object to the primary bucket
func (storage *S3Store) PromoteQuarantineFile(
	ctx context.Context,
	quarantineKey, fileKey, contentType string,
) error {
	_, err := storage.client.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket:            aws.String(storage.bucket),
		Key:               aws.String(fileKey),
		CopySource:        aws.String(url.PathEscape(storage.quarantineBucket + "/" + quarantineKey)),
		ContentType:       aws.String(contentType),
		MetadataDirective: "REPLACE",
	})
	if err == nil {
		return nil
	}

	var apiError smithy.APIError
	if errors.As(err, &apiError) && (apiError.ErrorCode() == "EntityTooLarge" || (apiError.ErrorCode() == "InvalidRequest" && strings.Contains(strings.ToLower(apiError.ErrorMessage()), "5 gb"))) {
		return storage.multipartPromotion(ctx, quarantineKey, fileKey, contentType)
	}
	if !errors.As(err, &apiError) || apiError.ErrorCode() != "InvalidRequest" ||
		!strings.Contains(strings.ToLower(apiError.ErrorMessage()), "copying manifest objects is not supported") {
		return fmt.Errorf("promote object %q from quarantine: %w", quarantineKey, err)
	}

	body, _, err := storage.DownloadQuarantineFile(ctx, quarantineKey)
	if err != nil {
		return fmt.Errorf("read object %q for streaming promotion: %w", quarantineKey, err)
	}
	defer body.Close()

	if err := storage.UploadFile(ctx, fileKey, body, contentType); err != nil {
		return fmt.Errorf("promote object %q from quarantine using stream: %w", quarantineKey, err)
	}
	return nil
}
