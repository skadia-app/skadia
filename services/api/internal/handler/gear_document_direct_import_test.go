package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image/color"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type recordingDocumentPublisher struct {
	events    []event.DocumentUploadedEvent
	onPublish func(event.DocumentUploadedEvent) error
}

func (p *recordingDocumentPublisher) PublishDocumentUploaded(evt event.DocumentUploadedEvent) error {
	p.events = append(p.events, evt)
	if p.onPublish != nil {
		return p.onPublish(evt)
	}
	return nil
}

func TestUploadGearImageCompletesImportLogWithoutDocumentProcessing(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	gearID := insertTestGear(t, pool, userID, "Test Bike", "bike", "bike")
	fs := newActivityPhotoStorageTestFS(t, pool)
	pub := &recordingDocumentPublisher{}
	h := &Handler{DB: db, ShadowFS: fs, DocumentUploadedPublisher: pub}

	req := newGearDocumentUploadRequest(t, userID, gearID, "gear-photo.jpg", "image/jpeg", jpegTestImage(t, 24, 24, color.RGBA{R: 80, G: 120, B: 200, A: 255}, 90), "photo")
	rr := httptest.NewRecorder()
	h.UploadGearDocument(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("UploadGearDocument image status = %d, want %d; body=%s", rr.Code, http.StatusCreated, rr.Body.String())
	}
	if len(pub.events) != 0 {
		t.Fatalf("image upload published document events = %d, want 0", len(pub.events))
	}

	var docStatus string
	if err := pool.QueryRow(context.Background(), `
		SELECT processing_status
		FROM gear_documents
		WHERE user_id = $1 AND gear_id = $2 AND original_filename = 'gear-photo.jpg'`,
		userID, gearID,
	).Scan(&docStatus); err != nil {
		t.Fatalf("select gear image processing_status: %v", err)
	}
	if docStatus != "idle" {
		t.Fatalf("gear image processing_status = %q, want idle", docStatus)
	}

	var logStatus, importType, targetType, targetID, stepStatus string
	if err := pool.QueryRow(context.Background(), `
		SELECT status, import_type, metadata->>'target_type', metadata->>'target_id',
		       metadata #>> '{steps,0,status}'
		FROM import_log
		WHERE user_id = $1 AND filename = ''
		ORDER BY created_at DESC
		LIMIT 1`,
		userID,
	).Scan(&logStatus, &importType, &targetType, &targetID, &stepStatus); err != nil {
		t.Fatalf("select gear image import_log: %v", err)
	}
	if logStatus != "completed" || importType != "photo" || targetType != "gear_document" || targetID == "" || stepStatus != "completed" {
		t.Fatalf("gear image import_log = status %q type %q target_type %q target_id %q step %q, want completed/photo/gear_document/<id>/completed",
			logStatus, importType, targetType, targetID, stepStatus)
	}
}

// The same file sent again answers with the document already there, so a
// client that attaches the upload to something has its ID.
func TestUploadGearDocumentAgainNamesTheExistingOne(t *testing.T) {
	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	gearID := insertTestGear(t, pool, userID, "Test Bike", "bike", "bike")
	h := &Handler{DB: db, ShadowFS: newActivityPhotoStorageTestFS(t, pool)}
	var ids [2]string
	for i, want := range []int{http.StatusCreated, http.StatusOK} {
		rr := httptest.NewRecorder()
		h.UploadGearDocument(rr, newGearDocumentUploadRequest(t, userID, gearID, "receipt.pdf", "application/pdf", []byte("%PDF-1.4\n%%EOF\n"), "receipt"))
		var answer struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		if rr.Code != want || (answer.Status == "duplicate") != (i == 1) {
			t.Fatalf("upload %d: status %d, answer %+v", i, rr.Code, answer)
		}
		ids[i] = answer.ID
	}
	if ids[0] == "" || ids[0] != ids[1] {
		t.Fatalf("ids = %q", ids)
	}
}

