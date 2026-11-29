package storage

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// multipartPromotion copies large approved objects entirely inside S3.
// Bucket lifecycle rules must abort abandoned promotion uploads after a process crash.
func (s *S3Store) multipartPromotion(ctx context.Context, source, target, contentType string) error {
	head, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(s.quarantineBucket), Key: aws.String(source)})
	if err != nil {
		return err
	}
	started, err := s.client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String(s.bucket), Key: aws.String(target), ContentType: aws.String(contentType)})
	if err != nil {
		return err
	}
	completed := false
	defer func() {
		if completed {
			return
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = s.client.AbortMultipartUpload(cleanup, &s3.AbortMultipartUploadInput{Bucket: aws.String(s.bucket), Key: aws.String(target), UploadId: started.UploadId})
	}()
	parts, err := s.copyPromotionParts(ctx, source, target, aws.ToInt64(head.ContentLength), aws.ToString(head.ETag), aws.ToString(started.UploadId))
	if err != nil {
		return err
	}
	_, err = s.client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String(s.bucket), Key: aws.String(target), UploadId: started.UploadId, MultipartUpload: &types.CompletedMultipartUpload{Parts: parts}})
	completed = err == nil
	return err
}

func (s *S3Store) copyPromotionParts(ctx context.Context, source, target string, size int64, etag, uploadID string) ([]types.CompletedPart, error) {
	const partSize = int64(1 << 30)
	result := make([]types.CompletedPart, 0, 1+size/partSize)
	for start := int64(0); start < size; start += partSize {
		number := int32(len(result) + 1)
		end := min(size-1, start+partSize-1)
		part, err := s.client.UploadPartCopy(ctx, &s3.UploadPartCopyInput{Bucket: aws.String(s.bucket), Key: aws.String(target), UploadId: aws.String(uploadID), PartNumber: aws.Int32(number), CopySource: aws.String(url.PathEscape(s.quarantineBucket + "/" + source)), CopySourceIfMatch: aws.String(etag), CopySourceRange: aws.String(fmt.Sprintf("bytes=%d-%d", start, end))})
		if err != nil {
			return nil, err
		}
		if part.CopyPartResult == nil || aws.ToString(part.CopyPartResult.ETag) == "" {
			return nil, fmt.Errorf("S3 returned no promotion part ETag")
		}
		result = append(result, types.CompletedPart{PartNumber: aws.Int32(number), ETag: part.CopyPartResult.ETag})
	}
	return result, nil
}
