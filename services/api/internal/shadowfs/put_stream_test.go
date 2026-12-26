package shadowfs

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func createPutStreamTestUser(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	pool := testdb.Open(t)
	id := uuid.NewString()
	_, err := pool.Exec(ctx, `
		INSERT INTO users (id, username, email, display_name, timezone)
		VALUES ($1, $2, $3, 'PutStream User', 'UTC')
	`, id, "putstream_"+id[:8], "putstream-"+id[:8]+"@example.com")
	if err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
	})
	return id
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func putStreamActivityEntry(userID string, content []byte) FileEntry {
	return FileEntry{
		UserID:      userID,
		FileType:    "activity",
		ContentType: "application/octet-stream",
		FileName:    "restore.fit",
		SizeBytes:   int64(len(content)),
		FileHash:    sha256Hex(content),
		Tags:        map[string]string{"year": "2026", "month": "05", "day": "12", "time": "120000", "sport": "cycling"},
	}
}

func TestUnifiedShadowFSPutStreamLocalCommitsAfterStorageSuccess(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	base := t.TempDir()
	fs := NewUnifiedShadowFS(pool, NewLocalBackend(base), nil, "local", base, NewSchemaRenderer(), nil, 1, 0, "", "", "")
	userID := createPutStreamTestUser(t)
	content := []byte("streamed restore content")

	rec, err := fs.PutStream(ctx, putStreamActivityEntry(userID, content), bytes.NewReader(content))
	if err != nil {
		t.Fatalf("PutStream: %v", err)
	}

	fullPath := filepath.Join(base, rec.StoragePath)
	if got, err := os.ReadFile(fullPath); err != nil {
		t.Fatalf("read stored file: %v", err)
	} else if !bytes.Equal(got, content) {
		t.Fatalf("stored content = %q, want %q", got, content)
	}

	var rows int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_files WHERE id = $1 AND user_id = $2`, rec.ID, userID).Scan(&rows); err != nil {
		t.Fatalf("count user_files: %v", err)
	}
	if rows != 1 {
		t.Fatalf("user_files rows = %d, want 1", rows)
	}
	if rec.FileHash == nil || *rec.FileHash != sha256Hex(content) {
		t.Fatalf("record hash = %v, want %s", rec.FileHash, sha256Hex(content))
	}
}

func TestUnifiedShadowFSPutStreamLocalDeletesTempOnHashMismatch(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	base := t.TempDir()
	fs := NewUnifiedShadowFS(pool, NewLocalBackend(base), nil, "local", base, NewSchemaRenderer(), nil, 1, 0, "", "", "")
	userID := createPutStreamTestUser(t)
	content := []byte("restore content")
	entry := putStreamActivityEntry(userID, content)
	entry.FileHash = sha256Hex([]byte("different"))

	if _, err := fs.PutStream(ctx, entry, bytes.NewReader(content)); err == nil {
		t.Fatal("PutStream succeeded with mismatched expected hash")
	}

	var rows int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_files WHERE user_id = $1`, userID).Scan(&rows); err != nil {
		t.Fatalf("count user_files: %v", err)
	}
	if rows != 0 {
		t.Fatalf("user_files rows = %d, want 0", rows)
	}

	var files []string
	if err := filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			files = append(files, p)
		}
		return nil
	}); err != nil {
		t.Fatalf("walk base: %v", err)
	}
	if len(files) != 0 {
		t.Fatalf("unexpected files left after hash mismatch: %v", files)
	}
}

type recordingStreamingBackend struct {
	writeCalled       bool
	writeStreamCalled bool
	lastPath          string
	lastContentType   string
	objects           map[string][]byte
}

