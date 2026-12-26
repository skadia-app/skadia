package handler

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/strava"
)

func mediaPreviewTestHandler(t *testing.T) (*Handler, string, string) {
	t.Helper()
	pool := fusionTestPool(t)
	return &Handler{DB: &database.DB{Pool: pool}, Config: &HandlerConfig{DeploymentProfile: "full", StorageMode: "s3-external", StorageBackend: "s3"}}, insertTestUser(t, pool), insertTestUser(t, pool)
}
func storePreviewPhoto(t *testing.T, h *Handler, user, content string, size int64) {
	t.Helper()
	hash := sha256.Sum256([]byte(content))
	if _, err := h.DB.Pool.Exec(t.Context(), `INSERT INTO activity_photos (user_id,original_filename,content_type,file_size_bytes,file_hash)
  VALUES($1,'photo.jpg','image/jpeg',$2,$3)`, user, size, hex.EncodeToString(hash[:])); err != nil {
		t.Fatal(err)
	}
}
func previewSource(t *testing.T, csv string, files map[string]string) *strava.DirSource {
	t.Helper()
	dir := t.TempDir()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "media.csv"), []byte(csv), 0600); err != nil {
		t.Fatal(err)
	}
	return strava.NewDirSource(dir)
}

type observedPreviewSource struct {
	*strava.DirSource
	opens  map[string]int
	opened func(string, int)
}

func (s *observedPreviewSource) OpenContained(name string) (*os.File, error) {
	f, err := s.DirSource.OpenContained(name)
	s.opens[name]++
	if s.opened != nil {
		s.opened(name, s.opens[name])
	}
	return f, err
}

func TestStravaMediaPreviewUsesOnlyCurrentCandidateSizes(t *testing.T) {
	h, user, other := mediaPreviewTestHandler(t)
	storePreviewPhoto(t, h, user, "stored-old-irrelevant-size", 25)
	storePreviewPhoto(t, h, other, "new", 3)
	src := &observedPreviewSource{DirSource: previewSource(t, "Media Filename\nphoto.jpg\n", map[string]string{"photo.jpg": "new"}), opens: map[string]int{}}
	got, err := scanExistingStravaMedia(t.Context(), h, user, src)
	if err != nil || got != 0 || src.opens["photo.jpg"] != 1 {
		t.Fatalf("count=%d err=%v opens=%v", got, err, src.opens)
	}
	sizes, err := h.DB.ActivityPhotoSizesAmong(t.Context(), user, []int64{3})
	if err != nil || len(sizes) != 0 {
		t.Fatalf("unrelated sizes=%v err=%v", sizes, err)
	}
	// Empty candidates require no database connection and load no stored hashes.
	sizes, err = (&database.DB{}).ActivityPhotoSizesAmong(t.Context(), user, nil)
	if err != nil || len(sizes) != 0 {
		t.Fatalf("empty sizes=%v err=%v", sizes, err)
	}
}

func TestStravaMediaPreviewKeepsExactSizeContentAccountAndRowCounts(t *testing.T) {
	h, user, other := mediaPreviewTestHandler(t)
	storePreviewPhoto(t, h, user, "owned", 5)
	storePreviewPhoto(t, h, other, "other", 5)
	// Same content under a mismatched recorded size must not be a match.
	storePreviewPhoto(t, h, user, "third", 6)
	src := previewSource(t, "Media Filename\nowned.jpg\nowned.jpg\nother.jpg\nthird.jpg\n", map[string]string{"owned.jpg": "owned", "other.jpg": "other", "third.jpg": "third"})
	got, err := scanExistingStravaMedia(t.Context(), h, user, src)
	if err != nil || got != 2 {
		t.Fatalf("count=%d err=%v", got, err)
	}
	// A second normal export with the same path but other bytes remains new.
	second := previewSource(t, "Media Filename\nowned.jpg\n", map[string]string{"owned.jpg": "other"})
	got, err = scanExistingStravaMedia(t.Context(), h, user, second)
	if err != nil || got != 0 {
		t.Fatalf("second source count=%d err=%v", got, err)
	}
}

