package handler

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"image"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/imageutil"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type imageCopyFixture struct {
	h    *Handler
	pool *pgxpool.Pool // as the owner of the tables
	user string
}

func newImageCopyFixture(t *testing.T) imageCopyFixture {
	t.Helper()
	pool := testdb.Open(t)
	app, accounts := strict.Open(t)
	db, fs := &database.DB{Pool: app, Accounts: accounts}, newActivityPhotoStorageTestFS(t, app)
	return imageCopyFixture{&Handler{DB: db, ShadowFS: fs, ImportService: importer.NewService(db, fs, nil)}, pool, insertTestUser(t, pool)}
}

func (f imageCopyFixture) ctx(t *testing.T) context.Context { return dbaccount.As(t.Context(), f.user) }

// get calls a handler as user; params are the names and values in the address.
func (f imageCopyFixture) get(t *testing.T, user string, handle http.HandlerFunc, params ...string) *httptest.ResponseRecorder {
	t.Helper()
	routeCtx := chi.NewRouteContext()
	for i := 0; i < len(params); i += 2 {
		routeCtx.URLParams.Add(params[i], params[i+1])
	}
	ctx := context.WithValue(withUserAndAdmin(dbaccount.As(t.Context(), user), user, false), chi.RouteCtxKey, routeCtx)
	rr := httptest.NewRecorder()
	handle(rr, httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil))
	return rr
}

func wantImageSize(t *testing.T, name string, rr *httptest.ResponseRecorder, w, h int) {
	t.Helper()
	if rr.Code != http.StatusOK {
		t.Fatalf("%s: status = %d, %s", name, rr.Code, rr.Body.String())
	}
	got, _, err := image.DecodeConfig(bytes.NewReader(rr.Body.Bytes()))
	if err != nil || got.Width != w || got.Height != h {
		t.Errorf("%s: %dx%d, %v; want %dx%d", name, got.Width, got.Height, err, w, h)
	}
}

func (f imageCopyFixture) copies(t *testing.T) (n int) {
	t.Helper()
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM user_files WHERE user_id = $1 AND parent_type = 'file'`, f.user).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPhotoCardFollowsThePreview(t *testing.T) {
	f := newImageCopyFixture(t)
	activity := insertMinimalActivity(t, &database.DB{Pool: f.pool}, f.user)
	photo, err := f.h.ImportService.ProcessPhoto(f.ctx(t), f.user, activity, jpegPatternTestImage(t, 2600, 1300, 85),
		importer.PhotoMetadata{OriginalFilename: "photo.jpg", ContentType: "image/jpeg"})
	if err != nil {
		t.Fatal(err)
	}
	card := func() *httptest.ResponseRecorder {
		return f.get(t, f.user, f.h.StreamActivityPhotoCard, "photoID", photo.PhotoID)
	}
	first := card()
	wantImageSize(t, "card", first, 800, 400)
	if again := card(); again.Header().Get("ETag") == "" || again.Header().Get("ETag") != first.Header().Get("ETag") || f.copies(t) != 1 {
		t.Errorf("the second request made another copy, %d stored", f.copies(t))
	}

	if err := f.h.ImportService.RefreshPhotoRendition(f.ctx(t), f.user, photo.PhotoID, importer.PhotoPreview); err != nil {
		t.Fatal(err)
	}
	if n := f.copies(t); n != 0 {
		t.Errorf("%d copies of the replaced preview are left", n)
	}
	wantImageSize(t, "card of the new preview", card(), 800, 400)

	if rr := f.get(t, insertTestUser(t, f.pool), f.h.StreamActivityPhotoCard, "photoID", photo.PhotoID); rr.Code != http.StatusNotFound {
		t.Errorf("another account: status = %d, want 404", rr.Code)
	}

	// The preview goes away while its card is made.
	if _, err := f.pool.Exec(t.Context(), `DELETE FROM user_files WHERE user_id = $1 AND parent_type = 'file'`, f.user); err != nil {
		t.Fatal(err)
	}
	store := f.h.ShadowFS
	f.h.ShadowFS = deletingFS{store, f.user, f.h.photoRenditionFileID(f.ctx(t), f.user, photo.PhotoID, importer.PhotoPreview)}
	wantImageSize(t, "photo whose preview was just deleted", card(), 2600, 1300)
	f.h.ShadowFS = store

	// Without a preview the photo itself is the source, for a video the thumbnail stands in.
	if _, err := f.pool.Exec(t.Context(), `DELETE FROM user_files WHERE user_id = $1 AND (file_type = 'preview' OR parent_type = 'file')`, f.user); err != nil {
		t.Fatal(err)
	}
	wantImageSize(t, "card of the original", card(), 800, 400)
	if _, err := f.pool.Exec(t.Context(), `UPDATE activity_photos SET content_type = 'video/mp4' WHERE id = $1`, photo.PhotoID); err != nil {
		t.Fatal(err)
	}
	wantImageSize(t, "card of a video without a preview", card(), 200, 100)
}

// deletingFS deletes a file right before the copy made of it is stored.
type deletingFS struct {
	shadowfs.ShadowFS
	user, file string
}

func (s deletingFS) Put(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	if err := s.Delete(ctx, s.user, s.file); err != nil {
		return shadowfs.FileRecord{}, err
	}
	return s.ShadowFS.Put(ctx, entry, data)
}

func TestImageCopyDoesNotOutliveItsImage(t *testing.T) {
	f := newImageCopyFixture(t)
	data := jpegPatternTestImage(t, 1000, 500, 85)
	rec, err := f.h.ShadowFS.Put(f.ctx(t), shadowfs.FileEntry{UserID: f.user, FileType: "media", ContentType: "image/jpeg",
		FileName: "photo.jpg", SizeBytes: int64(len(data))}, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	f.h.ShadowFS = deletingFS{f.h.ShadowFS, f.user, rec.ID}
	id, err := f.h.imageCopy(f.ctx(t), f.user, storedImage{fileID: rec.ID, contentType: "image/jpeg"}, imageutil.Card)
	if err != nil || id != "" || f.copies(t) != 0 {
		t.Errorf("copy = %q, %v; %d stored, want none", id, err, f.copies(t))
	}
}

func TestHugeImagesAreSentThemselves(t *testing.T) {
	f := newImageCopyFixture(t)
	data := pngTestImage(t, 1, 1)
	// The header of the PNG claims 20000 x 20000 pixels.
	binary.BigEndian.PutUint32(data[16:], 20000)
	binary.BigEndian.PutUint32(data[20:], 20000)
	binary.BigEndian.PutUint32(data[29:], crc32.ChecksumIEEE(data[12:29]))
	rec, err := f.h.ShadowFS.Put(f.ctx(t), shadowfs.FileEntry{UserID: f.user, FileType: "media", ContentType: "image/png",
		FileName: "huge.png", SizeBytes: int64(len(data))}, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if id, err := f.h.imageCopy(f.ctx(t), f.user, storedImage{fileID: rec.ID, contentType: "image/png"}, imageutil.Card); id != "" || err != nil {
		t.Errorf("copy = %q, %v; want none without trying", id, err)
	}
}