// The size limit applies to the file, not to the form that carries it.
func TestUploadGearDocumentSizeLimit(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	gearID := insertTestGear(t, pool, userID, "Test Bike", "bike", "bike")
	h := &Handler{DB: &database.DB{Pool: pool}, ShadowFS: newActivityPhotoStorageTestFS(t, pool)}
	for size, want := range map[int]int{model.MaxGearDocumentBytes: http.StatusCreated, model.MaxGearDocumentBytes + 1: http.StatusBadRequest} {
		data := make([]byte, size)
		copy(data, "%PDF-1.4\n")
		w := httptest.NewRecorder()
		h.UploadGearDocument(w, newGearDocumentUploadRequest(t, userID, gearID, "manual.pdf", "application/pdf", data, "manual"))
		if w.Code != want {
			t.Errorf("%d bytes: status %d, want %d: %s", size, w.Code, want, w.Body)
		}
	}
}

// A broken upload is not reported as a large file, and a slow one may take
// longer than the server allows other requests.
func TestUploadGearDocumentBrokenAndSlow(t *testing.T) {
	pool := fusionTestPool(t)
	userID := insertTestUser(t, pool)
	gearID := insertTestGear(t, pool, userID, "Test Bike", "bike", "bike")
	h := &Handler{DB: &database.DB{Pool: pool}, ShadowFS: newActivityPhotoStorageTestFS(t, pool)}
	upload := newGearDocumentUploadRequest(t, userID, gearID, "manual.pdf", "application/pdf", []byte("%PDF-1.4\n"), "manual")
	body, err := io.ReadAll(upload.Body)
	if err != nil {
		t.Fatal(err)
	}
	broken := upload.Clone(upload.Context())
	broken.Body = io.NopCloser(bytes.NewReader(body[:len(body)-20]))
	w := httptest.NewRecorder()
	h.UploadGearDocument(w, broken)
	if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "large") {
		t.Errorf("broken upload: status %d: %s", w.Code, w.Body)
	}

	const limit = time.Second
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.UploadGearDocument(w, injectChiURLParam(r.WithContext(withUserAndAdmin(r.Context(), userID, false)), "id", gearID))
	}))
	server.Config.ReadTimeout = limit
	server.Start()
	defer server.Close()
	reader, writer := io.Pipe()
	go func() {
		_, _ = writer.Write(body[:10])
		time.Sleep(limit + limit/2)
		_, _ = writer.Write(body[10:])
		_ = writer.Close()
	}()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL, reader)
	if err != nil {
		t.Fatal(err)
	}
	request.Header = upload.Header
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		t.Errorf("slow upload: status %d", response.StatusCode)
	}
}

// storageWithHook runs stored after a file was written.
type storageWithHook struct {
	*shadowfs.UnifiedShadowFS
	stored func(fileID string)
}

func (s storageWithHook) Put(ctx context.Context, entry shadowfs.FileEntry, r io.Reader) (shadowfs.FileRecord, error) {
	rec, err := s.UnifiedShadowFS.Put(ctx, entry, r)
	if err == nil {
		s.stored(rec.ID)
	}
	return rec, err
}

