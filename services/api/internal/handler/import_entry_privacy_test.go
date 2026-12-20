package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func TestImportEntryDiagnostics(t *testing.T) {
	const filename = "SyntheticPrivateLabel.unknown"
	h := &Handler{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/activities/upload", nil)
	h.processUploadBytes(rec, req, "", filename, []byte("unknown"), 1024)
	if rec.Code != 400 || strings.Contains(rec.Body.String(), filename) || !strings.Contains(rec.Body.String(), "unsupported format") {
		t.Errorf("upload diagnostic: %s", rec.Body)
	}
	if _, err := h.importFileBytes(t.Context(), "", []byte("unknown"), filename); err == nil || err.Error() != "unsupported format" {
		t.Errorf("URL import diagnostic: %v", err)
	}
}

func TestImportQueueReviewFiltersLegacyMetadata(t *testing.T) {
	const private = "synthetic-private-value"
	item := database.ImportQueueItem{
		ID: "queue-1", QueueType: "import_error", UserID: private, StoragePath: new(private), OriginalFilename: "selection.fit",
		Metadata: map[string]any{
			"error": private, "storage_path": private, "file_store_id": private,
			"activity_id": "activity-1", "platform_is_indoor": false, "file_is_virtual": true, "platform_sport": "cycling",
			"ambiguous_candidates": []any{map[string]any{"activity_id": "activity-1", "storage_path": private}},
		},
	}
	for _, kind := range []string{"import_error", "image_ambiguous", "sport_conflict"} {
		item.QueueType = kind
		review := queueReview(item)
		body, err := json.Marshal(review)
		if err != nil || strings.Contains(string(body), private) || review.ID != item.ID || review.Filename != item.OriginalFilename {
			t.Fatalf("invalid review %s: %s (%v)", kind, body, err)
		}
		switch kind {
		case "import_error":
			if len(review.Metadata) != 1 || review.Metadata["error"] != "processing failed" {
				t.Fatalf("unexpected error metadata: %s", body)
			}
		case "sport_conflict":
			if review.Metadata["platform_is_indoor"] != false || review.Metadata["file_is_virtual"] != true || review.Metadata["activity_id"] != "activity-1" || review.Metadata["platform_sport"] != "cycling" {
				t.Fatalf("lost assignment fields: %s", body)
			}
		case "image_ambiguous":
			if !strings.Contains(string(body), "activity-1") {
				t.Fatalf("lost candidate: %s", body)
			}
		}
	}
	if item.Metadata["error"] != private {
		t.Fatal("review modified the internal metadata")
	}
}

func TestImportQueueProblemOmitsInstance(t *testing.T) {
	req := httptest.NewRequest(http.MethodPatch, "/import-queue/synthetic-private-id", strings.NewReader("{"))
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, "owner"))
	rec := httptest.NewRecorder()
	(&Handler{}).PatchImportQueueItem(rec, req)
	if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "synthetic-private-id") || !strings.Contains(rec.Body.String(), "invalid JSON") {
		t.Fatalf("queue problem: %d %s", rec.Code, rec.Body)
	}
}

func TestImportWarningSeparatesActivityLink(t *testing.T) {
	out := newActivityUploadResponse(nil, "activity-1")
	if len(out.Warnings) != 1 || out.Warnings[0] != "time_overlap" || out.OverlapActivityID != "activity-1" {
		t.Fatalf("unexpected overlap response: %+v", out)
	}
	if body, err := json.Marshal(newActivityUploadResponse(nil, "")); err != nil || strings.Contains(string(body), "warnings") || strings.Contains(string(body), "overlap_activity_id") {
		t.Fatalf("unexpected empty overlap: %s", body)
	}
}

func TestMediaUploadErrorsDoNotEchoFilenames(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for range 2 {
		part, err := writer.CreateFormFile("files", "synthetic-private-name.txt")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte("unsupported input")); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/upload/media", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, "owner"))
	rec := httptest.NewRecorder()
	(&Handler{}).UploadMedia(rec, req)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "synthetic-private-name") || strings.Count(rec.Body.String(), "unsupported format") != 2 {
		t.Fatalf("media result: %d %s", rec.Code, rec.Body)
	}
}

func TestImportEntryParseReasonsMatch(t *testing.T) {
	// Both entry points read conflict settings before parsing. No user or
	// activity needs to exist for a file that cannot be parsed.
	h := &Handler{DB: &database.DB{Pool: testdb.Open(t)}}
	const userID = "00000000-0000-0000-0000-0000000000ab"
	for _, tc := range []struct{ filename, body, reason string }{
		{"synthetic.gpx", "<gpx/>", "missing track data"},
		{"synthetic.gpx", "<gpx><trk/></gpx>", "missing track data"},
		{"synthetic.tcx", "<TrainingCenterDatabase/>", "missing track data"},
		{"synthetic.gpx", "<gpx></synthetic-private-value>", "invalid format"},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/activities/upload", nil)
		h.processUploadBytes(rec, req, userID, tc.filename, []byte(tc.body), 1024)
		var problem struct{ Detail string }
		if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil || rec.Code != http.StatusUnprocessableEntity || problem.Detail != tc.reason || strings.Contains(rec.Body.String(), "synthetic") {
			t.Fatalf("upload: %d %s", rec.Code, rec.Body)
		}
		if _, err := h.importFileBytes(t.Context(), userID, []byte(tc.body), tc.filename); err == nil || err.kind != importErrParse || err.Error() != tc.reason {
			t.Fatalf("URL import: %v, want %s", err, tc.reason)
		}
	}
}