func (b *recordingStreamingBackend) Read(_ context.Context, path string, _ *BackendOpts) (io.ReadCloser, error) {
	data, ok := b.objects[path]
	if !ok {
		return nil, ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (b *recordingStreamingBackend) Write(_ context.Context, path string, data io.Reader, contentType string, _ bool, _ *BackendOpts) (int64, string, error) {
	b.writeCalled = true
	return b.write(path, data, contentType, "")
}

func (b *recordingStreamingBackend) WriteStream(_ context.Context, path string, data io.Reader, contentType string, _ bool, expectedHash string, _ *BackendOpts) (int64, string, error) {
	b.writeStreamCalled = true
	return b.write(path, data, contentType, expectedHash)
}

func (b *recordingStreamingBackend) WriteNew(ctx context.Context, _ string, data io.Reader, expectedHash string, nextName func() (string, error)) (string, int64, string, error) {
	path, err := nextName()
	if err != nil {
		return "", 0, "", err
	}
	written, hash, err := b.WriteStream(ctx, path, data, "", true, expectedHash, nil)
	return path, written, hash, err
}

func (b *recordingStreamingBackend) write(path string, data io.Reader, contentType, expectedHash string) (int64, string, error) {
	b.lastPath = path
	b.lastContentType = contentType
	content, err := io.ReadAll(data)
	if err != nil {
		return 0, "", err
	}
	hash := sha256Hex(content)
	if expectedHash != "" && expectedHash != hash {
		return 0, "", errors.New("hash mismatch")
	}
	if b.objects == nil {
		b.objects = make(map[string][]byte)
	}
	b.objects[path] = content
	return int64(len(content)), hash, nil
}

func (b *recordingStreamingBackend) Delete(_ context.Context, path string, _ *BackendOpts) error {
	delete(b.objects, path)
	return nil
}
func (b *recordingStreamingBackend) Exists(context.Context, string, *BackendOpts) (bool, error) {
	return false, nil
}
func (b *recordingStreamingBackend) DeletePrefix(context.Context, string, *BackendOpts) error {
	return nil
}
func (b *recordingStreamingBackend) ListFunc(context.Context, string, *BackendOpts, func(string) error) error {
	return nil
}

func TestUnifiedShadowFSPutStreamS3UsesMultipartNotPutBytesForLargeRestore(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	backend := &recordingStreamingBackend{}
	fs := NewUnifiedShadowFS(pool, nil, backend, "s3", t.TempDir(), NewSchemaRenderer(), nil, 1, 0, "library", "", "")
	userID := createPutStreamTestUser(t)
	content := []byte("large restore placeholder")

	rec, err := fs.PutStream(ctx, putStreamActivityEntry(userID, content), bytes.NewReader(content))
	if err != nil {
		t.Fatalf("PutStream: %v", err)
	}
	if backend.writeCalled {
		t.Fatal("buffered Write was called for s3 restore")
	}
	if !backend.writeStreamCalled {
		t.Fatal("streaming backend was not used")
	}
	if rec.StorageBackend != "s3" {
		t.Fatalf("storage_backend = %q, want s3", rec.StorageBackend)
	}
	if backend.lastPath == "" || backend.lastContentType == "" {
		t.Fatalf("streaming write did not receive path/content type: path=%q contentType=%q", backend.lastPath, backend.lastContentType)
	}
}

func TestUnifiedShadowFSPutDelegatesToPutStream(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	base := t.TempDir()
	backend := &recordingStreamingBackend{}
	fs := NewUnifiedShadowFS(pool, backend, nil, "local", base, NewSchemaRenderer(), nil, 1, 0, "", "", "")
	userID := createPutStreamTestUser(t)
	content := []byte("small put content")
	entry := putStreamActivityEntry(userID, content)
	entry.FileHash = ""

	if _, err := fs.Put(ctx, entry, bytes.NewReader(content)); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if backend.writeCalled {
		t.Fatal("Put used buffered backend Write")
	}
	if !backend.writeStreamCalled {
		t.Fatal("Put did not delegate to streaming backend")
	}
}

func TestUnifiedShadowFSPutKeepsIdenticalUploadsApart(t *testing.T) {
	for _, entry := range []FileEntry{
		{FileType: "media", FileName: "photo.jpg"},
		{FileType: "document", FileName: "receipt.pdf"},
		{FileType: "thumb", FileName: "thumb.jpg", DistinctUpload: true},
	} {
		t.Run(entry.FileType+" buffered", func(t *testing.T) { testDistinctUploads(t, entry, false) })
		t.Run(entry.FileType+" prehashed", func(t *testing.T) { testDistinctUploads(t, entry, true) })
	}
}

func testDistinctUploads(t *testing.T, entry FileEntry, prehash bool) {
	t.Helper()
	ctx := t.Context()
	pool := testdb.Open(t)
	backend := &recordingStreamingBackend{}
	fs := NewUnifiedShadowFS(pool, nil, backend, "s3", t.TempDir(), NewSchemaRenderer(), nil, 1, 0, "library", "", "")
	userID := createPutStreamTestUser(t)
	content := []byte("uploaded content")
	parentType := "marker"
	entry.UserID, entry.ParentType, entry.ParentID = userID, &parentType, &userID
	if prehash {
		entry.FileHash = sha256Hex(content)
	}
	first, err := fs.Put(ctx, entry, bytes.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	second, err := fs.Put(ctx, entry, bytes.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == second.ID || first.StoragePath == second.StoragePath {
		t.Fatal("identical uploads share a storage object or file record")
	}
	if err := fs.Delete(ctx, userID, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, exists := backend.objects[first.StoragePath]; exists {
		t.Fatal("the old storage object was not removed")
	}
	stored, err := fs.Get(ctx, userID, second.ID)
	if err != nil {
		t.Fatalf("get remaining upload: %v", err)
	}
	defer stored.Close()
	remaining, err := io.ReadAll(stored)
	if err != nil || !bytes.Equal(remaining, content) {
		t.Fatalf("remaining content = %q, err = %v", remaining, err)
	}
}

// After a change of the storage target the edits of an activity follow with the
// next save.
func TestEditSidecarFollowsTheStorageTarget(t *testing.T) {
	pool := testdb.Open(t)
	base, objects := t.TempDir(), t.TempDir()
	userID := createPutStreamTestUser(t)
	parentType, parentID := "activity", uuid.NewString()
	for _, target := range []string{"s3", "local"} {
		store := NewUnifiedShadowFS(pool, NewLocalBackend(base), NewLocalBackend(objects), target, base, NewSchemaRenderer(), nil, 1, 0, "library", "", "")
		content := []byte("edits stored in " + target)
		rec, err := store.Put(t.Context(), FileEntry{
			UserID: userID, FileType: "edit", ContentType: "application/json", FileName: "edits.json",
			SizeBytes: int64(len(content)), FileHash: sha256Hex(content), ParentType: &parentType, ParentID: &parentID,
		}, bytes.NewReader(content))
		if err != nil {
			t.Fatal(err)
		}
		file, err := store.Get(t.Context(), userID, rec.ID)
		if err != nil {
			t.Errorf("%s: %v", target, err)
			continue
		}
		got, err := io.ReadAll(file)
		file.Close()
		if err != nil || !bytes.Equal(got, content) {
			t.Errorf("%s: read %q, %v", target, got, err)
		}
	}
}

func TestUnifiedShadowFSStreamExportFilesDoesNotApplySingleZipCap(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	base := t.TempDir()
	fs := NewUnifiedShadowFS(pool, NewLocalBackend(base), nil, "local", base, NewSchemaRenderer(), nil, 1, 0, "", "", "")
	userID := createPutStreamTestUser(t)
	content := []byte("small blob with large logical metadata")

	rec, err := fs.PutStream(ctx, putStreamActivityEntry(userID, content), bytes.NewReader(content))
	if err != nil {
		t.Fatalf("PutStream: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE user_files SET size_bytes = $1 WHERE id = $2 AND user_id = $3`,
		maxExportBytesUnified+1, rec.ID, userID); err != nil {
		t.Fatalf("inflate logical size: %v", err)
	}

	sink := &discardExportFileSink{}
	failed, err := fs.StreamExportFiles(ctx, userID, sink)
	if err != nil {
		t.Fatalf("StreamExportFiles returned single-ZIP limit error: %v", err)
	}
	if len(failed) != 0 {
		t.Fatalf("failed paths = %#v", failed)
	}
	if len(sink.paths) != 1 || sink.paths[0] != "files/activity/"+rec.ID+"/restore.fit" {
		t.Fatalf("streamed paths = %#v", sink.paths)
	}
}

func TestUnifiedShadowFSStreamToZipKeepsSingleZipCap(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	base := t.TempDir()
	fs := NewUnifiedShadowFS(pool, NewLocalBackend(base), nil, "local", base, NewSchemaRenderer(), nil, 1, 0, "", "", "")
	userID := createPutStreamTestUser(t)
	content := []byte("small blob with large logical metadata")

	rec, err := fs.PutStream(ctx, putStreamActivityEntry(userID, content), bytes.NewReader(content))
	if err != nil {
		t.Fatalf("PutStream: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE user_files SET size_bytes = $1 WHERE id = $2 AND user_id = $3`,
		maxExportBytesUnified+1, rec.ID, userID); err != nil {
		t.Fatalf("inflate logical size: %v", err)
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if _, err := fs.StreamToZip(ctx, userID, zw); err == nil {
		t.Fatal("StreamToZip succeeded despite exceeding the single-ZIP export cap")
	}
	_ = zw.Close()
}

type discardExportFileSink struct {
	paths []string
}

func (s *discardExportFileSink) AddExportFile(_ context.Context, file ExportFile, data io.Reader) error {
	if _, err := io.Copy(io.Discard, data); err != nil {
		return err
	}
	s.paths = append(s.paths, file.ZIPPath)
	return nil
}

func TestUnifiedExportUsesCanonicalOriginalAndCompanionPaths(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	base := t.TempDir()
	fs := NewUnifiedShadowFS(pool, NewLocalBackend(base), nil, "local", base, NewSchemaRenderer(), nil, 1, 0, "", "", "")
	userID := createPutStreamTestUser(t)
	firstEntry := putStreamActivityEntry(userID, []byte("archived original"))
	firstEntry.FileName = "earlier.fit"
	first, err := fs.PutStream(ctx, firstEntry, bytes.NewReader([]byte("archived original")))
	if err != nil {
		t.Fatal(err)
	}
	second, err := fs.PutStream(ctx, putStreamActivityEntry(userID, []byte("active original")), bytes.NewReader([]byte("active original")))
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.Archive(ctx, userID, first.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{first.ID, second.ID} {
		if err := fs.PutCompanion(ctx, userID, id, ".meta", []byte(`{"source":"synthetic"}`)); err != nil {
			t.Fatal(err)
		}
	}
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	failed, err := fs.StreamExportFiles(ctx, userID, NewZipExportFileSink(zw))
	if err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if len(failed) != 0 {
		t.Fatalf("failed paths = %v", failed)
	}
	zr, err := zip.NewReader(bytes.NewReader(archive.Bytes()), int64(archive.Len()))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"files/_versions/activity/" + first.ID + "/earlier.fit": "archived original", "files/_versions/activity/" + first.ID + "/earlier.fit.meta": `{"source":"synthetic"}`, "files/activity/" + second.ID + "/restore.fit": "active original", "files/activity/" + second.ID + "/restore.fit.meta": `{"source":"synthetic"}`}
	for _, file := range zr.File {
		rc, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		value, ok := want[file.Name]
		if !ok || string(data) != value {
			t.Fatalf("entry %q = %q", file.Name, data)
		}
		delete(want, file.Name)
	}
	if len(want) != 0 {
		t.Fatalf("missing canonical entries: %v", want)
	}
	// The same naming is used for reported failures, including a companion.
	sink := &failingCanonicalExportSink{path: "files/activity/" + second.ID + "/restore.fit.meta"}
	failed, err = fs.StreamExportFiles(ctx, userID, sink)
	if err != nil {
		t.Fatal(err)
	}
	if len(failed) != 1 || failed[0] != sink.path {
		t.Fatalf("failed paths = %v, want %s", failed, sink.path)
	}

	// A declared companion that cannot be read is reported without losing its original.
	if err := NewLocalBackend(base).Delete(ctx, second.StoragePath+".meta", nil); err != nil {
		t.Fatal(err)
	}
	collected := &discardExportFileSink{}
	failed, err = fs.StreamExportFiles(ctx, userID, collected)
	if err != nil {
		t.Fatal(err)
	}
	if len(failed) != 1 || failed[0] != sink.path {
		t.Fatalf("missing companion paths = %v", failed)
	}
	originalFound := false
	for _, name := range collected.paths {
		if name == "files/activity/"+second.ID+"/restore.fit" {
			originalFound = true
		}
	}
	if !originalFound {
		t.Fatal("missing companion suppressed its original")
	}
}

type failingCanonicalExportSink struct{ path string }

func (s *failingCanonicalExportSink) AddExportFile(_ context.Context, file ExportFile, data io.Reader) error {
	if file.ZIPPath == s.path {
		return errors.New("synthetic companion write failure")
	}
	_, err := io.Copy(io.Discard, data)
	return err
}
