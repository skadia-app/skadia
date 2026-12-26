package shadowfs

import (
	"encoding/xml"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

var expectedLibraryRoots = []string{"_cache", "_temp", "activity-photos", "gear", "route-photos", "marker-images", "tag-covers", "edits", "gear-component", "import-queue", "media-temp"}

func putLibraryFile(t *testing.T, base, path string) {
	t.Helper()
	full := filepath.Join(base, path)
	if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
}

func checkLibraryFile(t *testing.T, base, path string, present bool) {
	t.Helper()
	full := filepath.Join(base, path)
	if !present {
		if _, err := os.Lstat(full); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%q remains: %v", path, err)
		}
		return
	}
	if b, err := os.ReadFile(full); err != nil || string(b) != "sample" {
		t.Errorf("read %q: %v, %q", path, err, b)
	}
}

func TestPurgeLibraryOwnership(t *testing.T) {
	pool := testdb.Open(t)
	u, base := testUnifiedStore(t, pool)
	a, b := createShadowFSTestUser(t, pool), createShadowFSTestUser(t, pool)
	name := "Café-" + b
	storageSQL(t, pool, `UPDATE users SET library_dir_name=$1 WHERE id=$2`, name, b)
	register := func(owner, path, status string) {
		storageSQL(t, pool, `INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes,status)
 VALUES($1,'local',$2,'activity','track.fit','application/octet-stream',6,$3)`, owner, path, status)
	}
	register(a, filepath.Join(base, name, "keep.fit"), "archived")
	register(a, filepath.Join(base, b, "saved.fit"), "purging")
	register(a, "CAFE\u0301-"+b+"/ALIAS.fit", "active")
	register(a, name+"/mine.fit.meta", "active")
	register(b, name+"/mine.fit", "active")
	register(b, "previous/trips/ride.fit", "archived")
	kept := []string{name + "/keep.fit", name + "/keep.fit.meta", name + "/keep.fit.meta.json", b + "/saved.fit", b + "/saved.fit.meta", name + "/alias.fit", name + "/mine.fit.meta", "elsewhere/file"}
	removed := []string{b + "/activity-sample.meta", name + "/mine.fit", name + "/mine.fit.meta.json", name + "/extra", "previous/trips/ride.fit", "previous/trips/ride.fit.meta"}
	for _, root := range expectedLibraryRoots {
		kept = append(kept, root+"/"+a+"/file")
		removed = append(removed, root+"/"+b+"/file")
	}
	for _, paths := range [][]string{kept, removed} {
		for _, path := range paths {
			putLibraryFile(t, base, path)
		}
	}
	// Model two spellings resolving to the same file on this host.
	alias := filepath.Join(base, "CAFE\u0301-"+b, "ALIAS.fit")
	if err := os.MkdirAll(filepath.Dir(alias), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(alias); errors.Is(err, fs.ErrNotExist) {
		if err := os.Link(filepath.Join(base, name, "alias.fit"), alias); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(base, "elsewhere"), filepath.Join(base, name, "link")); err != nil {
		t.Fatal(err)
	}
	if err := u.DeleteAllForUser(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	for _, path := range kept {
		checkLibraryFile(t, base, path, true)
	}
	for _, path := range append(removed, "previous", name+"/link") {
		checkLibraryFile(t, base, path, false)
	}
	var fileID string
	if err := pool.QueryRow(t.Context(), `SELECT id FROM user_files WHERE user_id=$1 AND status='archived'`, a).Scan(&fileID); err != nil {
		t.Fatal(err)
	}
	resolved, err := u.Resolve(t.Context(), a, fileID)
	if err != nil || resolved.Path != filepath.Join(base, name, "keep.fit") {
		t.Fatalf("resolution: %v %v", resolved, err)
	}
	rc, err := u.Get(t.Context(), a, fileID)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if b, err := io.ReadAll(rc); err != nil || string(b) != "sample" {
		t.Fatalf("file: %s %v", b, err)
	}
	if b, err := u.GetCompanion(t.Context(), a, fileID, ".meta.json"); err != nil || string(b) != "sample" {
		t.Fatalf("companion: %s %v", b, err)
	}
	var count int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM user_files WHERE user_id=$1`, a).Scan(&count); err != nil || count != 4 {
		t.Fatalf("remaining registrations %d: %v", count, err)
	}
}

func TestPurgeLibraryRoots(t *testing.T) {
	pool := testdb.Open(t)
	user := createShadowFSTestUser(t, pool)
	for _, name := range []string{"gear", "GEAR", "nested/dir", ".", "..", ""} {
		u, base := testUnifiedStore(t, pool)
		storageSQL(t, pool, `UPDATE users SET library_dir_name=$1 WHERE id=$2`, name, user)
		for _, path := range []string{"gear/other/file", "GEAR/other/file", "nested/dir/file", "unrelated", user + "/extra"} {
			putLibraryFile(t, base, path)
		}
		if err := u.DeleteAllForUser(t.Context(), user); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"gear/other/file", "GEAR/other/file", "nested/dir/file", "unrelated"} {
			checkLibraryFile(t, base, path, true)
		}
		checkLibraryFile(t, base, user, false)
	}
}

// purgeObjects serves a small library with independently configurable
// object and bucket responses.
type purgeObjects struct {
	objects      sync.Map
	afterDelete  func(string) bool
	tearResponse func() bool
	requests     atomic.Int64
	batches      atomic.Int64
	intercept    func(method, key string) int
}

func (s *purgeObjects) backend(t *testing.T) *S3Backend {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		key := strings.TrimPrefix(r.URL.Path, "/")
		bucket, path, _ := strings.Cut(key, "/")
		if s.intercept != nil {
			if status := s.intercept(r.Method, key); status != 0 {
				w.WriteHeader(status)
				return
			}
		}
		switch r.Method {
		case http.MethodHead:
			if _, ok := s.objects.Load(key); path != "" && !ok {
				w.WriteHeader(404)
			}
		case http.MethodGet:
			if path != "" {
				v, ok := s.objects.Load(key)
				if !ok {
					w.WriteHeader(404)
					_, _ = w.Write([]byte("<Error><Code>NoSuchKey</Code></Error>"))
					return
				}
				if data, ok := v.([]byte); ok {
					_, _ = w.Write(data)
				}
				return
			}
			prefix := bucket + "/" + r.URL.Query().Get("prefix")
			type object struct{ Key string }
			page := struct {
				XMLName  xml.Name `xml:"ListBucketResult"`
				Contents []object
			}{}
			s.objects.Range(func(k, _ any) bool {
				if strings.HasPrefix(k.(string), prefix) {
					page.Contents = append(page.Contents, object{strings.TrimPrefix(k.(string), bucket+"/")})
				}
				return true
			})
			w.Header().Set("Content-Type", "application/xml")
			if err := xml.NewEncoder(w).Encode(page); err != nil {
				t.Error(err)
			}
		case http.MethodPost:
			s.batches.Add(1)
			var req struct{ Object []struct{ Key string } }
			if err := xml.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
				return
			}
			type entry struct{ Key, Code string }
			out := struct {
				XMLName        xml.Name `xml:"DeleteResult"`
				Deleted, Error []entry
			}{}
			for _, obj := range req.Object {
				k := bucket + "/" + obj.Key
				if s.intercept != nil && s.intercept("DELETE", k) != 0 {
					out.Error = append(out.Error, entry{obj.Key, "AccessDenied"})
					continue
				}
				if _, ok := s.objects.LoadAndDelete(k); ok && s.afterDelete != nil && s.afterDelete(k) {
					w.WriteHeader(400)
					return
				}
				out.Deleted = append(out.Deleted, entry{Key: obj.Key})
			}
			if s.tearResponse != nil && s.tearResponse() {
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				_ = conn.Close()
				return
			}
			w.Header().Set("Content-Type", "application/xml")
			if err := xml.NewEncoder(w).Encode(out); err != nil {
				t.Error(err)
			}
		case http.MethodPut:
			data, err := io.ReadAll(io.LimitReader(r.Body, 1024))
			if err != nil {
				t.Error(err)
			}
			if r.Header.Get("If-None-Match") != "" {
				w.WriteHeader(501)
				return
			}
			s.objects.Store(key, data)
		case http.MethodDelete:
			s.objects.Delete(key)
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected method %s", r.Method)
			w.WriteHeader(405)
		}
	}))
	t.Cleanup(srv.Close)
	return NewS3Backend(srv.URL, "sample", "sample", "files", "auto", true)
}

func TestPurgeLibraryBuckets(t *testing.T) {
	pool := storageTestPool(t)
	storageSQL(t, pool, `CREATE TEMP TABLE users(id uuid PRIMARY KEY, library_dir_name text, purge_started_at timestamptz)`)
	a, b := uuid.NewString(), uuid.NewString()
	storageSQL(t, pool, `INSERT INTO users VALUES ($1,NULL),($2,'ridge')`, a, b)
	purgeForeignKeys(t, pool)
	s := &purgeObjects{}
	u := NewUnifiedShadowFS(pool, nil, s.backend(t), "s3", "", nil, nil, 1, 0, "files", "tracks", "media")
	var keep, remove []string
	for _, bucket := range []string{"files", "tracks", "media"} {
		for _, root := range expectedLibraryRoots {
			keep = append(keep, bucket+"/"+root+"/"+a+"/file")
			remove = append(remove, bucket+"/"+root+"/"+b+"/file")
		}
		remove = append(remove, bucket+"/ridge/extra", bucket+"/"+b+"/extra")
	}
	for _, path := range []string{"ridge/ride.fit", b + "/ride.fit", "ridge/object/"} {
		registerS3File(t, pool, a, path)
		keep = append(keep, "tracks/"+path, "tracks/"+path+".meta", "tracks/"+path+".meta.json")
		remove = append(remove, "media/"+path)
	}
	registerS3File(t, pool, b, "earlier/ride.fit")
	remove = append(remove, "tracks/earlier/ride.fit", "tracks/earlier/ride.fit.meta")
	for _, keys := range [][]string{keep, remove} {
		for _, key := range keys {
			s.objects.Store(key, true)
		}
	}
	if err := u.DeleteAllForUser(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	for _, key := range keep {
		if _, ok := s.objects.Load(key); !ok {
			t.Errorf("%s missing", key)
		}
	}
	for _, key := range remove {
		if _, ok := s.objects.Load(key); ok {
			t.Errorf("%s remains", key)
		}
	}
}

func TestPurgeDistinctFiles(t *testing.T) {
	for _, backend := range []string{"local", "s3"} {
		t.Run(backend, func(t *testing.T) {
			pool := storageTestPool(t)
			a, b := uuid.NewString(), uuid.NewString()
			storageSQL(t, pool, `CREATE TEMP TABLE users(id uuid PRIMARY KEY, library_dir_name text, purge_started_at timestamptz)`)
			storageSQL(t, pool, "INSERT INTO users VALUES($1,NULL),($2,NULL)", a, b)
			purgeForeignKeys(t, pool)
			objects := &purgeObjects{}
			u, base := testUnifiedStore(t, pool)
			if backend == "s3" {
				u = NewUnifiedShadowFS(pool, nil, objects.backend(t), "s3", "", nil, nil, 1, 0, "files", "", "")
			}
			own, other := b+"/Track.fit", b+"/track.fit"
			for owner, path := range map[string]string{a: other, b: own} {
				storageSQL(t, pool, `INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes)
 VALUES($1,$2,$3,'activity','track.fit','application/octet-stream',6)`, owner, backend, path)
				for _, suffix := range []string{"", ".meta", ".meta.json"} {
					if backend == "local" {
						putLibraryFile(t, base, path+suffix)
					} else {
						objects.objects.Store("files/"+path+suffix, true)
					}
				}
			}
			if backend == "local" {
				x, err := os.Stat(filepath.Join(base, own))
				if err != nil {
					t.Fatal(err)
				}
				y, err := os.Stat(filepath.Join(base, other))
				if err != nil {
					t.Fatal(err)
				}
				if os.SameFile(x, y) {
					t.Skip("requires distinct files for different case")
				}
			}
			if err := u.DeleteAllForUser(t.Context(), b); err != nil {
				t.Fatal(err)
			}
			for _, suffix := range []string{"", ".meta", ".meta.json"} {
				for key, want := range map[string]bool{own + suffix: false, other + suffix: true} {
					if backend == "local" {
						checkLibraryFile(t, base, key, want)
						continue
					}
					if _, got := objects.objects.Load("files/" + key); got != want {
						t.Errorf("%s present=%v", key, got)
					}
				}
			}
		})
	}
}

func TestPurgeRegisteredPathBehindLink(t *testing.T) {
	pool := storageTestPool(t)
	id := storageFiles(t, pool, "local", "activity", 3)
	storageSQL(t, pool, "CREATE TEMP TABLE users(id uuid PRIMARY KEY,library_dir_name text, purge_started_at timestamptz)")
	storageSQL(t, pool, "INSERT INTO users VALUES($1,NULL)", id)
	purgeForeignKeys(t, pool)
	u, base := testUnifiedStore(t, pool)
	// Keep this registration out of the sample so the directory walk must protect the link.
	storageSQL(t, pool, `UPDATE user_files SET storage_path=$1, file_type='preview' WHERE storage_path LIKE '%-1'`, id+"/link/track.fit")
	for _, key := range []string{"target/track.fit", id + "/private-key-2", id + "/private-key-3"} {
		putLibraryFile(t, base, key)
	}
	link := filepath.Join(base, id, "link")
	if err := os.Symlink("../target", link); err != nil {
		t.Fatal(err)
	}
	before := storageSnapshot(t, pool)
	if err := u.DeleteAllForUser(t.Context(), id); err == nil || before != storageSnapshot(t, pool) {
		t.Error("lost registration behind symlink")
	}
	if _, err := os.Readlink(link); err != nil {
		t.Fatal(err)
	}
	checkLibraryFile(t, base, "target/track.fit", true)
}

func TestPurgeExactObjectKey(t *testing.T) {
	pool := storageTestPool(t)
	id := uuid.NewString()
	storageSQL(t, pool, "CREATE TEMP TABLE users(id uuid PRIMARY KEY,library_dir_name text, purge_started_at timestamptz)")
	storageSQL(t, pool, "INSERT INTO users VALUES($1,NULL)", id)
	purgeForeignKeys(t, pool)
	key := "earlier//track.fit"
	registerS3File(t, pool, id, key)
	objects := &purgeObjects{}
	u := NewUnifiedShadowFS(pool, nil, objects.backend(t), "s3", "", nil, nil, 1, 0, "files", "", "")
	objects.objects.Store("files/"+key, true)
	objects.objects.Store("files/earlier/track.fit", true)
	if err := u.DeleteAllForUser(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if _, ok := objects.objects.Load("files/" + key); ok {
		t.Error("original key remains")
	}
	if _, ok := objects.objects.Load("files/earlier/track.fit"); !ok {
		t.Error("different key removed")
	}
}
