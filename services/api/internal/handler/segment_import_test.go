package handler

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/gpximport"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// archivingFS accepts every file.
type archivingFS struct{ shadowfs.ShadowFS }

func (archivingFS) Put(context.Context, shadowfs.FileEntry, io.Reader) (shadowfs.FileRecord, error) {
	return shadowfs.FileRecord{}, nil
}

// An imported segment finds the activities that were stored before it.
func TestImportedSegmentMatchesStoredActivities(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	for name, importFile := range map[string]func(t *testing.T, h *Handler, userID string, file []byte){
		"single file": func(t *testing.T, h *Handler, userID string, file []byte) {
			if result, err := h.routeFIT(context.Background(), userID, file); !result.Handled || err != nil {
				t.Fatalf("route = %+v, %v", result, err)
			}
		},
		"export": func(t *testing.T, h *Handler, userID string, file []byte) {
			files := zipOf(t, "athlete@example.com_1.fit", file)
			export := zipOf(t, "DI_CONNECT/DI-Connect-Uploaded-Files/UploadedFiles_0-_Part1.zip", files)
			body, contentType := buildUploadMultipart(t, export)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/import/garmin/upload-zip", body)
			req.Header.Set("Content-Type", contentType)
			rec := httptest.NewRecorder()
			h.UploadGarminZIP(rec, req.WithContext(withUserAndAdmin(req.Context(), userID, false)))
			if rec.Code != http.StatusAccepted {
				t.Fatalf("upload = %d: %s", rec.Code, rec.Body.String())
			}
		},
	} {
		t.Run(name, func(t *testing.T) { testImportedSegmentMatching(t, importFile) })
	}
}

func zipOf(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func testImportedSegmentMatching(t *testing.T, importFile func(t *testing.T, h *Handler, userID string, file []byte)) {
	h, userID := komootImportTestHandler(t)
	h.Config = &HandlerConfig{DeploymentProfile: "full", StorageMode: "s3-external", StorageBackend: "s3"}
	h.ShadowFS = archivingFS{}
	h.ImportService = importer.NewService(h.DB, nil, nil)
	t.Cleanup(h.ImportService.Close)
	ctx := context.Background()
	start := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)

	var points strings.Builder
	for i := range 121 {
		fmt.Fprintf(&points, `<trkpt lat="%.5f" lon="20.0"><time>%s</time></trkpt>`,
			10+float64(i)*0.00025, start.Add(time.Duration(i)*5*time.Second).Format(time.RFC3339))
	}
	track := []byte(`<?xml version="1.0"?><gpx version="1.1" creator="test" xmlns="http://www.topografix.com/GPX/1/1"><trk><type>cycling</type><trkseg>` + points.String() + `</trkseg></trk></gpx>`)
	data, err := gpximport.ParseGPX(bytes.NewReader(track), "ride.gpx")
	if err != nil {
		t.Fatal(err)
	}
	activity, err := h.ImportService.ProcessActivity(ctx, userID, data, track, importer.ImportMetadata{SourcePlatform: "webui"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.ImportService.PostProcess(ctx, userID, activity.ActivityID, data, "", "gpx", "ride.gpx", activity.Origin()); err != nil {
		t.Fatal(err)
	}

	id := mesgdef.NewFileId(nil)
	id.Type = typedef.FileSegment
	id.TimeCreated = start
	messages := []proto.Message{
		id.ToMesg(nil),
		mesgdef.NewSegmentId(nil).SetName("Test climb").SetSport(typedef.SportCycling).SetEnabled(typedef.BoolTrue).ToMesg(nil),
	}
	semicircles := func(deg float64) int32 { return int32(math.Round(deg * math.Pow(2, 31) / 180)) }
	for i := range 41 {
		messages = append(messages, mesgdef.NewSegmentPoint(nil).SetMessageIndex(typedef.MessageIndex(i)).
			SetPositionLat(semicircles(10.01+float64(i)*0.00025)).SetPositionLong(semicircles(20)).ToMesg(nil))
	}
	var file bytes.Buffer
	if err := encoder.New(&file).Encode(&proto.FIT{Messages: messages}); err != nil {
		t.Fatal(err)
	}
	importFile(t, h, userID, file.Bytes())

	var status string
	for deadline := time.Now().Add(20 * time.Second); status != "completed" && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if err := h.DB.Pool.QueryRow(ctx, `
			SELECT COALESCE((SELECT r.status FROM segment_recalculation_runs r JOIN segments s ON s.id = r.segment_id WHERE s.created_by = $1), '')`,
			userID).Scan(&status); err != nil {
			t.Fatal(err)
		}
	}
	// Count in a statement of its own: the chunks of a hypertable are chosen
	// when a statement is planned. One that also reads the status can see the
	// finished run and still miss the chunk that the run has just created.
	var efforts int
	if err := h.DB.Pool.QueryRow(ctx, `
		SELECT count(*) FROM segment_efforts e JOIN segments s ON s.id = e.segment_id
		WHERE s.created_by = $1 AND e.activity_id = $2 AND e.superseded_at IS NULL`, userID, activity.ActivityID).Scan(&efforts); err != nil {
		t.Fatal(err)
	}
	if status != "completed" || efforts != 1 {
		t.Fatalf("run %q, efforts = %d, want the stored ride matched", status, efforts)
	}
	// The worker refreshes the ranks after the run has ended.
	ranked := false
	for deadline := time.Now().Add(20 * time.Second); !ranked && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if err := h.DB.Pool.QueryRow(ctx, `
			SELECT COALESCE(bool_and(e.personal_rank = 1), false) FROM segment_efforts e JOIN segments s ON s.id = e.segment_id
			WHERE s.created_by = $1 AND e.superseded_at IS NULL`, userID).Scan(&ranked); err != nil {
			t.Fatal(err)
		}
	}
	if !ranked {
		t.Error("the matched ride has no rank")
	}
}
