package storage

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/lyrarma/cloud-api/src/models"
)

// ErrObjectMissing distinguishes absent data from authorization and transport failures.
var ErrObjectMissing = errors.New("S3 object or multipart upload not found")

// ErrMultipartInvalid identifies a permanently invalid S3 completion manifest.
var ErrMultipartInvalid = errors.New("S3 multipart manifest is invalid")

// ErrUploadSessionMismatch identifies an object without the expected server-authored marker.
var ErrUploadSessionMismatch = errors.New("object session marker mismatch")

func classifyS3(err error) error {
	if err == nil {
		return nil
	}
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "NoSuchKey", "NotFound", "NoSuchUpload":
			return fmt.Errorf("%w: %w", ErrObjectMissing, err)
		case "InvalidPart", "InvalidPartOrder", "EntityTooSmall", "BadDigest":
			return fmt.Errorf("%w: %w", ErrMultipartInvalid, err)
		}
	}
	return err
}

// StartMultipart creates an isolated upload with server-authored session metadata.
func (s *S3Store) StartMultipart(ctx context.Context, u models.UploadSession) (string, error) {
	input := &s3.CreateMultipartUploadInput{Bucket: aws.String(s.quarantineBucket), Key: aws.String(u.ObjectKey), ContentType: aws.String(u.ContentType), Metadata: map[string]string{"upload-session": u.ID}}
	if u.ChecksumSHA256 {
		input.ChecksumAlgorithm = types.ChecksumAlgorithmSha256
		input.ChecksumType = types.ChecksumTypeComposite
	}
	result, err := s.client.CreateMultipartUpload(ctx, input)
	if err != nil {
		return "", fmt.Errorf("initiate multipart: %w", err)
	}
	if aws.ToString(result.UploadId) == "" {
		return "", errors.New("S3 returned an empty upload ID")
	}
	return aws.ToString(result.UploadId), nil
}

// SignUpload signs the exact part number and size. S3 must enforce signed Content-Length.
// The returned headers are required; browsers supply Content-Length themselves.
func (s *S3Store) SignUpload(ctx context.Context, u models.UploadSession, number int, digest string, ttl time.Duration) (models.SignedUpload, error) {
	size, ok := u.PartBytes(number)
	if !ok {
		return models.SignedUpload{}, errors.New("invalid part number")
	}
	headers := map[string]string{}
	var target string
	if u.Mode == "multipart" {
		input := &s3.UploadPartInput{Bucket: aws.String(s.quarantineBucket), Key: aws.String(u.ObjectKey), UploadId: aws.String(u.S3UploadID), PartNumber: aws.Int32(int32(number)), ContentLength: aws.Int64(size)}
		if u.ChecksumSHA256 {
			input.ChecksumSHA256 = aws.String(digest)
		}
		result, err := s.presigner.PresignUploadPart(ctx, input, func(o *s3.PresignOptions) { o.Expires = ttl })
		if err != nil {
			return models.SignedUpload{}, err
		}
		target = result.URL
		copySignedHeaders(headers, result.SignedHeader)
	} else {
		input := &s3.PutObjectInput{Bucket: aws.String(s.quarantineBucket), Key: aws.String(u.ObjectKey), ContentType: aws.String(u.ContentType), ContentLength: aws.Int64(size), Metadata: map[string]string{"upload-session": u.ID}}
		if u.ChecksumSHA256 {
			input.ChecksumSHA256 = aws.String(digest)
		}
		result, err := s.presigner.PresignPutObject(ctx, input, func(o *s3.PresignOptions) { o.Expires = ttl })
		if err != nil {
			return models.SignedUpload{}, err
		}
		target = result.URL
		copySignedHeaders(headers, result.SignedHeader)
	}
	var err error
	if target, err = s.uploadGateway.Rewrite(target); err != nil {
		return models.SignedUpload{}, err
	}
	return models.SignedUpload{URL: target, Method: "PUT", Headers: headers, ExpiresAt: time.Now().UTC().Add(ttl), Size: size}, nil
}

func copySignedHeaders(target map[string]string, source http.Header) {
	for name, values := range source {
		if strings.EqualFold(name, "host") || strings.EqualFold(name, "content-length") {
			continue
		}
		target[name] = strings.Join(values, ",")
	}
}

