package gdprartifacts

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

type pagedClient struct {
	*fakeS3Client
	broken           bool
	keyOnly          bool
	objects, uploads int
}

func (c *pagedClient) ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	c.objects++
	if c.objects == 1 {
		page := &s3.ListObjectsV2Output{Contents: []s3types.Object{{Key: aws.String(*in.Prefix + "first")}}, IsTruncated: aws.Bool(true)}
		if !c.broken {
			page.NextContinuationToken = aws.String("next")
		}
		return page, nil
	}
	if !c.broken && aws.ToString(in.ContinuationToken) != "next" {
		return nil, errors.New("missing token")
	}
	return c.fakeS3Client.ListObjectsV2(ctx, in)
}

func (c *pagedClient) ListMultipartUploads(ctx context.Context, in *s3.ListMultipartUploadsInput, _ ...func(*s3.Options)) (*s3.ListMultipartUploadsOutput, error) {
	c.uploads++
	if c.uploads == 1 {
		page := &s3.ListMultipartUploadsOutput{Uploads: []s3types.MultipartUpload{{Key: aws.String(*in.Prefix + "first"), UploadId: aws.String("one")}}, IsTruncated: aws.Bool(true)}
		if !c.broken {
			page.NextKeyMarker = aws.String(*in.Prefix + "first")
			if !c.keyOnly {
				page.NextUploadIdMarker = aws.String("one")
			}
		}
		return page, nil
	}
	wantID := "one"
	if c.keyOnly {
		wantID = ""
	}
	if !c.broken && (aws.ToString(in.KeyMarker) != *in.Prefix+"first" || aws.ToString(in.UploadIdMarker) != wantID) {
		return nil, errors.New("missing marker")
	}
	return c.fakeS3Client.ListMultipartUploads(ctx, in)
}

func TestTransferKeyOnlyContinuation(t *testing.T) {
	for _, bucket := range []string{"example", "example--zone--x-s3", "example--zone--xa-s3"} {
		c := &pagedClient{fakeS3Client: newFakeS3Client(), keyOnly: true}
		store := newS3StoreForTest(c, S3Config{ExportBucket: bucket, ExportPrefix: "exports"})
		count, err := store.CountIncompleteUploads(t.Context(), ArtifactPrefix{Kind: "export"})
		if bucket == "example" {
			if err == nil || c.uploads != 1 {
				t.Fatal("expected incomplete marker pair to stop pagination")
			}
		} else if err != nil || c.uploads != 2 || count != 1 {
			t.Fatalf("directory bucket: count=%d pages=%d err=%v", count, c.uploads, err)
		}
	}
}

func TestCleanupJobRetriesMultipartAfterDeletingObjects(t *testing.T) {
	c := newFakeS3Client()
	store := newS3StoreForTest(c, S3Config{ExportBucket: "example", ExportPrefix: "exports"})
	spec := localObjectSpec("example.zip")
	p := ArtifactPrefix{Kind: "export", UserID: spec.UserID, JobID: spec.JobID}
	key := "exports/" + p.UserID + "/" + p.JobID + "/archive"
	c.multipart["open"] = &fakeMultipartUpload{bucket: "example", key: key}
	c.objects["example/"+key] = []byte("sample")
	c.failAbort = errors.New("temporary")
	if err := CleanupJob(t.Context(), store, p); err == nil || len(c.objects) != 0 || len(c.multipart) != 1 {
		t.Fatalf("first cleanup: objects=%d uploads=%d err=%v", len(c.objects), len(c.multipart), err)
	}
	c.failAbort = nil
	if err := CleanupJob(t.Context(), store, p); err != nil || len(c.multipart) != 0 {
		t.Fatalf("retry: uploads=%d err=%v", len(c.multipart), err)
	}
}