// Equipment that is deleted or merged while its receipt uploads is not found,
// and a file that another document shares stays.
func TestUploadGearDocumentForVanishedEquipment(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := t.Context()
	for name, tc := range map[string]struct {
		vanish string
		shared bool
	}{
		"deleted":              {`DELETE FROM gear WHERE id=$1`, false},
		"converted":            {`UPDATE gear SET review_status='converted' WHERE id=$1`, false},
		"deleted, shared file": {`DELETE FROM gear WHERE id=$1`, true},
	} {
		t.Run(name, func(t *testing.T) {
			userID := insertTestUser(t, pool)
			gearID, otherID := insertTestGear(t, pool, userID, "Test Bike", "bike", "bike"), insertTestGear(t, pool, userID, "Other", "bike", "bike")
			var fileID string
			storage := storageWithHook{newActivityPhotoStorageTestFS(t, pool).(*shadowfs.UnifiedShadowFS), func(id string) {
				fileID = id
				if tc.shared {
					if _, err := pool.Exec(ctx, `INSERT INTO gear_documents(user_id,gear_id,doc_type,original_filename,content_type,file_size_bytes,file_id)
 VALUES($1,$2,'receipt','other.pdf','application/pdf',1,$3)`, userID, otherID, id); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := pool.Exec(ctx, tc.vanish, gearID); err != nil {
					t.Fatal(err)
				}
			}}
			h := &Handler{DB: &database.DB{Pool: pool}, ShadowFS: storage}
			rr := httptest.NewRecorder()
			h.UploadGearDocument(rr, newGearDocumentUploadRequest(t, userID, gearID, "receipt.pdf", "application/pdf", []byte("%PDF-1.4\n%%EOF\n"), "receipt"))
			if rr.Code != http.StatusNotFound {
				t.Errorf("status = %d; body: %s", rr.Code, rr.Body)
			}
			var kept bool
			if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM user_files WHERE id=$1)`, fileID).Scan(&kept); err != nil || kept != tc.shared {
				t.Errorf("file kept = %v, %v", kept, err)
			}
		})
	}
}

// So are a part that was merged meanwhile and the equipment chosen for a queued
// receipt. The receipt stays in the queue with its file.
func TestDocumentForMergedTarget(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := t.Context()
	userID := insertTestUser(t, pool)
	gearID, chosenID := insertTestGear(t, pool, userID, "Test Bike", "bike", "bike"), insertTestGear(t, pool, userID, "Chosen", "bike", "bike")
	var partID string
	if err := pool.QueryRow(ctx, `INSERT INTO gear_components(user_id,gear_id,name,type) VALUES($1,$2,'Chain','bike.chain') RETURNING id`, userID, gearID).Scan(&partID); err != nil {
		t.Fatal(err)
	}
	storage := newActivityPhotoStorageTestFS(t, pool).(*shadowfs.UnifiedShadowFS)
	merging := func(table, id string) *Handler {
		return &Handler{DB: &database.DB{Pool: pool}, ShadowFS: storageWithHook{storage, func(string) {
			if _, err := pool.Exec(ctx, `UPDATE `+table+` SET review_status='converted' WHERE id=$1`, id); err != nil {
				t.Fatal(err)
			}
		}}}
	}
	pdf := []byte("%PDF-1.4\n%%EOF\n")

	rr := httptest.NewRecorder()
	merging("gear_components", partID).UploadComponentDocument(rr, newGearDocumentUploadRequest(t, userID, partID, "receipt.pdf", "application/pdf", pdf, "receipt"))
	if rr.Code != http.StatusNotFound {
		t.Errorf("part: status = %d; body: %s", rr.Code, rr.Body)
	}

	uploadReq := httptest.NewRequest(http.MethodPost, "/api/v1/upload/media", nil)
	uploadReq = uploadReq.WithContext(withUserAndAdmin(uploadReq.Context(), userID, false))
	queued := (&Handler{DB: &database.DB{Pool: pool}, ShadowFS: storage}).processMediaPDF(uploadReq, userID, "receipt.pdf", "application/pdf", pdf)
	if queued.QueueID == nil {
		t.Fatalf("not queued: %+v", queued)
	}
	resolve := func(h *Handler, gear string) int {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"doc_type":"receipt","gear_id":"`+gear+`"}`))
		route := chi.NewRouteContext()
		route.URLParams.Add("id", *queued.QueueID)
		req = req.WithContext(context.WithValue(withUserAndAdmin(req.Context(), userID, false), chi.RouteCtxKey, route))
		rr := httptest.NewRecorder()
		h.ResolvePDFQueueItem(rr, req)
		return rr.Code
	}
	if code := resolve(merging("gear", chosenID), chosenID); code != http.StatusNotFound {
		t.Errorf("queued receipt: status = %d", code)
	}
	if code := resolve(&Handler{DB: &database.DB{Pool: pool}, ShadowFS: storage}, gearID); code != http.StatusCreated {
		t.Errorf("queued receipt for other equipment: status = %d", code)
	}
}