// ListUploadParts follows pagination and never trusts a client-supplied completion manifest.
func (s *S3Store) ListUploadParts(ctx context.Context, u models.UploadSession) ([]models.UploadPart, error) {
	result := make([]models.UploadPart, 0)
	pages := s3.NewListPartsPaginator(s.client, &s3.ListPartsInput{Bucket: aws.String(s.quarantineBucket), Key: aws.String(u.ObjectKey), UploadId: aws.String(u.S3UploadID)}, func(o *s3.ListPartsPaginatorOptions) { o.StopOnDuplicateToken = true })
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, classifyS3(err)
		}
		for _, p := range page.Parts {
			result = append(result, models.UploadPart{Number: int(aws.ToInt32(p.PartNumber)), Size: aws.ToInt64(p.Size), ETag: aws.ToString(p.ETag), SHA256: aws.ToString(p.ChecksumSHA256)})
		}
		if len(result) > 10000 {
			return nil, errors.New("S3 returned too many parts")
		}
	}
	return result, nil
}

// CompleteMultipart assembles only the persisted manifest, making concurrent retries safe.
func (s *S3Store) CompleteMultipart(ctx context.Context, u models.UploadSession) error {
	parts := make([]types.CompletedPart, 0, len(u.Parts))
	for _, p := range u.Parts {
		part := types.CompletedPart{PartNumber: aws.Int32(int32(p.Number)), ETag: aws.String(p.ETag)}
		if u.ChecksumSHA256 {
			part.ChecksumSHA256 = aws.String(p.SHA256)
		}
		parts = append(parts, part)
	}
	_, err := s.client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String(s.quarantineBucket), Key: aws.String(u.ObjectKey), UploadId: aws.String(u.S3UploadID), MultipartUpload: &types.CompletedMultipartUpload{Parts: parts}, MpuObjectSize: aws.Int64(u.ExpectedSize)})
	return classifyS3(err)
}

// HeadUpload verifies both object size and the server-authored session marker.
func (s *S3Store) HeadUpload(ctx context.Context, u models.UploadSession, key string) (int64, string, error) {
	result, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(s.quarantineBucket), Key: aws.String(key)})
	if err != nil {
		return 0, "", classifyS3(err)
	}
	if result.Metadata["upload-session"] != u.ID {
		return 0, "", ErrUploadSessionMismatch
	}
	return aws.ToInt64(result.ContentLength), aws.ToString(result.ETag), nil
}

// FreezeUpload copies a small PUT into an unguessable, unsigned scanner key.
// A replayed presigned PUT can then only modify disposable staging data.
func (s *S3Store) FreezeUpload(ctx context.Context, u models.UploadSession, etag string) error {
	_, err := s.client.CopyObject(ctx, &s3.CopyObjectInput{Bucket: aws.String(s.quarantineBucket), Key: aws.String(models.FileObjectKey(u.OwnerID, u.FileID)), CopySource: aws.String(url.PathEscape(s.quarantineBucket + "/" + u.ObjectKey)), CopySourceIfMatch: aws.String(etag)})
	return classifyS3(err)
}

// AbortMultipart verifies removal after abort; callers retain quota until the grace period.
func (s *S3Store) AbortMultipart(ctx context.Context, u models.UploadSession) error {
	_, err := s.client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: aws.String(s.quarantineBucket), Key: aws.String(u.ObjectKey), UploadId: aws.String(u.S3UploadID)})
	if err != nil && !errors.Is(classifyS3(err), ErrObjectMissing) {
		return err
	}
	parts, err := s.ListUploadParts(ctx, u)
	if errors.Is(err, ErrObjectMissing) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(parts) > 0 {
		return errors.New("multipart parts remain after abort")
	}
	return nil
}

// AbortUnknownMultiparts recovers initiation that succeeded before its ID was persisted.
// Only exact session keys are eligible; unrelated uploads are never cleaned by a prefix alone.
func (s *S3Store) AbortUnknownMultiparts(ctx context.Context, u models.UploadSession) error {
	pages := s3.NewListMultipartUploadsPaginator(s.client, &s3.ListMultipartUploadsInput{Bucket: aws.String(s.quarantineBucket), Prefix: aws.String(u.ObjectKey)}, func(o *s3.ListMultipartUploadsPaginatorOptions) { o.StopOnDuplicateToken = true })
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, upload := range page.Uploads {
			if aws.ToString(upload.Key) != u.ObjectKey {
				continue
			}
			copy := u
			copy.S3UploadID = aws.ToString(upload.UploadId)
			if err := s.AbortMultipart(ctx, copy); err != nil {
				return err
			}
		}
	}
	return nil
}