func TestTransferContinuationRequired(t *testing.T) {
	spec := localObjectSpec("example.zip")
	p := ArtifactPrefix{Kind: spec.Kind, UserID: spec.UserID, JobID: spec.JobID}
	c := &pagedClient{fakeS3Client: newFakeS3Client(), broken: true}
	store := newS3StoreForTest(c, S3Config{ExportBucket: "example", ExportPrefix: "exports"})
	if err := store.DeletePrefix(t.Context(), p); err == nil {
		t.Error("expected object continuation error")
	}
	if err := store.AbortIncompleteUploads(t.Context(), p); err == nil {
		t.Error("expected upload continuation error")
	}
	c.uploads = 0
	if _, err := store.CountIncompleteUploads(t.Context(), p); err == nil {
		t.Error("expected count continuation error")
	}
}

func TestAccountTransferPages(t *testing.T) {
	c := &pagedClient{fakeS3Client: newFakeS3Client()}
	store := newS3StoreForTest(c, S3Config{ExportBucket: "example", ImportBucket: "example", ExportPrefix: "exports", ImportPrefix: "imports"})
	user, other := localObjectSpec("a").UserID, localObjectSpec("b").UserID
	prefix := "exports/" + user + "/"
	for id, key := range map[string]string{"one": prefix + "first", "two": prefix + "second", "other": "exports/" + other + "/second", "import": "imports/" + other + "/first"} {
		c.multipart[id] = &fakeMultipartUpload{bucket: "example", key: key}
		c.fakeS3Client.objects["example/"+key] = []byte("sample")
	}
	if err := store.DeleteAccount(t.Context(), "export", user); err != nil {
		t.Fatal(err)
	}
	if c.uploads != 2 || c.objects != 2 || len(c.multipart) != 2 || len(c.fakeS3Client.objects) != 2 {
		t.Fatal("unexpected page or object count")
	}
	for _, id := range []string{"other", "import"} {
		u := c.multipart[id]
		if u == nil || string(c.fakeS3Client.objects["example/"+u.key]) != "sample" {
			t.Fatal("other account changed")
		}
	}
}

type deniedUpload struct{}

func (deniedUpload) ErrorCode() string { return "AccessDenied" }
func (deniedUpload) Error() string     { return "provider details" }

func TestAccountTransferRetry(t *testing.T) {
	c := newFakeS3Client()
	store := newS3StoreForTest(c, S3Config{ExportBucket: "example", ExportPrefix: "exports"})
	user := localObjectSpec("a").UserID
	key := "exports/" + user + "/archive"
	c.multipart["open"] = &fakeMultipartUpload{bucket: "example", key: key}
	c.objects["example/"+key] = []byte("sample")
	c.failAbort = errors.New("temporary")
	if err := store.DeleteAccount(t.Context(), "export", user); err == nil {
		t.Fatal("expected multipart error")
	}
	if len(c.objects) != 0 {
		t.Fatal("object removal skipped after multipart error")
	}
	c.objects["example/"+key] = []byte("sample")
	c.failAbort = deniedUpload{}
	c.failDeleteKeys = map[string]bool{key: true}
	if err := store.DeleteAccount(t.Context(), "export", user); err == nil {
		t.Fatal("expected object error")
	}
	delete(c.failDeleteKeys, key)
	if err := store.DeleteAccount(t.Context(), "export", user); err != nil || len(c.objects) != 0 || len(c.multipart) != 1 {
		t.Fatalf("permission warning: %v", err)
	}
	c.failAbort = nil
	if err := store.DeleteAccount(t.Context(), "export", user); err != nil || len(c.multipart) != 0 {
		t.Fatalf("retry: %v", err)
	}
}

type deniedListClient struct{ *fakeS3Client }
type forbiddenList struct{}

func (forbiddenList) Error() string       { return "provider details" }
func (forbiddenList) HTTPStatusCode() int { return 403 }
func (c deniedListClient) ListMultipartUploads(context.Context, *s3.ListMultipartUploadsInput, ...func(*s3.Options)) (*s3.ListMultipartUploadsOutput, error) {
	return nil, forbiddenList{}
}

