package handler

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestGearDocumentCopies(t *testing.T) {
	f := newImageCopyFixture(t)
	gear := insertTestGear(t, f.pool, f.user, "Synthetic Bike", "bike", "bike")
	document := func(contentType, name string, data []byte) string {
		t.Helper()
		// The seeding helper links the document with the pool it gets, the file store needs the account.
		rec, err := f.h.ShadowFS.Put(f.ctx(t), shadowfs.FileEntry{UserID: f.user, FileType: "document", ContentType: contentType,
			FileName: name, SizeBytes: int64(len(data)), ParentType: new("gear"), ParentID: &gear}, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		var id string
		if err := f.pool.QueryRow(t.Context(), `INSERT INTO gear_documents (user_id, gear_id, doc_type, original_filename, content_type, file_size_bytes, file_id)
			VALUES ($1, $2, 'photo', $3, $4, $5, $6) RETURNING id::text`, f.user, gear, name, contentType, len(data), rec.ID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	large := document("image/jpeg", "bike.jpg", jpegPatternTestImage(t, 1000, 500, 85))
	wantImageSize(t, "thumb", f.get(t, f.user, f.h.StreamGearDocumentThumb, "docId", large), 200, 100)
	wantImageSize(t, "card", f.get(t, f.user, f.h.StreamGearDocumentCard, "docId", large), 800, 400)

	small := document("image/png", "small.png", pngTestImage(t, 120, 60))
	wantImageSize(t, "small image", f.get(t, f.user, f.h.StreamGearDocumentCard, "docId", small), 120, 60)
	broken := document("image/jpeg", "broken.jpg", []byte("\xff\xd8\xff broken"))
	if rr := f.get(t, f.user, f.h.StreamGearDocumentCard, "docId", broken); rr.Code != http.StatusOK || rr.Body.String() != "\xff\xd8\xff broken" {
		t.Errorf("unreadable image: status = %d, want the file itself", rr.Code)
	}
	if rr := f.get(t, f.user, f.h.StreamGearDocumentCard, "docId", document("application/pdf", "manual.pdf", []byte("%PDF-1.4\n"))); rr.Code != http.StatusNotFound {
		t.Errorf("PDF: status = %d, want 404", rr.Code)
	}
	if rr := f.get(t, insertTestUser(t, f.pool), f.h.StreamGearDocumentCard, "docId", large); rr.Code != http.StatusNotFound {
		t.Errorf("another account: status = %d, want 404", rr.Code)
	}

	if n := f.copies(t); n != 2 {
		t.Fatalf("%d copies stored, want 2", n)
	}
	if rr := f.get(t, f.user, f.h.DeleteGearDocument, "docId", large); rr.Code != http.StatusNoContent {
		t.Fatalf("delete: status = %d, %s", rr.Code, rr.Body.String())
	}
	if n := f.copies(t); n != 0 {
		t.Errorf("%d copies are left after deleting the document", n)
	}
}