func TestStravaMediaPreviewSkipsOversizeDirectoryCandidate(t *testing.T) {
	h, user, _ := mediaPreviewTestHandler(t)
	src := previewSource(t, "Media Filename\nlarge.jpg\n", nil)
	f, err := os.Create(filepath.Join(src.Dir, "large.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxStravaScanMediaBytes + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	storePreviewPhoto(t, h, user, "ordinary metadata", maxStravaScanMediaBytes+1)
	observed := &observedPreviewSource{DirSource: src, opens: map[string]int{}}
	got, err := scanExistingStravaMedia(t.Context(), h, user, observed)
	if err != nil || got != 0 || observed.opens["large.jpg"] != 1 {
		t.Fatalf("count=%d err=%v opens=%v", got, err, observed.opens)
	}
}

type previewLastReadCancellation struct {
	reader io.Reader
	cancel context.CancelFunc
}

func (r previewLastReadCancellation) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.cancel()
	if err == nil {
		err = io.EOF
	}
	return n, err
}

type previewUnexpectedRead struct{ t *testing.T }

func (r previewUnexpectedRead) Read([]byte) (int, error) {
	r.t.Fatal("oversize input was read")
	return 0, io.EOF
}
func TestStravaMediaHashCancellationOnFinalRead(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	hash, err := hashStravaMedia(ctx, previewLastReadCancellation{strings.NewReader("photo"), cancel}, 5)
	if !errors.Is(err, context.Canceled) || hash != "" {
		t.Fatalf("hash=%q err=%v", hash, err)
	}
	hash, err = hashStravaMedia(t.Context(), previewUnexpectedRead{t}, maxStravaScanMediaBytes+1)
	if !errors.Is(err, importdiag.ErrFileTooLarge) || hash != "" {
		t.Fatalf("oversize hash=%q err=%v", hash, err)
	}
}

func TestStravaMediaPreviewLastCandidateCancellationReturnsNoPartialCount(t *testing.T) {
	h, user, _ := mediaPreviewTestHandler(t)
	storePreviewPhoto(t, h, user, "photo", 5)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	src := &observedPreviewSource{DirSource: previewSource(t, "Media Filename\nfirst.jpg\nlast.jpg\n", map[string]string{"first.jpg": "photo", "last.jpg": "photo"}), opens: map[string]int{}, opened: func(name string, n int) {
		if name == "last.jpg" && n == 2 {
			cancel()
		}
	}}
	got, err := scanExistingStravaMedia(ctx, h, user, src)
	if !errors.Is(err, context.Canceled) || got != 0 || src.opens["first.jpg"] != 2 || src.opens["last.jpg"] != 2 {
		t.Fatalf("count=%d err=%v opens=%v", got, err, src.opens)
	}
}

func TestStravaMediaPreviewBothHTTPHandlers(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	h, user, _ := mediaPreviewTestHandler(t)
	storePreviewPhoto(t, h, user, "photo", 5)
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	for name, content := range map[string]string{"media.csv": "Media Filename\nphoto.jpg\nphoto.jpg\nnew.jpg\n", "photo.jpg": "photo", "new.jpg": "other"} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	body, contentType := buildUploadMultipart(t, archive.Bytes())
	req := httptest.NewRequest(http.MethodPost, "/api/v1/import/strava/upload-zip-scan", body)
	req.Header.Set("Content-Type", contentType)
	req = req.WithContext(withUserAndAdmin(req.Context(), user, false))
	recorder := httptest.NewRecorder()
	h.UploadStravaZIPScan(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("upload status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var uploaded struct {
		SourcePath string                   `json:"source_path"`
		ScanResult map[string]categoryStats `json:"scan_result"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &uploaded); err != nil {
		t.Fatal(err)
	}
	if uploaded.SourcePath == "" {
		t.Fatal("missing source path")
	}
	t.Cleanup(func() { _ = os.RemoveAll(uploaded.SourcePath) })
	assertStats := func(stats categoryStats) {
		t.Helper()
		if stats.Found != 3 || stats.Existing != 2 || stats.New != 1 {
			t.Fatalf("media stats=%+v", stats)
		}
	}
	assertStats(uploaded.ScanResult["media"])
	rescanned := postJSONAsUser(h.ScanStravaExport, "/api/v1/import/strava/scan", user, map[string]any{"source_path": uploaded.SourcePath})
	if rescanned.Code != http.StatusOK {
		t.Fatalf("scan status=%d body=%s", rescanned.Code, rescanned.Body.String())
	}
	var stats map[string]categoryStats
	if err := json.Unmarshal(rescanned.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	assertStats(stats["media"])
}

func TestStravaMediaPreviewEmptyExportNeedsNoDatabase(t *testing.T) {
	src := previewSource(t, "Media Filename\n", nil)
	got, err := scanExistingStravaMedia(t.Context(), &Handler{}, "unused", src)
	if err != nil || got != 0 {
		t.Fatalf("count=%d err=%v", got, err)
	}
}

func TestStravaMediaPreviewCanceledRequestsWriteNoSuccessJSON(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	h, user, _ := mediaPreviewTestHandler(t)
	storePreviewPhoto(t, h, user, "photo", 5)
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	for name, content := range map[string]string{"media.csv": "Media Filename\nphoto.jpg\n", "photo.jpg": "photo"} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	sourcePath := uploadZipScanAsUser(t, h.UploadStravaZIPScan, "/api/v1/import/strava/upload-zip-scan", user, archive.Bytes())
	for _, upload := range []bool{false, true} {
		t.Run(map[bool]string{false: "directory scan", true: "upload scan"}[upload], func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			var req *http.Request
			fn := h.ScanStravaExport
			if upload {
				body, contentType := buildUploadMultipart(t, archive.Bytes())
				req = httptest.NewRequest(http.MethodPost, "/api/v1/import/strava/upload-zip-scan", body)
				req.Header.Set("Content-Type", contentType)
				fn = h.UploadStravaZIPScan
			} else {
				body, err := json.Marshal(map[string]string{"source_path": sourcePath})
				if err != nil {
					t.Fatal(err)
				}
				req = httptest.NewRequest(http.MethodPost, "/api/v1/import/strava/scan", bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
			}
			req = req.WithContext(withUserAndAdmin(ctx, user, false))
			recorder := httptest.NewRecorder()
			fn(recorder, req)
			if recorder.Body.Len() != 0 || recorder.Header().Get("Content-Type") != "" {
				t.Fatalf("canceled request wrote status=%d body=%s headers=%v", recorder.Code, recorder.Body.String(), recorder.Header())
			}
		})
	}
}

func TestStravaMediaPreviewDatabaseFailureReturnsNoPartialCount(t *testing.T) {
	h, user, _ := mediaPreviewTestHandler(t)
	storePreviewPhoto(t, h, user, "photo", 5)
	// A separate ordinary lookup pool can close without affecting fixture cleanup.
	lookupPool := testdb.OpenOwn(t)
	h.DB = &database.DB{Pool: lookupPool}
	src := &observedPreviewSource{DirSource: previewSource(t, "Media Filename\nfirst.jpg\nlast.jpg\n", map[string]string{"first.jpg": "photo", "last.jpg": "photo"}), opens: map[string]int{}, opened: func(name string, n int) {
		if name == "last.jpg" && n == 2 {
			lookupPool.Close()
		}
	}}
	got, err := scanExistingStravaMedia(t.Context(), h, user, src)
	if err == nil || got != 0 || t.Context().Err() != nil || src.opens["first.jpg"] != 2 || src.opens["last.jpg"] != 2 {
		t.Fatalf("count=%d err=%v opens=%v", got, err, src.opens)
	}
}