func TestAccountTransferSharedBucket(t *testing.T) {
	c := deniedListClient{newFakeS3Client()}
	user := localObjectSpec("a").UserID
	cfg := S3Config{ExportBucket: "example", LibraryBuckets: []string{"example"}}
	key := "example/" + user + "/sample"
	c.objects[key] = []byte("keep")
	for _, prefix := range []string{"/", "a/..", user + "/nested", "./gear", "a/../.skadia", "activity-photos/" + user, "gear/" + user + "/nested"} {
		cfg.ExportPrefix = prefix
		if err := newS3StoreForTest(c, cfg).DeleteAccount(t.Context(), "export", user); err == nil {
			t.Fatal("expected overlap error")
		}
	}
	if len(c.listMultipartPrefixes) != 0 || len(c.deletePrefixes) != 0 {
		t.Fatal("storage accessed before validation")
	}
	cfg.ExportPrefix = "a//b"
	c.objects["example/a/b/"+user+"/second"] = []byte("sample")
	if err := newS3StoreForTest(c, cfg).DeleteAccount(t.Context(), "export", user); err != nil {
		t.Fatal(err)
	}
	if len(c.objects) != 1 || string(c.objects[key]) != "keep" {
		t.Fatal("unexpected object after cleanup")
	}
}

type abortStatus int

func (e abortStatus) HTTPStatusCode() int { return int(e) }
func (e abortStatus) Error() string       { return "example provider detail" }

func TestCleanupJobAbortReasons(t *testing.T) {
	spec := localObjectSpec("example.zip")
	p := ArtifactPrefix{Kind: spec.Kind, UserID: spec.UserID, JobID: spec.JobID}
	c := newFakeS3Client()
	store := newS3StoreForTest(c, S3Config{ExportBucket: "example", ExportPrefix: "exports"})
	key := "exports/" + p.UserID + "/" + p.JobID + "/archive"
	c.multipart["open"] = &fakeMultipartUpload{bucket: "example", key: key}
	for _, code := range []abortStatus{401, 403, 500} {
		c.failAbort = code
		c.objects["example/"+key] = []byte("sample")
		err := CleanupJob(t.Context(), store, p)
		if code == 500 {
			if err == nil || err.Error() != "multipart cleanup failed" || len(c.objects) != 0 {
				t.Fatalf("temporary failure: %v", err)
			}
		} else if err != nil || len(c.objects) != 0 || len(c.multipart) != 1 {
			t.Fatalf("denied %d: %v", code, err)
		}
	}
}

func TestCleanupJobPreviousBucketOrPrefix(t *testing.T) {
	for _, kind := range []string{"import", "export"} {
		t.Run(kind, func(t *testing.T) {
			c := newFakeS3Client()
			spec := localObjectSpec("example.zip")
			p := ArtifactPrefix{Kind: kind, UserID: spec.UserID, JobID: spec.JobID}
			cfg := S3Config{ImportBucket: "current", ImportPrefix: "imports", ExportBucket: "current", ExportPrefix: "exports"}
			store := newS3StoreForTest(c, cfg)
			key := kind + "s/" + p.UserID + "/" + p.JobID + "/" + spec.Name
			ref := ObjectRef{Backend: "s3", Bucket: "current", Key: key, Role: spec.Role, Name: spec.Name, ContentType: spec.ContentType, SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Kind: kind, UserID: p.UserID, JobID: p.JobID}
			c.objects["current/"+key] = []byte("example")
			prev := ref
			prev.Bucket = "old"
			if err := CleanupJob(t.Context(), store, p, ref, prev); !errors.Is(err, ErrPreviousStore) {
				t.Fatalf("old bucket: %v", err)
			}
			prev = ref
			prev.Key = "old/" + prev.Key
			if err := CleanupJob(t.Context(), store, p, prev); !errors.Is(err, ErrPreviousStore) {
				t.Fatalf("old prefix: %v", err)
			}
			prev.UserID = localObjectSpec("other.zip").UserID
			if err := CleanupJob(t.Context(), store, p, prev); err == nil || errors.Is(err, ErrPreviousStore) {
				t.Fatalf("wrong account: %v", err)
			}
			if len(c.objects) != 1 {
				t.Fatal("object removed before scope confirmation")
			}
			if err := CleanupJob(t.Context(), store, p, ref); err != nil || len(c.objects) != 0 {
				t.Fatalf("matching store: %v", err)
			}
		})
	}
}
