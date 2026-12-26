package shadowfs

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// Simulate a filesystem call that does not observe cancellation.
type storageStat struct {
	StorageBackend
	stat func(context.Context) bool
}

func (b storageStat) Exists(ctx context.Context, _ string, _ *BackendOpts) (bool, error) {
	return b.stat(ctx), nil
}

func TestStorageBlockedStat(t *testing.T) {
	p := storageTestPool(t)
	storageFiles(t, p, "local", "activity", 1)
	store, _ := testUnifiedStore(t, p)
	var started atomic.Bool
	release := make(chan struct{})
	store.local = storageStat{stat: func(context.Context) bool {
		started.Store(true)
		<-release
		return false
	}}
	log := storageLog(t)
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	// Release even a broken implementation that waits on the blocked stat.
	stop := context.AfterFunc(ctx, func() { close(release) })
	err := store.CheckStorage(ctx, StorageCheck{})
	if stop() {
		close(release)
	}
	if !started.Load() || ctx.Err() != nil || err != nil {
		t.Fatalf("started=%t, context=%v, result=%v", started.Load(), ctx.Err(), err)
	}
	wantLog(t, log.String(), map[string]bool{"timeout 1": true, "Could not verify": true, "missing 1": false})
}

func TestStorageWriteTargetFirst(t *testing.T) {
	p := storageTestPool(t)
	storageFiles(t, p, "s3", "activity", 2)
	storageSQL(t, p, "UPDATE user_files SET storage_backend='local' WHERE storage_path LIKE '%-2'")
	var targetChecked, secondaryChecked atomic.Bool
	be := storageObjects(t, func(_ *http.Request, _, key string) int {
		if key != "" {
			targetChecked.Store(true)
		}
		return 200
	})
	ctx, cancel := context.WithTimeout(t.Context(), 750*time.Millisecond)
	defer cancel()
	release := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { close(release) })
	local := storageStat{stat: func(context.Context) bool {
		secondaryChecked.Store(true)
		if !targetChecked.Load() {
			t.Error("secondary probed before write target")
		}
		<-release
		return false
	}}
	store := NewUnifiedShadowFS(p, local, be, "s3", t.TempDir(), nil, nil, 1, 0, "files", "", "")
	log := storageLog(t)
	err := store.CheckStorage(ctx, StorageCheck{})
	if stop() {
		close(release)
	}
	if !targetChecked.Load() || !secondaryChecked.Load() || ctx.Err() != nil || err != nil {
		t.Fatalf("target=%t secondary=%t context=%v result=%v", targetChecked.Load(), secondaryChecked.Load(), ctx.Err(), err)
	}
	wantLog(t, log.String(), map[string]bool{"library folder": true, "timeout 1": true})
}

func TestStorageDeadline(t *testing.T) {
	p := storageTestPool(t)
	storageFiles(t, p, "local", "activity", 1)
	store, _ := testUnifiedStore(t, p)
	deadlines := make(chan time.Time, 1)
	store.local = storageStat{stat: func(ctx context.Context) bool {
		deadline, _ := ctx.Deadline()
		deadlines <- deadline
		return true
	}}
	start := time.Now()
	if err := store.CheckStorage(t.Context(), StorageCheck{}); err != nil {
		t.Fatal(err)
	}
	select {
	case deadline := <-deadlines:
		if deadline.IsZero() || deadline.After(start.Add(10*time.Second)) {
			t.Fatalf("object lookup deadline %v, want at most 10s", deadline.Sub(start))
		}
	default:
		t.Fatal("no object lookup")
	}
}

func TestStorageConfirmsUnmigratedInventory(t *testing.T) {
	p := storageTestPool(t)
	// Simulate the only file moving to the target between the two reads.
	storageSQL(t, p, `ALTER TABLE user_files RENAME TO registered;
 CREATE TEMP SEQUENCE inventory_reads;
 CREATE TEMP VIEW user_files AS
 SELECT id, user_id, storage_path, file_type, updated_at, created_at, status, is_renaming,
 CASE WHEN nextval('inventory_reads') = 1 THEN 's3' ELSE 'local' END AS storage_backend
 FROM registered;
 INSERT INTO registered (user_id,file_type,file_name,content_type,storage_backend,storage_path,size_bytes)
 VALUES(gen_random_uuid(),'activity','test','application/octet-stream','s3','file',1)`)
	store, _ := testUnifiedStore(t, p)
	var checked atomic.Bool
	store.local = storageStat{stat: func(context.Context) bool { checked.Store(true); return true }}
	if err := store.CheckStorage(t.Context(), StorageCheck{}); err != nil || !checked.Load() {
		t.Fatalf("updated inventory ignored, checked=%t err=%v", checked.Load(), err)
	}
}

