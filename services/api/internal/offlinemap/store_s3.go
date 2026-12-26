package offlinemap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const (
	// s3HeadBlockBytes is the first block of an object, read when it is
	// opened. It holds the archive header and, for archives written with
	// the usual layout, the root directory and the metadata, so opening an
	// archive usually costs one request.
	s3HeadBlockBytes = 16 << 10
	// s3DefaultPartBytes is the part size of multipart uploads; files up to
	// this size are uploaded with one PutObject.
	s3DefaultPartBytes = 64 << 20
	s3MinPartBytes     = 5 << 20
	s3ProbePrefix      = ".probe/"
	s3AbortTimeout     = 30 * time.Second
)

// StoragePrefixes are the top-level names used in a shared bucket.
func StoragePrefixes() []string { return []string{OverviewID, cellsDir, s3ProbePrefix} }

// S3Config configures the bucket store.
type S3Config struct {
	Endpoint       string
	AccessKey      string
	SecretKey      string
	Region         string // empty means us-east-1
	ForcePathStyle bool
	Bucket         string
	PartBytes      int64 // multipart part size; 0 means 64 MiB
}

// s3API is the part of the S3 client the bucket store uses.
type s3API interface {
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	HeadObject(context.Context, *s3.HeadObjectInput, ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
	PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	DeleteObject(context.Context, *s3.DeleteObjectInput, ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
	ListObjectsV2(context.Context, *s3.ListObjectsV2Input, ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
	CreateMultipartUpload(context.Context, *s3.CreateMultipartUploadInput, ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error)
	UploadPart(context.Context, *s3.UploadPartInput, ...func(*s3.Options)) (*s3.UploadPartOutput, error)
	CompleteMultipartUpload(context.Context, *s3.CompleteMultipartUploadInput, ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error)
	AbortMultipartUpload(context.Context, *s3.AbortMultipartUploadInput, ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error)
}

// S3Store keeps published archives in a dedicated bucket. Object names are
// canonical keys. Reads are single ranged GetObject calls.
type S3Store struct {
	client    s3API
	bucket    string
	partBytes int64
}

// NewS3Store returns the bucket store for cfg.
func NewS3Store(cfg S3Config) (*S3Store, error) {
	if strings.TrimSpace(cfg.Endpoint) == "" {
		return nil, errors.New("offlinemap: s3 store needs an endpoint")
	}
	if strings.TrimSpace(cfg.AccessKey) == "" || strings.TrimSpace(cfg.SecretKey) == "" {
		return nil, errors.New("offlinemap: s3 store needs an access key and a secret key")
	}
	region := cfg.Region
	if region == "" {
		region = "us-east-1"
	}
	client := s3.New(s3.Options{
		BaseEndpoint: aws.String(cfg.Endpoint),
		Region:       region,
		Credentials:  credentials.NewStaticCredentialsProvider(cfg.AccessKey, cfg.SecretKey, ""),
		UsePathStyle: cfg.ForcePathStyle,
	})
	return newS3StoreWithClient(client, cfg)
}

func newS3StoreWithClient(client s3API, cfg S3Config) (*S3Store, error) {
	if strings.TrimSpace(cfg.Bucket) == "" {
		return nil, errors.New("offlinemap: s3 store needs a bucket")
	}
	part := cfg.PartBytes
	if part <= 0 {
		part = s3DefaultPartBytes
	} else if part < s3MinPartBytes {
		part = s3MinPartBytes
	}
	return &S3Store{client: client, bucket: cfg.Bucket, partBytes: part}, nil
}

// Bucket returns the bucket name.
func (s *S3Store) Bucket() string { return s.bucket }

func (s *S3Store) Kind() string { return StoreKindS3 }

// Open reads the first block of the object, which also yields its size, and
// keeps that block for later reads inside it.
func (s *S3Store) Open(ctx context.Context, key string) (Object, error) {
	k, err := ParseKey(key)
	if err != nil {
		return nil, err
	}
	name := k.String()
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(name),
		Range:  aws.String("bytes=0-" + strconv.Itoa(s3HeadBlockBytes-1)),
	})
	if err != nil {
		if isS3NotFound(err) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, name)
		}
		return nil, fmt.Errorf("offlinemap: open %s: %w", name, err)
	}
	defer out.Body.Close()
	size, err := objectSizeFromGet(out)
	if err != nil {
		return nil, fmt.Errorf("offlinemap: open %s: %w", name, err)
	}
	want := min(int64(s3HeadBlockBytes), size)
	head := make([]byte, want)
	if _, err := io.ReadFull(out.Body, head); err != nil {
		return nil, fmt.Errorf("offlinemap: open %s: read first block: %w", name, err)
	}
	return &s3Object{client: s.client, bucket: s.bucket, key: name, size: size, head: head}, nil
}

