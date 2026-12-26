package shadowfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Isolate the installation-wide check from files left by other tests. Use
// the migrated table layout and a single session for the temporary tables.
func storageTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	storageSQL(t, pool, `CREATE TEMP TABLE user_files (LIKE public.user_files INCLUDING ALL);
 CREATE TEMP TABLE system_flags (LIKE public.system_flags INCLUDING ALL);
 CREATE TEMP TABLE activities (LIKE public.activities INCLUDING DEFAULTS)`)
	return pool
}

func storageSQL(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func storageSnapshot(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var result string
	if err := pool.QueryRow(t.Context(), `SELECT coalesce(json_agg(f ORDER BY id)::text,'') FROM user_files f`).Scan(&result); err != nil {
		t.Fatal(err)
	}
	return result
}

func storageLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return &buf
}

func storageObjects(t *testing.T, head func(*http.Request, string, string) int) *S3Backend {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("unexpected method %s", r.Method)
		}
		bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		w.WriteHeader(head(r, bucket, key))
	}))
	t.Cleanup(srv.Close)
	return NewS3Backend(srv.URL, "access-test", "secret-test", "files", "auto", true)
}

func storageFiles(t *testing.T, pool *pgxpool.Pool, backend, kind string, n int) string {
	t.Helper()
	user := uuid.NewString()
	storageSQL(t, pool, `INSERT INTO user_files (id,user_id,file_type,file_name,content_type,storage_backend,storage_path,size_bytes,created_at,updated_at)
 SELECT lpad(to_hex(i),32,'0')::uuid,$1::uuid,$2,'private-name.fit','application/octet-stream',$3,
 $1::text || '/private-key-' || i,1,now(), now()-interval '2 hours' FROM generate_series(1,$4::int) i`, user, kind, backend, n)
	return user
}

func TestStorageVerdict(t *testing.T) {
	for _, tc := range []struct{ n, older int }{{0, 0}, {1, 1}, {9, 9}, {10, 5}, {11, 6}, {39, 20}, {40, 20}, {90, 20}} {
		if got := olderSize(tc.n); got != tc.older {
			t.Errorf("n=%d: %d older", tc.n, got)
		}
	}
	for _, tc := range []struct {
		counts sampleCounts
		want   storageVerdict
	}{
		{sampleCounts{}, storageUncertain},
		{sampleCounts{older: 1, olderMissing: 1}, storageMismatch},
		{sampleCounts{older: 4, olderMissing: 2, timedOut: 2}, storageUncertain},
		{sampleCounts{older: 4, olderMissing: 3, denied: 1, newer: 4, newerFound: 4}, storageMismatch},
		{sampleCounts{older: 4, olderMissing: 3, olderFound: 1}, storageIncomplete},
		{sampleCounts{older: 4, olderFound: 4, newer: 4, newerFound: 4}, storageOK},
	} {
		if got := tc.counts.verdict(); got != tc.want {
			t.Errorf("%+v: %v, want %v", tc.counts, got, tc.want)
		}
	}
}

