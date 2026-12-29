package gdprartifacts

import (
	"context"
	"errors"
	"log/slog"
	"path"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/skadia-app/skadia/services/api/internal/storagecleanup"
)

func (s *S3Store) accountPrefix(kind, user string) (string, string, error) {
	if !storagecleanup.ValidID(user) {
		return "", "", storagecleanup.Failure("invalid account prefix")
	}
	bucket, base, err := s.bucketAndPrefix(kind)
	if err != nil {
		return "", "", err
	}
	if err := s.cfg.validatePrefixes(); err != nil {
		return "", "", err
	}
	return bucket, path.Join(base, user) + "/", nil
}

// Validate both destinations together before either can be used. The library
// can reserve a named directory, but always sweeps its account and legacy roots.
func (cfg S3Config) validatePrefixes() error {
	if err := cfg.checkPrefix("S3_EXPORTS_PREFIX", cfg.ExportBucket, cfg.ExportPrefix); err != nil {
		return err
	}
	if err := cfg.checkPrefix("S3_IMPORTS_PREFIX", cfg.ImportBucket, cfg.ImportPrefix); err != nil {
		return err
	}
	if cfg.ExportBucket != cfg.ImportBucket {
		return nil
	}
	return storagecleanup.ValidateTransferPrefixes(cfg.ExportPrefix, cfg.ImportPrefix)
}

func (cfg S3Config) checkPrefix(setting, bucket, prefix string) error {
	root, _, _ := strings.Cut(prefix, "/")
	if root == ".." {
		return storagecleanup.Failure(setting + " must stay within the bucket")
	}
	if bucket != "" && slices.Contains(cfg.LibraryBuckets, bucket) && storagecleanup.OverlapsLibrary(prefix) {
		return storagecleanup.Failure(setting + " must use a separate directory in a shared library bucket")
	}
	return nil
}

func (s *S3Store) jobPrefix(p ArtifactPrefix) (string, string, error) {
	if !storagecleanup.ValidID(p.JobID) {
		return "", "", storagecleanup.Failure("invalid job prefix")
	}
	bucket, account, err := s.accountPrefix(p.Kind, p.UserID)
	return bucket, account + p.JobID + "/", err
}

func (s *S3Store) DeleteAccount(ctx context.Context, kind, user string) error {
	bucket, prefix, err := s.accountPrefix(kind, user)
	if err != nil {
		return err
	}
	return errors.Join(s.abortUploads(ctx, bucket, prefix), s.deleteObjects(ctx, bucket, prefix))
}

func (s *S3Store) DeletePrefix(ctx context.Context, p ArtifactPrefix) error {
	bucket, prefix, err := s.jobPrefix(p)
	if err != nil {
		return err
	}
	return s.deleteObjects(ctx, bucket, prefix)
}

func (s *S3Store) deleteObjects(ctx context.Context, bucket, prefix string) error {
	input := &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String(prefix)}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := s.client.ListObjectsV2(ctx, input)
		if err != nil {
			if storagecleanup.Denied(err) {
				return storagecleanup.Failure("permission denied")
			}
			return storagecleanup.Failure("list transfer objects failed")
		}
		if err := s.deletePage(ctx, bucket, prefix, page.Contents); err != nil {
			return err
		}
		if !aws.ToBool(page.IsTruncated) {
			return nil
		}
		next := aws.ToString(page.NextContinuationToken)
		if next == "" || next == aws.ToString(input.ContinuationToken) {
			return storagecleanup.Failure("invalid transfer continuation token")
		}
		input.ContinuationToken = page.NextContinuationToken
	}
}

func (s *S3Store) AbortIncompleteUploads(ctx context.Context, p ArtifactPrefix) error {
	bucket, prefix, err := s.jobPrefix(p)
	if err != nil {
		return err
	}
	return s.abortUploads(ctx, bucket, prefix)
}

func (s *S3Store) CountIncompleteUploads(ctx context.Context, p ArtifactPrefix) (int, error) {
	bucket, prefix, err := s.bucketAndPrefix(p.Kind)
	if p.UserID != "" || p.JobID != "" {
		bucket, prefix, err = s.jobPrefix(p)
	} else if prefix != "" {
		prefix += "/"
	}
	if err != nil {
		return 0, err
	}
	return s.walkUploads(ctx, bucket, prefix, nil)
}

func (s *S3Store) abortUploads(ctx context.Context, bucket, prefix string) error {
	denied := false
	_, err := s.walkUploads(ctx, bucket, prefix, func(u s3types.MultipartUpload) error {
		_, err := s.client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: aws.String(bucket), Key: u.Key, UploadId: u.UploadId})
		if _, gone := errors.AsType[*s3types.NoSuchUpload](err); gone {
			return nil
		}
		if storagecleanup.Denied(err) {
			denied = true
			return nil
		}
		return err
	})
	if storagecleanup.Denied(err) {
		denied = true
		err = nil
	}
	if denied {
		slog.Warn("transfer cleanup: multipart access denied")
	}
	if err != nil {
		return storagecleanup.Failure("multipart cleanup failed")
	}
	return nil
}

func (s *S3Store) walkUploads(ctx context.Context, bucket, prefix string, visit func(s3types.MultipartUpload) error) (int, error) {
	input := &s3.ListMultipartUploadsInput{Bucket: aws.String(bucket), Prefix: aws.String(prefix)}
	count := 0
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		page, err := s.client.ListMultipartUploads(ctx, input)
		if err != nil {
			return 0, err
		}
		if err := visitUploads(prefix, page.Uploads, visit); err != nil {
			return 0, err
		}
		count += len(page.Uploads)
		if !aws.ToBool(page.IsTruncated) {
			return count, nil
		}
		key, id := aws.ToString(page.NextKeyMarker), aws.ToString(page.NextUploadIdMarker)
		// Directory buckets and their access points use only a key marker.
		// Other buckets need both markers to resume within a single key.
		directory := strings.HasSuffix(bucket, "--x-s3") || strings.HasSuffix(bucket, "--xa-s3")
		if key == "" || (id == "" && !directory) ||
			(key == aws.ToString(input.KeyMarker) && id == aws.ToString(input.UploadIdMarker)) {
			return 0, storagecleanup.Failure("invalid multipart continuation")
		}
		input.KeyMarker, input.UploadIdMarker = page.NextKeyMarker, page.NextUploadIdMarker
	}
}

func (s *S3Store) deletePage(ctx context.Context, bucket, prefix string, objects []s3types.Object) error {
	keys := make([]string, 0, len(objects))
	for _, obj := range objects {
		key := aws.ToString(obj.Key)
		if !strings.HasPrefix(key, prefix) {
			return storagecleanup.Failure("unexpected transfer object")
		}
		keys = append(keys, key)
	}
	if len(keys) > 0 {
		results, err := storagecleanup.DeleteKeys(ctx, s.client, bucket, keys)
		if err != nil {
			if storagecleanup.Denied(err) {
				return storagecleanup.Failure("permission denied")
			}
			return storagecleanup.ErrUnconfirmed
		}
		for _, err := range results {
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func visitUploads(prefix string, uploads []s3types.MultipartUpload, visit func(s3types.MultipartUpload) error) error {
	for _, u := range uploads {
		if !strings.HasPrefix(aws.ToString(u.Key), prefix) || aws.ToString(u.UploadId) == "" {
			return storagecleanup.Failure("unexpected multipart upload")
		}
		if visit != nil {
			if err := visit(u); err != nil {
				return err
			}
		}
	}
	return nil
}