// objectSizeFromGet returns the full object size of a ranged GetObject
// answer: the total of Content-Range for a partial answer, the content
// length when the server ignored the range.
func objectSizeFromGet(out *s3.GetObjectOutput) (int64, error) {
	cr := aws.ToString(out.ContentRange)
	if cr == "" {
		if out.ContentLength == nil || *out.ContentLength < 0 {
			return 0, errors.New("object size unknown")
		}
		return *out.ContentLength, nil
	}
	_, total, ok := strings.Cut(cr, "/")
	if !ok || total == "*" {
		return 0, fmt.Errorf("unexpected content range %q", cr)
	}
	n, err := strconv.ParseInt(total, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("unexpected content range %q", cr)
	}
	return n, nil
}

// Put uploads the file at path under key: one PutObject up to the part size,
// a multipart upload above it. Either becomes visible only when complete.
func (s *S3Store) Put(ctx context.Context, key, path string) error {
	k, err := ParseKey(key)
	if err != nil {
		return err
	}
	name := k.String()
	if _, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(name)}); err == nil {
		return fmt.Errorf("%w: %s", ErrKeyExists, name)
	} else if !isS3NotFound(err) {
		return fmt.Errorf("offlinemap: publish %s: check key: %w", name, err)
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("offlinemap: publish %s: %w", name, err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return fmt.Errorf("offlinemap: publish %s: %w", name, err)
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("offlinemap: publish %s: source is not a regular file", name)
	}
	size := st.Size()
	if size <= s.partBytes {
		_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
			Bucket:        aws.String(s.bucket),
			Key:           aws.String(name),
			Body:          io.NewSectionReader(f, 0, size),
			ContentLength: aws.Int64(size),
			ContentType:   aws.String("application/vnd.pmtiles"),
		})
		if err != nil {
			return fmt.Errorf("offlinemap: publish %s: %w", name, err)
		}
		return nil
	}
	return s.putMultipart(ctx, name, f, size)
}

func (s *S3Store) putMultipart(ctx context.Context, name string, f *os.File, size int64) error {
	created, err := s.client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket:      aws.String(s.bucket),
		Key:         aws.String(name),
		ContentType: aws.String("application/vnd.pmtiles"),
	})
	if err != nil {
		return fmt.Errorf("offlinemap: publish %s: start upload: %w", name, err)
	}
	uploadID := created.UploadId
	abort := func(cause error) error {
		// The upload is abandoned whatever the caller's context says.
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s3AbortTimeout)
		defer cancel()
		if _, err := s.client.AbortMultipartUpload(actx, &s3.AbortMultipartUploadInput{
			Bucket: aws.String(s.bucket), Key: aws.String(name), UploadId: uploadID,
		}); err != nil {
			return fmt.Errorf("offlinemap: publish %s: %w (abort failed: %v)", name, cause, err)
		}
		return fmt.Errorf("offlinemap: publish %s: %w", name, cause)
	}
	var parts []s3types.CompletedPart
	for off, num := int64(0), int32(1); off < size; off, num = off+s.partBytes, num+1 {
		n := min(s.partBytes, size-off)
		out, err := s.client.UploadPart(ctx, &s3.UploadPartInput{
			Bucket:        aws.String(s.bucket),
			Key:           aws.String(name),
			UploadId:      uploadID,
			PartNumber:    aws.Int32(num),
			Body:          io.NewSectionReader(f, off, n),
			ContentLength: aws.Int64(n),
		})
		if err != nil {
			return abort(fmt.Errorf("upload part %d: %w", num, err))
		}
		parts = append(parts, s3types.CompletedPart{ETag: out.ETag, PartNumber: aws.Int32(num)})
	}
	if _, err := s.client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:          aws.String(s.bucket),
		Key:             aws.String(name),
		UploadId:        uploadID,
		MultipartUpload: &s3types.CompletedMultipartUpload{Parts: parts},
	}); err != nil {
		return abort(fmt.Errorf("complete upload: %w", err))
	}
	return nil
}