func TestStorageIgnoresPingCache(t *testing.T) {
	p := storageTestPool(t)
	var calls atomic.Int32
	be := storageObjects(t, func(_ *http.Request, _, _ string) int {
		if calls.Add(1) == 1 {
			return 200
		}
		return 404
	})
	store := NewUnifiedShadowFS(p, nil, be, "s3", "", nil, nil, 1, 0, "files", "", "")
	for range 2 {
		if err := store.PingS3(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("readiness cache was not populated")
	}
	err := store.CheckStorage(t.Context(), StorageCheck{AllowMismatch: true})
	if !errors.Is(err, ErrBucketUnreachable) || !strings.Contains(err.Error(), "bucket not found (HTTP 404)") || calls.Load() != 2 {
		t.Fatalf("requests=%d, error=%v", calls.Load(), err)
	}
}

type failedBucketClient struct{ cause error }

func (c failedBucketClient) Do(*http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("private-key: %w", c.cause)
}

func TestStorageBucketCauses(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&net.DNSError{Err: "private-name", Name: "private-host"}, "host name could not be resolved"},
		{syscall.ECONNREFUSED, "connection refused"},
		{&tls.CertificateVerificationError{Err: errors.New("private-certificate")}, "TLS failure"},
		{tls.RecordHeaderError{Msg: "private"}, "TLS failure"},
		{context.DeadlineExceeded, "timeout"},
		{&net.DNSError{IsTimeout: true}, "timeout"},
		{errors.New("private"), "storage request failed"},
	} {
		// Include the client's transport wrappers, even when no HTTP response arrived.
		be := NewS3Backend("https://storage.invalid", "access-test", "secret-test", "files", "auto", true)
		opts := be.client.Options()
		opts.HTTPClient = failedBucketClient{tc.err}
		opts.Retryer = aws.NopRetryer{}
		be.client = s3.New(opts)
		got := bucketFailure(be.PingBucket(t.Context(), "files"))
		if got != tc.want {
			t.Errorf("%T: got %q, want %q", tc.err, got, tc.want)
		}
	}
	for status, want := range map[int]string{401: "permission denied", 403: "permission denied", 404: "bucket not found (HTTP 404)", 409: "HTTP 409"} {
		be := storageObjects(t, func(_ *http.Request, _, _ string) int { return status })
		store := NewUnifiedShadowFS(nil, nil, be, "s3", "", nil, nil, 1, 0, "files", "", "")
		err := store.CheckStorage(t.Context(), StorageCheck{})
		if !errors.Is(err, ErrBucketUnreachable) {
			t.Fatalf("status %d: %v", status, err)
		}
		wantLog(t, err.Error(), map[string]bool{want: true, "access-test": false, "secret-test": false, "HeadBucket": false})
	}
}

func TestStorageMismatchAdvice(t *testing.T) {
	counts := sampleCounts{older: 5, olderMissing: 5, newer: 5, newerFound: 5}
	for _, backend := range []string{"s3", "local"} {
		err := counts.report("location", backend, true, StorageCheck{})
		if err == nil {
			t.Fatal("expected mismatch")
		}
		wantLog(t, err.Error(), map[string]bool{"library mount": backend == "local", "bucket settings": backend == "s3", "Do not switch back": true, "combine both": true, "moved or deleted": true, "restore them": true, "SKADIA_ALLOW_STORAGE_MISMATCH=true": true, " 0": false})
	}
	for _, allow := range []bool{false, true} {
		log := storageLog(t)
		counts := sampleCounts{older: 2, olderMissing: 1, olderFound: 1}
		if err := counts.report("location", "local", true, StorageCheck{AllowMismatch: allow}); err != nil {
			t.Fatal(err)
		}
		wantLog(t, log.String(), map[string]bool{"Nightly reconciliation": !allow, "missing 1 of 2": true, "timeout": false})
	}
}