func TestUploadGearPDFTracksProcessingImportLogWhenDocumentEventIsPublished(t *testing.T) {
	enableMLServiceForTest(t)

	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	gearID := insertTestGear(t, pool, userID, "Test Bike", "bike", "bike")
	fs := newActivityPhotoStorageTestFS(t, pool)
	pub := &recordingDocumentPublisher{}
	h := &Handler{DB: db, ShadowFS: fs, DocumentUploadedPublisher: pub}

	req := newGearDocumentUploadRequest(t, userID, gearID, "manual.pdf", "application/pdf", []byte("%PDF-1.4\n%%EOF\n"), "manual")
	rr := httptest.NewRecorder()
	h.UploadGearDocument(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("UploadGearDocument pdf status = %d, want %d; body=%s", rr.Code, http.StatusCreated, rr.Body.String())
	}
	if len(pub.events) != 1 {
		t.Fatalf("pdf upload published document events = %d, want 1", len(pub.events))
	}

	var response struct {
		ID               string `json:"id"`
		ProcessingStatus string `json:"processing_status"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode upload response: %v", err)
	}
	if response.ID == "" {
		t.Fatal("upload response id is empty")
	}
	if response.ProcessingStatus != "pending" {
		t.Fatalf("pdf response processing_status = %q, want pending", response.ProcessingStatus)
	}

	var logStatus, importType, targetType, targetID, markdownStatus string
	if err := pool.QueryRow(context.Background(), `
		SELECT status, import_type, metadata->>'target_type', metadata->>'target_id',
		       metadata #>> '{steps,2,status}'
		FROM import_log
		WHERE user_id = $1 AND filename = ''
		ORDER BY created_at DESC
		LIMIT 1`,
		userID,
	).Scan(&logStatus, &importType, &targetType, &targetID, &markdownStatus); err != nil {
		t.Fatalf("select gear pdf import_log: %v", err)
	}
	if logStatus != "processing" || importType != "document" || targetType != "gear_document" || targetID != response.ID || markdownStatus != "pending" {
		t.Fatalf("gear pdf import_log = status %q type %q target_type %q target_id %q markdown_step %q, want processing/document/gear_document/%s/pending",
			logStatus, importType, targetType, targetID, markdownStatus, response.ID)
	}
}

// The service would propose the costs of a receipt again that a program recorded.
func TestUploadRecordedReceiptIsNotEvaluated(t *testing.T) {
	enableMLServiceForTest(t)
	pool := testdb.Open(t)
	strictPool, accounts := strict.Open(t)
	userID := insertTestUser(t, pool)
	gearID := insertTestGear(t, pool, userID, "Test Bike", "bike", "bike")
	pdf := []byte("%PDF-1.4\n%%EOF\n")
	if _, err := pool.Exec(t.Context(), `INSERT INTO agent_import_origins (user_id, kind, source, external_id, access_id, file_hash, target_id, target_own, end_reason, entries)
		VALUES ($1, 'receipt', 'example shop', '1', gen_random_uuid(), encode(sha256($2), 'hex'), gen_random_uuid(), true, 'done', '[]')`, userID, pdf); err != nil {
		t.Fatal(err)
	}
	pub := &recordingDocumentPublisher{}
	h := &Handler{DB: &database.DB{Pool: strictPool, Accounts: accounts}, ShadowFS: newActivityPhotoStorageTestFS(t, strictPool), DocumentUploadedPublisher: pub}
	rr, req := httptest.NewRecorder(), newGearDocumentUploadRequest(t, userID, gearID, "receipt.pdf", "application/pdf", pdf, "receipt")
	h.UploadGearDocument(rr, req.WithContext(dbaccount.As(req.Context(), userID)))
	if rr.Code != http.StatusCreated || len(pub.events) != 0 || strings.Contains(rr.Body.String(), "pending") {
		t.Errorf("status %d, %d evaluations: %s", rr.Code, len(pub.events), rr.Body)
	}
}

func TestUploadGearPDFSurvivesSynchronousProcessedCallback(t *testing.T) {
	enableMLServiceForTest(t)

	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	gearID := insertTestGear(t, pool, userID, "Test Bike", "bike", "bike")
	fs := newActivityPhotoStorageTestFS(t, pool)
	h := &Handler{DB: db, ShadowFS: fs}
	pub := &recordingDocumentPublisher{
		onPublish: func(evt event.DocumentUploadedEvent) error {
			payload, err := json.Marshal(map[string]any{
				"doc_id":          evt.DocID,
				"user_id":         evt.UserID,
				"file_id":         evt.FileID,
				"success":         true,
				"markdown_status": "skipped",
			})
			if err != nil {
				return err
			}
			return h.HandleDocumentProcessedMessage(context.Background(), payload)
		},
	}
	h.DocumentUploadedPublisher = pub

	req := newGearDocumentUploadRequest(t, userID, gearID, "sync-callback.pdf", "application/pdf", []byte("%PDF-1.4\n%%EOF\n"), "manual")
	rr := httptest.NewRecorder()
	h.UploadGearDocument(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("UploadGearDocument pdf status = %d, want %d; body=%s", rr.Code, http.StatusCreated, rr.Body.String())
	}

	var logStatus, markdownStatus string
	if err := pool.QueryRow(context.Background(), `
		SELECT status, metadata #>> '{steps,2,status}'
		FROM import_log
		WHERE user_id = $1 AND filename = ''
		ORDER BY created_at DESC
		LIMIT 1`,
		userID,
	).Scan(&logStatus, &markdownStatus); err != nil {
		t.Fatalf("select gear pdf import_log: %v", err)
	}
	if logStatus != "completed" || markdownStatus != "skipped" {
		t.Fatalf("gear pdf import_log after synchronous callback = status %q markdown_step %q, want completed/skipped", logStatus, markdownStatus)
	}
}

func TestUploadGearPDFPublishFailureKeepsUploadCompleted(t *testing.T) {
	enableMLServiceForTest(t)

	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	gearID := insertTestGear(t, pool, userID, "Test Bike", "bike", "bike")
	fs := newActivityPhotoStorageTestFS(t, pool)
	pub := &recordingDocumentPublisher{
		onPublish: func(event.DocumentUploadedEvent) error {
			return errors.New("broker unavailable")
		},
	}
	h := &Handler{DB: db, ShadowFS: fs, DocumentUploadedPublisher: pub}

	req := newGearDocumentUploadRequest(t, userID, gearID, "broker-down.pdf", "application/pdf", []byte("%PDF-1.4\n%%EOF\n"), "manual")
	rr := httptest.NewRecorder()
	h.UploadGearDocument(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("UploadGearDocument pdf status = %d, want %d; body=%s", rr.Code, http.StatusCreated, rr.Body.String())
	}

	var response struct {
		ID               string `json:"id"`
		ProcessingStatus string `json:"processing_status"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode upload response: %v", err)
	}
	if response.ProcessingStatus != "failed" {
		t.Fatalf("pdf response processing_status = %q, want failed", response.ProcessingStatus)
	}

	var dbStatus string
	if err := pool.QueryRow(context.Background(), `
		SELECT processing_status
		FROM gear_documents
		WHERE id = $1 AND user_id = $2`,
		response.ID, userID,
	).Scan(&dbStatus); err != nil {
		t.Fatalf("select gear document processing_status: %v", err)
	}
	if dbStatus != "failed" {
		t.Fatalf("gear document processing_status = %q, want failed", dbStatus)
	}

	var logStatus string
	var errorMsg *string
	var textStep, markdownStep string
	if err := pool.QueryRow(context.Background(), `
		SELECT status, error_msg, metadata #>> '{steps,1,status}', metadata #>> '{steps,2,status}'
		FROM import_log
		WHERE user_id = $1 AND filename = ''
		ORDER BY created_at DESC
		LIMIT 1`,
		userID,
	).Scan(&logStatus, &errorMsg, &textStep, &markdownStep); err != nil {
		t.Fatalf("select gear pdf import_log: %v", err)
	}
	if logStatus != "completed" || errorMsg != nil || textStep != "failed" || markdownStep != "failed" {
		t.Fatalf("gear pdf import_log after publish failure = status %q error %v text %q markdown %q, want completed/<nil>/failed/failed",
			logStatus, errorMsg, textStep, markdownStep)
	}
}