func (s *S3Store) Delete(ctx context.Context, key string) error {
	k, err := ParseKey(key)
	if err != nil {
		return err
	}
	if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(k.String())}); err != nil && !isS3NotFound(err) {
		return fmt.Errorf("offlinemap: delete %s: %w", k, err)
	}
	return nil
}

func (s *S3Store) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	var out []ObjectInfo
	var token *string
	for {
		in := &s3.ListObjectsV2Input{Bucket: aws.String(s.bucket), ContinuationToken: token}
		if prefix != "" {
			in.Prefix = aws.String(prefix)
		}
		page, err := s.client.ListObjectsV2(ctx, in)
		if err != nil {
			return nil, fmt.Errorf("offlinemap: list bucket: %w", err)
		}
		for _, o := range page.Contents {
			k, err := ParseKey(aws.ToString(o.Key))
			if err != nil {
				continue
			}
			info := ObjectInfo{Key: k.String(), Size: aws.ToInt64(o.Size)}
			if o.LastModified != nil {
				info.ModTime = *o.LastModified
			}
			out = append(out, info)
		}
		if !aws.ToBool(page.IsTruncated) || page.NextContinuationToken == nil {
			return out, nil
		}
		token = page.NextContinuationToken
	}
}

// Probe writes and removes a small object below a prefix no key uses.
func (s *S3Store) Probe(ctx context.Context) error {
	name := s3ProbePrefix + randomHex(8)
	if _, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(name),
		Body:          bytes.NewReader([]byte("probe\n")),
		ContentLength: aws.Int64(6),
	}); err != nil {
		return fmt.Errorf("offlinemap: probe bucket %q: write: %w", s.bucket, err)
	}
	if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(name)}); err != nil {
		return fmt.Errorf("offlinemap: probe bucket %q: remove: %w", s.bucket, err)
	}
	return nil
}

// s3Object reads an object with one ranged GetObject per read outside the
// first block, which Open fetched.
type s3Object struct {
	client s3API
	bucket string
	key    string
	size   int64
	head   []byte
}

func (o *s3Object) Size() int64 { return o.size }

// CachedBytes returns the size of the first block kept for reads inside it.
func (o *s3Object) CachedBytes() int64 { return int64(len(o.head)) }

func (o *s3Object) Close() error { return nil }

func (o *s3Object) ReadAt(p []byte, off int64) (int, error) {
	return o.ReadAtContext(context.Background(), p, off)
}

func (o *s3Object) ReadAtContext(ctx context.Context, p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("offlinemap: negative offset")
	}
	if off >= o.size {
		return 0, io.EOF
	}
	want := p
	if rest := o.size - off; int64(len(want)) > rest {
		want = want[:rest]
	}
	if len(want) == 0 {
		return 0, nil
	}
	end := off + int64(len(want))
	if end <= int64(len(o.head)) {
		n := copy(want, o.head[off:end])
		return o.eof(n, len(p))
	}
	out, err := o.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(o.bucket),
		Key:    aws.String(o.key),
		Range:  aws.String("bytes=" + strconv.FormatInt(off, 10) + "-" + strconv.FormatInt(end-1, 10)),
	})
	if err != nil {
		if isS3NotFound(err) {
			return 0, fmt.Errorf("%w: %s", ErrNotFound, o.key)
		}
		return 0, fmt.Errorf("offlinemap: read %s: %w", o.key, err)
	}
	defer out.Body.Close()
	if out.ContentRange == nil && off > 0 {
		// The server ignored the range; never read a whole archive.
		return 0, fmt.Errorf("offlinemap: read %s: range not honoured", o.key)
	}
	n, err := io.ReadFull(out.Body, want)
	if err != nil {
		return n, fmt.Errorf("offlinemap: read %s: %w", o.key, err)
	}
	return o.eof(n, len(p))
}

func (o *s3Object) eof(n, asked int) (int, error) {
	if n < asked {
		return n, io.EOF
	}
	return n, nil
}

func isS3NotFound(err error) bool {
	if _, ok := errors.AsType[*s3types.NoSuchKey](err); ok {
		return true
	}
	if _, ok := errors.AsType[*s3types.NotFound](err); ok {
		return true
	}
	var apiErr interface{ ErrorCode() string }
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "NoSuchKey", "NotFound":
			return true
		}
	}
	return false
}

var _ Store = (*S3Store)(nil)