func TestStorageLocal(t *testing.T) {
	p := storageTestPool(t)
	base := t.TempDir()
	store := NewUnifiedShadowFS(p, NewLocalBackend(base), nil, "local", base, nil, nil, 1, 0, "files", "", "")
	check := func(opts StorageCheck, wantOK bool) {
		t.Helper()
		before := storageSnapshot(t, p)
		err := store.CheckStorage(t.Context(), opts)
		if (err == nil) != wantOK {
			t.Fatalf("want success %v, got %v", wantOK, err)
		}
		if storageSnapshot(t, p) != before {
			t.Fatal("registry changed")
		}
	}
	if err := os.WriteFile(filepath.Join(base, "unrelated"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	check(StorageCheck{}, true)
	user := storageFiles(t, p, "local", "activity", 1)
	check(StorageCheck{}, false)
	check(StorageCheck{AllowMismatch: true}, true)
	check(StorageCheck{SkipLocal: true}, true)
	if err := os.Mkdir(filepath.Join(base, user), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, user, "private-key-1"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	check(StorageCheck{}, true)
	store.local = NewLocalBackend(filepath.Join(base, "unmounted"))
	check(StorageCheck{}, false)
}

func TestStorageBuckets(t *testing.T) {
	for _, tc := range []struct {
		name    string
		n       int
		present func(int) bool
		reject  bool
		message string
	}{
		{"new installation", 0, func(int) bool { return false }, false, ""},
		{"existing", 9, func(int) bool { return true }, false, ""},
		{"empty or foreign", 1, func(int) bool { return false }, true, "missing 1 of 1"},
		{"only new", 11, func(i int) bool { return i > 6 }, true, "Do not switch back"},
		{"restored", 60, func(i int) bool { return i <= 20 }, false, "Nightly reconciliation"},
		{"some old missing", 10, func(i int) bool { return i > 4 }, false, "missing 4 of 5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := storageTestPool(t)
			user := storageFiles(t, p, "s3", "future_kind", tc.n)
			var calls atomic.Int32
			head := func(_ *http.Request, bucket, key string) int {
				if key == "" {
					return 200
				}
				calls.Add(1)
				var i int
				if _, err := fmt.Sscanf(key, user+"/private-key-%d", &i); err != nil || bucket != "files" || tc.n > 40 && i > 20 && i <= tc.n-20 {
					t.Errorf("unexpected lookup %s/%s", bucket, key)
				}
				if tc.present(i) {
					return 200
				}
				return 404
			}
			store := NewUnifiedShadowFS(p, nil, storageObjects(t, head), "s3", "", nil, nil, 1, 0, "files", "tracks", "media")
			log := storageLog(t)
			before := storageSnapshot(t, p)
			err := store.CheckStorage(t.Context(), StorageCheck{})
			if (err != nil) != tc.reject {
				t.Fatalf("unexpected verdict %v, log %s", err, log)
			}
			if calls.Load() != int32(min(tc.n, 40)) {
				t.Errorf("%d object requests", calls.Load())
			}
			if storageSnapshot(t, p) != before {
				t.Fatal("registry changed")
			}
			msg := log.String()
			if err != nil {
				msg += err.Error()
			}
			wantLog(t, msg, map[string]bool{user: false, "private-key": false, "private-name": false, "access-test": false, "secret-test": false, tc.message: true})
			if tc.message == "" && msg != "" {
				t.Errorf("unexpected message %s", msg)
			}
			if tc.name == "existing" {
				store.s3 = storageObjects(t, head)
				if err := store.CheckStorage(t.Context(), StorageCheck{}); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestStorageSwappedBuckets(t *testing.T) {
	p := storageTestPool(t)
	user := storageFiles(t, p, "s3", "activity", 2)
	storageSQL(t, p, `UPDATE user_files SET file_type='media' WHERE storage_path LIKE '%-2'`)
	be := storageObjects(t, func(_ *http.Request, bucket, key string) int {
		if key == "" || bucket == "tracks" && key == user+"/private-key-2" || bucket == "media" && key == user+"/private-key-1" {
			return 200
		}
		return 404
	})
	store := NewUnifiedShadowFS(p, nil, be, "s3", "", nil, nil, 1, 0, "files", "tracks", "media")
	before := storageSnapshot(t, p)
	err := store.CheckStorage(t.Context(), StorageCheck{})
	if err == nil || !strings.Contains(err.Error(), "tracks") || !strings.Contains(err.Error(), "media") {
		t.Fatalf("wrong verdict %v", err)
	}
	wantLog(t, err.Error(), map[string]bool{"activities and health": true, "S3_BUCKET_ACTIVITY": true, "media and documents": true, "S3_BUCKET_MEDIA": true})
	if storageSnapshot(t, p) != before {
		t.Fatal("registry changed")
	}
}

func TestStorageRegisteredButNotSearchable(t *testing.T) {
	p := storageTestPool(t)
	storageFiles(t, p, "local", "activity", 6)
	storageSQL(t, p, `UPDATE user_files SET status='archived' WHERE storage_path LIKE '%-1';
 UPDATE user_files SET is_renaming=true WHERE storage_path LIKE '%-2';
 UPDATE user_files SET file_type='thumb' WHERE storage_path LIKE '%-3';
 UPDATE user_files SET file_type='preview' WHERE storage_path LIKE '%-4';
 UPDATE user_files SET storage_path='/'||storage_path WHERE storage_path LIKE '%-5';
 UPDATE user_files SET status='purging' WHERE storage_path LIKE '%-6'`)
	store, _ := testUnifiedStore(t, p)
	log := storageLog(t)
	if err := store.CheckStorage(t.Context(), StorageCheck{}); err != nil || !strings.Contains(log.String(), "no stable searchable") {
		t.Fatalf("%v %s", err, log)
	}
	storageSQL(t, p, "UPDATE user_files SET status='purging'")
	log.Reset()
	if err := store.CheckStorage(t.Context(), StorageCheck{}); err != nil || log.Len() != 0 {
		t.Fatalf("%v %s", err, log)
	}
}

func TestStorageUncertain(t *testing.T) {
	for _, failure := range []string{"permission denied", "timeout", "other errors"} {
		t.Run(failure, func(t *testing.T) {
			p := storageTestPool(t)
			user := storageFiles(t, p, "s3", "activity", 1)
			var calls atomic.Int32
			be := storageObjects(t, func(r *http.Request, _, key string) int {
				if key == "" {
					return 200
				}
				calls.Add(1)
				switch failure {
				case "timeout":
					<-r.Context().Done()
					return 408
				case "permission denied":
					return 403
				default:
					return 503
				}
			})
			store := NewUnifiedShadowFS(p, nil, be, "s3", "", nil, nil, 1, 0, "files", "", "")
			log := storageLog(t)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if err := store.CheckStorage(ctx, StorageCheck{}); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 1 || ctx.Err() != nil {
				t.Fatalf("requests %d, context %v", calls.Load(), ctx.Err())
			}
			wantLog(t, log.String(), map[string]bool{failure + " 1": true, "Could not verify": true, "private-key": false, user: false})
		})
	}
}

func TestStorageSecondary(t *testing.T) {
	p := storageTestPool(t)
	storageFiles(t, p, "local", "activity", 2)
	storageSQL(t, p, "UPDATE user_files SET storage_backend='s3' WHERE storage_path LIKE '%-2'")
	store, base := testUnifiedStore(t, p)
	store.s3BucketDefault = "files"
	store.s3 = storageObjects(t, func(_ *http.Request, _, _ string) int { return 200 })
	store.target.Store("s3")
	storageSQL(t, p, "UPDATE user_files SET storage_path='present' WHERE storage_backend='local'")
	if err := os.WriteFile(filepath.Join(base, "present"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	log := storageLog(t)
	if err := store.CheckStorage(t.Context(), StorageCheck{}); err != nil || log.Len() != 0 {
		t.Fatalf("%v %s", err, log)
	}
	if err := os.Remove(filepath.Join(base, "present")); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckStorage(t.Context(), StorageCheck{}); err != nil || !strings.Contains(log.String(), "missing 1") {
		t.Fatalf("%v %s", err, log)
	}
	store.target.Store("local")
	if err := os.WriteFile(filepath.Join(base, "present"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, be := range []StorageBackend{nil, storageObjects(t, func(_ *http.Request, _, _ string) int { return 403 })} {
		log.Reset()
		store.s3 = be
		if err := store.CheckStorage(t.Context(), StorageCheck{}); err != nil || !strings.Contains(log.String(), "secondary storage") {
			t.Fatalf("%v %s", err, log)
		}
		wantLog(t, log.String(), map[string]bool{"permission denied": be != nil, "S3 not configured": be == nil})
	}
}

func TestStorageRedraw(t *testing.T) {
	for _, change := range []string{"status='archived'", "is_renaming=true", "storage_backend='local'", "storage_path='moved'", "updated_at=now()"} {
		t.Run(change, func(t *testing.T) {
			p := storageTestPool(t)
			storageFiles(t, p, "s3", "activity", 1)
			var calls atomic.Int32
			be := storageObjects(t, func(_ *http.Request, _, key string) int {
				if key == "" {
					return 200
				}
				if calls.Add(1) == 1 {
					if _, err := p.Exec(t.Context(), "UPDATE user_files SET "+change); err != nil {
						t.Error(err)
					}
					return 404
				}
				return 200
			})
			store := NewUnifiedShadowFS(p, nil, be, "s3", "", nil, nil, 1, 0, "files", "", "")
			if err := store.CheckStorage(t.Context(), StorageCheck{}); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(change, "updated_at") || strings.HasPrefix(change, "storage_path") {
				if calls.Load() != 2 {
					t.Fatalf("lookups %d", calls.Load())
				}
			}
		})
	}
}

func TestStorageDiagnostics(t *testing.T) {
	p := storageTestPool(t)
	b := NewS3Backend("https://access:password@example.test:9000/key?signature=secret", "test", "test", "files", "auto", true)
	store := NewUnifiedShadowFS(p, nil, b, "local", "", nil, nil, 1, 0, "files", "", "")
	if got := store.locationName(storageLocation{backend: "s3", bucket: "files"}); got != "S3 bucket \"files\" on example.test:9000" {
		t.Fatal(got)
	}
	p.Close()
	log := storageLog(t)
	if err := store.CheckStorage(t.Context(), StorageCheck{}); err != nil || !strings.Contains(log.String(), "registry unavailable") {
		t.Fatalf("%v %s", err, log)
	}
	store.target.Store("s3")
	store.s3 = storageObjects(t, func(_ *http.Request, _, _ string) int { return 404 })
	if err := store.CheckStorage(t.Context(), StorageCheck{AllowMismatch: true}); !errors.Is(err, ErrBucketUnreachable) {
		t.Fatalf("override bypassed reachability: %v", err)
	}
}

func TestStorageBackendSwitch(t *testing.T) {
	for _, target := range []string{"s3", "local"} {
		t.Run(target, func(t *testing.T) {
			p := storageTestPool(t)
			storageFiles(t, p, otherBackend(target), "activity", 1)
			base := t.TempDir()
			be := storageObjects(t, func(_ *http.Request, _, _ string) int { return 200 })
			store := NewUnifiedShadowFS(p, NewLocalBackend(base), be, target, base, nil, nil, 1, 0, "files", "", "")
			before := storageSnapshot(t, p)
			err := store.CheckStorage(t.Context(), StorageCheck{})
			if err == nil || !strings.Contains(err.Error(), "./scripts/compose.sh run --rm api /api migrate-storage -target="+target) {
				t.Fatalf("expected migration instructions: %v", err)
			}
			command := "./scripts/compose.sh run --rm api /api migrate-storage -target=" + target
			stop, dry, move := strings.Index(err.Error(), "./scripts/compose.sh stop api ml"), strings.Index(err.Error(), command+" --dry-run"), strings.LastIndex(err.Error(), command)
			if stop < 0 || stop >= dry || dry >= move {
				t.Fatalf("invalid command order: %v", err)
			}
			if target == "local" {
				start := strings.Index(err.Error(), "./scripts/compose.sh --profile s3 up -d garage")
				if start <= stop || start >= dry {
					t.Fatalf("wrong source startup order: %v", err)
				}
				wantLog(t, err.Error(), map[string]bool{"S3_ENDPOINT=http://garage:3900": true, "S3_REGION=us-east-1": true, "S3_FORCE_PATH_STYLE=true": true})
			}
			if strings.Contains(err.Error(), "./scripts/compose.sh --profile s3 up -d garage") != (target == "local") {
				t.Fatalf("wrong source startup instructions: %v", err)
			}
			if storageSnapshot(t, p) != before {
				t.Fatal("registry changed")
			}
			if err := store.CheckStorage(t.Context(), StorageCheck{AllowMismatch: true}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestStorageRedrawSharesRequestLimit(t *testing.T) {
	p := storageTestPool(t)
	storageFiles(t, p, "s3", "activity", 60)
	var calls atomic.Int32
	be := storageObjects(t, func(_ *http.Request, _, key string) int {
		if key == "" {
			return 200
		}
		if calls.Add(1) == 1 {
			if _, err := p.Exec(t.Context(), "UPDATE user_files SET updated_at=now()"); err != nil {
				t.Error(err)
			}
		}
		return 404
	})
	store := NewUnifiedShadowFS(p, nil, be, "s3", "", nil, nil, 1, 0, "files", "", "")
	log := storageLog(t)
	if err := store.CheckStorage(t.Context(), StorageCheck{}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 40 || !strings.Contains(log.String(), "skipped 40") {
		t.Fatalf("requests %d, log %s", calls.Load(), log)
	}
}

func TestStorageMissingMediaBucketSetting(t *testing.T) {
	p := storageTestPool(t)
	user := storageFiles(t, p, "s3", "route", 2)
	storageSQL(t, p, "UPDATE user_files SET file_type='media' WHERE storage_path LIKE '%-2'")
	be := storageObjects(t, func(_ *http.Request, bucket, key string) int {
		if key == "" || bucket == "files" && key == user+"/private-key-1" || bucket == "pictures" && key == user+"/private-key-2" {
			return 200
		}
		return 404
	})
	store := NewUnifiedShadowFS(p, nil, be, "s3", "", nil, nil, 1, 0, "files", "", "pictures")
	if err := store.CheckStorage(t.Context(), StorageCheck{}); err != nil {
		t.Fatal(err)
	}
	store.s3BucketMedia = ""
	err := store.CheckStorage(t.Context(), StorageCheck{})
	if err == nil {
		t.Fatal("the old route masked the missing media")
	}
	wantLog(t, err.Error(), map[string]bool{`S3 bucket "files"`: true, "media and documents": true, "S3_BUCKET_MEDIA": true, "S3_BUCKET_ACTIVITY": false, user: false})
}

func TestStorageSharedBucketGroupLimits(t *testing.T) {
	p := storageTestPool(t)
	user := storageFiles(t, p, "s3", "route", 150)
	// Fifty files per group, including two distinct types in each optional bucket.
	storageSQL(t, p, `UPDATE user_files SET file_type =
 (ARRAY['route','activity','media','route','health','document'])[1 + split_part(storage_path, '-', -1)::int % 6]`)
	var calls [3]atomic.Int32
	be := storageObjects(t, func(_ *http.Request, bucket, key string) int {
		if key == "" {
			return 200
		}
		var i int
		if _, err := fmt.Sscanf(key, user+"/private-key-%d", &i); err != nil || bucket != "files" {
			t.Errorf("unexpected lookup %s/%s", bucket, key)
		}
		calls[i%3].Add(1)
		return 200
	})
	store := NewUnifiedShadowFS(p, nil, be, "s3", "", nil, nil, 1, 0, "files", "", "")
	log := storageLog(t)
	if err := store.CheckStorage(t.Context(), StorageCheck{}); err != nil || log.Len() != 0 {
		t.Fatalf("complete shared bucket: %v %s", err, log)
	}
	for i := range calls {
		if n := calls[i].Load(); n != 40 {
			t.Errorf("group %d: %d object requests, want 40", i, n)
		}
	}
}