func TestUploadGearPDFDoesNotPublishWhenItIsNotStoredAndCleansFile(t *testing.T) {
	enableMLServiceForTest(t)

	pool := fusionTestPool(t)
	if _, err := pool.Exec(context.Background(), `
		CREATE OR REPLACE FUNCTION fail_gear_document_for_test()
		RETURNS trigger AS $$
		BEGIN
			IF NEW.original_filename = 'not-stored.pdf' THEN
				RAISE EXCEPTION 'forced gear document failure';
			END IF;
			RETURN NEW;
		END
		$$ LANGUAGE plpgsql;
		DROP TRIGGER IF EXISTS fail_gear_document_for_test ON gear_documents;
		CREATE TRIGGER fail_gear_document_for_test
		BEFORE INSERT ON gear_documents
		FOR EACH ROW
		EXECUTE FUNCTION fail_gear_document_for_test();
	`); err != nil {
		t.Fatalf("install failure trigger: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `
			DROP TRIGGER IF EXISTS fail_gear_document_for_test ON gear_documents;
			DROP FUNCTION IF EXISTS fail_gear_document_for_test();
		`)
	})

	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	gearID := insertTestGear(t, pool, userID, "Test Bike", "bike", "bike")
	fs := newActivityPhotoStorageTestFS(t, pool)
	pub := &recordingDocumentPublisher{}
	h := &Handler{DB: db, ShadowFS: fs, DocumentUploadedPublisher: pub}

	req := newGearDocumentUploadRequest(t, userID, gearID, "not-stored.pdf", "application/pdf", []byte("%PDF-1.4\n%%EOF\n"), "manual")
	rr := httptest.NewRecorder()
	h.UploadGearDocument(rr, req)
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("UploadGearDocument status after failure = %d, want 500; body=%s", rr.Code, rr.Body.String())
	}
	if len(pub.events) != 0 {
		t.Fatalf("published document events after failure = %d, want 0", len(pub.events))
	}

	var docRows, fileRows int
	if err := pool.QueryRow(context.Background(), `
		SELECT COUNT(*)
		FROM gear_documents
		WHERE user_id = $1 AND gear_id = $2 AND original_filename = 'not-stored.pdf'`,
		userID, gearID,
	).Scan(&docRows); err != nil {
		t.Fatalf("count gear documents after failure: %v", err)
	}
	if err := pool.QueryRow(context.Background(), `
		SELECT COUNT(*)
		FROM user_files
		WHERE user_id = $1 AND file_name = 'not-stored.pdf'`,
		userID,
	).Scan(&fileRows); err != nil {
		t.Fatalf("count stored files after failure: %v", err)
	}
	if docRows != 0 || fileRows != 0 {
		t.Fatalf("rows after failure = gear_documents %d user_files %d, want 0/0", docRows, fileRows)
	}
}

func TestUploadGearDocumentSniffsPDFDespiteImageHeader(t *testing.T) {
	enableMLServiceForTest(t)

	pool := fusionTestPool(t)
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	gearID := insertTestGear(t, pool, userID, "Test Bike", "bike", "bike")
	fs := newActivityPhotoStorageTestFS(t, pool)
	pub := &recordingDocumentPublisher{}
	h := &Handler{DB: db, ShadowFS: fs, DocumentUploadedPublisher: pub}

	req := newGearDocumentUploadRequest(t, userID, gearID, "wrong-header.pdf", "image/jpeg", []byte("%PDF-1.4\n%%EOF\n"), "manual")
	rr := httptest.NewRecorder()
	h.UploadGearDocument(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("UploadGearDocument mislabeled pdf status = %d, want %d; body=%s", rr.Code, http.StatusCreated, rr.Body.String())
	}
	if len(pub.events) != 1 {
		t.Fatalf("mislabeled pdf published document events = %d, want 1", len(pub.events))
	}
	var importType, contentType string
	if err := pool.QueryRow(context.Background(), `
		SELECT import_type, metadata->>'content_type'
		FROM import_log
		WHERE user_id = $1 AND filename = ''
		ORDER BY created_at DESC
		LIMIT 1`,
		userID,
	).Scan(&importType, &contentType); err != nil {
		t.Fatalf("select mislabeled pdf import_log: %v", err)
	}
	if importType != "document" || contentType != "application/pdf" {
		t.Fatalf("mislabeled pdf import_log type/content = %q/%q, want document/application/pdf", importType, contentType)
	}
}

func TestUploadGearDocumentInvalidAmountDoesNotStoreFile(t *testing.T) {
	for _, amount := range []string{"-1", "NaN", "Inf", "100000000"} {
		t.Run(amount, func(t *testing.T) {
			pool := fusionTestPool(t)
			db := &database.DB{Pool: pool}
			userID := insertTestUser(t, pool)
			gearID := insertTestGear(t, pool, userID, "Test Bike", "bike", "bike")
			fs := newActivityPhotoStorageTestFS(t, pool)
			h := &Handler{DB: db, ShadowFS: fs}

			req := newGearDocumentUploadRequestWithFields(t, userID, gearID, "bad-receipt.pdf", "application/pdf", []byte("%PDF-1.4\n%%EOF\n"), map[string]string{
				"doc_type":        "receipt",
				"document_amount": amount,
			})
			rr := httptest.NewRecorder()
			h.UploadGearDocument(rr, req)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("UploadGearDocument invalid amount status = %d, want %d; body=%s", rr.Code, http.StatusBadRequest, rr.Body.String())
			}

			var storedFiles int
			if err := pool.QueryRow(context.Background(), `
		SELECT COUNT(*)
				FROM user_files
				WHERE user_id = $1 AND file_name = 'bad-receipt.pdf'`,
				userID,
			).Scan(&storedFiles); err != nil {
				t.Fatalf("count stored files: %v", err)
			}
			if storedFiles != 0 {
				t.Fatalf("stored files for invalid upload = %d, want 0", storedFiles)
			}

			var logStatus string
			if err := pool.QueryRow(context.Background(), `
		SELECT status
				FROM import_log
				WHERE user_id = $1 AND filename = ''
				ORDER BY created_at DESC
				LIMIT 1`,
				userID,
			).Scan(&logStatus); err != nil {
				t.Fatalf("select invalid amount import_log: %v", err)
			}
			if logStatus != "error" {
				t.Fatalf("invalid amount import_log status = %q, want error", logStatus)
			}
		})
	}
}

func newGearDocumentUploadRequest(t *testing.T, userID, gearID, filename, contentType string, data []byte, docType string) *http.Request {
	fields := map[string]string{}
	if docType != "" {
		fields["doc_type"] = docType
	}
	return newGearDocumentUploadRequestWithFields(t, userID, gearID, filename, contentType, data, fields)
}

func newGearDocumentUploadRequestWithFields(t *testing.T, userID, gearID, filename, contentType string, data []byte, fields map[string]string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for key, value := range fields {
		if err := mw.WriteField(key, value); err != nil {
			t.Fatalf("write %s field: %v", key, err)
		}
	}
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", `form-data; name="file"; filename="`+filename+`"`)
	header.Set("Content-Type", contentType)
	part, err := mw.CreatePart(header)
	if err != nil {
		t.Fatalf("create multipart file: %v", err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatalf("write multipart file: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("multipart close: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/gear/"+gearID+"/documents", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("id", gearID)
	ctx := context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx)
	ctx = withUserAndAdmin(ctx, userID, false)
	return req.WithContext(ctx)
}
