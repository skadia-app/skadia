package handler

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func TestCreateSegmentRejectsInvalidSegmentTypeBeforeDB(t *testing.T) {
	h := &Handler{}
	r := chi.NewRouter()
	r.Post("/api/v1/segments", h.CreateSegment)

	body := `{"name":"bad","segment_type":"bogus","geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0,0],[1,1]]}"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/segments", bytes.NewReader([]byte(body)))
	req = req.WithContext(withUserAndAdmin(req.Context(), "00000000-0000-0000-0000-000000000001", false))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
}

func TestCreateCheckpointCourseAPI_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/api/v1/segments", h.CreateSegment)
	r.Get("/api/v1/segments", h.ListSegments)
	r.Get("/api/v1/segments/{id}", h.GetSegment)

	userID := insertTestUser(t, pool)
	body := `{
		"name":"api-checkpoint-course",
		"sport_group":"bike",
		"course_kind":"checkpoint_sequence",
		"visibility":"private",
		"controls":[
			{"sequence_index":0,"role":"start","primitive":"point","geometry_shape":"point","geometry":{"type":"Point","coordinates":[8,49]},"hit_radius_m":30,"required":true},
			{"sequence_index":1,"role":"finish","primitive":"point","geometry_shape":"point","geometry":{"type":"Point","coordinates":[8.02,49.02]},"hit_radius_m":30,"required":true}
		]
	}`
	rec := performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments", body, userID)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body: %s", rec.Code, rec.Body.String())
	}
	var seg model.Segment
	if err := json.Unmarshal(rec.Body.Bytes(), &seg); err != nil {
		t.Fatalf("unmarshal create response: %v", err)
	}
	if seg.CourseKind != "checkpoint_sequence" {
		t.Fatalf("course_kind = %q", seg.CourseKind)
	}
	if seg.ControlSummary == nil || seg.ControlSummary.ControlCount != 2 {
		t.Fatalf("control_summary = %#v", seg.ControlSummary)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, seg.ID)
	})

	rec = performSegmentRequest(t, r, http.MethodGet, "/api/v1/segments?course_kind=checkpoint_sequence&include_control_map_features=true&limit=-1", "", userID)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var list model.ListSegmentsResult
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("unmarshal list response: %v", err)
	}
	if !segmentListContains(list.Segments, seg.ID) {
		t.Fatalf("checkpoint list did not include %s: %#v", seg.ID, list.Segments)
	}

	rec = performSegmentRequest(t, r, http.MethodGet, "/api/v1/segments/"+seg.ID+"?include_geojson=true&include_controls=true", "", userID)
	if rec.Code != http.StatusOK {
		t.Fatalf("detail status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var detail model.Segment
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("unmarshal detail response: %v", err)
	}
	if detail.CourseKind != "checkpoint_sequence" {
		t.Fatalf("detail course_kind = %q", detail.CourseKind)
	}
	if detail.TrackGeoJSON == nil || !strings.Contains(*detail.TrackGeoJSON, "LineString") {
		t.Fatalf("detail display line missing: %#v", detail.TrackGeoJSON)
	}
	if len(detail.Controls) != 2 {
		t.Fatalf("detail controls count = %d, want 2", len(detail.Controls))
	}
	if detail.Controls[0].Role != model.CheckpointControlStart || detail.Controls[1].Role != model.CheckpointControlFinish {
		t.Fatalf("detail control roles = %#v", detail.Controls)
	}

	rec = performSegmentRequest(t, r, http.MethodGet, "/api/v1/segments?include_controls=true", "", userID)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("list include_controls status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
}

func TestExportImportCheckpointCourseAPI_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/api/v1/segments", h.CreateSegment)
	r.Get("/api/v1/segments/{id}/export", h.ExportSegment)
	r.Post("/api/v1/segments/import", h.ImportSegment)

	userID := insertTestUser(t, pool)
	body := `{
		"name":"api-checkpoint-export",
		"sport_group":"bike",
		"course_kind":"checkpoint_sequence",
		"visibility":"private",
		"controls":[
			{"sequence_index":0,"role":"start","primitive":"point","geometry_shape":"point","label":"A","geometry":{"type":"Point","coordinates":[8,49]},"hit_radius_m":30,"required":true},
			{"sequence_index":1,"role":"finish","primitive":"area","geometry_shape":"circle","label":"B","geometry":{"type":"Point","coordinates":[8.02,49.02]},"area_radius_m":80,"required":true}
		]
	}`
	rec := performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments", body, userID)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body: %s", rec.Code, rec.Body.String())
	}
	var seg model.Segment
	if err := json.Unmarshal(rec.Body.Bytes(), &seg); err != nil {
		t.Fatalf("unmarshal create response: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM segments WHERE name IN ('api-checkpoint-export', 'api-checkpoint-export-imported')`)
	})

	rec = performSegmentRequest(t, r, http.MethodGet, "/api/v1/segments/"+seg.ID+"/export?format=geojson", "", userID)
	if rec.Code != http.StatusOK {
		t.Fatalf("export status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"display_only":true`) || !strings.Contains(rec.Body.String(), `"checkpoint_sequence_v1"`) {
		t.Fatalf("export body missing checkpoint contract/display marker: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"area_radius_m":80`) {
		t.Fatalf("export body missing area radius: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"import_semantics":"private_copy_rebased_on_import"`) ||
		!strings.Contains(rec.Body.String(), `"source_validity_basis"`) ||
		!strings.Contains(rec.Body.String(), `"source_eligibility_policy_key"`) {
		t.Fatalf("export body missing checkpoint import/source metadata: %s", rec.Body.String())
	}

	importBody := strings.Replace(rec.Body.String(), "api-checkpoint-export", "api-checkpoint-export-imported", 1)
	rec = performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments/import", importBody, userID)
	if rec.Code != http.StatusCreated {
		t.Fatalf("import status = %d, want 201; body: %s", rec.Code, rec.Body.String())
	}
	var imported model.Segment
	if err := json.Unmarshal(rec.Body.Bytes(), &imported); err != nil {
		t.Fatalf("unmarshal import response: %v", err)
	}
	if imported.CourseKind != "checkpoint_sequence" {
		t.Fatalf("imported course_kind = %q", imported.CourseKind)
	}
	if imported.ControlSummary == nil || imported.ControlSummary.ControlCount != 2 {
		t.Fatalf("imported control_summary = %#v", imported.ControlSummary)
	}
}

func TestCreateSegmentFromActivityDoesNotWaitForSourceMatch_DB(t *testing.T) {
	pool := fusionTestPool(t)
	db := newTestHandler(t, pool).DB
	h := &Handler{DB: db}
	r := chi.NewRouter()
	r.Post("/api/v1/segments", h.CreateSegment)
	shutdown.Shutdown(time.Millisecond)
	t.Cleanup(shutdown.Reset)

	userID := insertTestUser(t, pool)
	pts := [][2]float64{
		{0, 0.00},
		{0, 0.25},
		{0, 0.50},
		{0, 0.75},
		{0, 1.00},
	}
	actID := insertActivityWithTrack(t, db, userID, "cycling", "LINESTRING(0 0, 0.25 0, 0.5 0, 0.75 0, 1 0)", pts)

	body := `{
		"name":"source-match",
		"sport_group":"bike",
		"segment_type":"standard",
		"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0,0],[0.25,0],[0.5,0],[0.75,0],[1,0]]}",
		"source_activity_id":"` + actID + `"
	}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/segments", bytes.NewReader([]byte(body)))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body: %s", rec.Code, rec.Body.String())
	}
	var seg model.Segment
	if err := json.Unmarshal(rec.Body.Bytes(), &seg); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if seg.SourceActivityID == nil || *seg.SourceActivityID != actID {
		t.Fatalf("source_activity_id = %v, want %s", seg.SourceActivityID, actID)
	}

	var effortCount int
	if err := pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM segment_efforts WHERE activity_id = $1 AND segment_id = $2`,
		actID, seg.ID,
	).Scan(&effortCount); err != nil {
		t.Fatalf("count source effort: %v", err)
	}
	if effortCount != 0 {
		t.Fatalf("source effort count before background match = %d, want 0", effortCount)
	}
}

func TestCreateSegmentFromActivityRequiresPrivacyZoneConfirmation_DB(t *testing.T) {
	pool := fusionTestPool(t)
	db := newTestHandler(t, pool).DB
	h := &Handler{DB: db}
	r := chi.NewRouter()
	r.Post("/api/v1/segments", h.CreateSegment)
	shutdown.Shutdown(time.Millisecond)
	t.Cleanup(shutdown.Reset)

	userID := insertTestUser(t, pool)
	pts := [][2]float64{
		{49.0000, 8.0000},
		{49.0005, 8.0005},
		{49.0010, 8.0010},
		{49.0015, 8.0015},
		{49.0020, 8.0020},
	}
	actID := insertActivityWithTrack(t, db, userID, "cycling", "LINESTRING(8 49, 8.0005 49.0005, 8.001 49.001, 8.0015 49.0015, 8.002 49.002)", pts)
	insertActivePrivacyZone(t, pool, userID, "POINT(8 49)", 100)

	lineBody := `{
		"name":"privacy-confirm-line",
		"sport_group":"bike",
		"segment_type":"standard",
		"visibility":"public",
		"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[8,49],[8.001,49.001],[8.002,49.002]]}",
		"source_activity_id":"` + actID + `"
	}`
	rec := performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments", lineBody, userID)
	if rec.Code != http.StatusConflict {
		t.Fatalf("line create without confirmation status = %d, want 409; body: %s", rec.Code, rec.Body.String())
	}
	lineBody = strings.Replace(lineBody, `"source_activity_id":"`+actID+`"`, `"source_activity_id":"`+actID+`","source_activity_publish_confirmed":true`, 1)
	rec = performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments", lineBody, userID)
	if rec.Code != http.StatusCreated {
		t.Fatalf("line create with confirmation status = %d, want 201; body: %s", rec.Code, rec.Body.String())
	}
	var lineSeg model.Segment
	if err := json.Unmarshal(rec.Body.Bytes(), &lineSeg); err != nil {
		t.Fatalf("unmarshal line create response: %v", err)
	}
	assertSourceActivityPublishConfirmationStored(t, pool, lineSeg.ID, userID)

	checkpointBody := `{
		"name":"privacy-confirm-checkpoint",
		"sport_group":"bike",
		"course_kind":"checkpoint_sequence",
		"visibility":"public",
		"source_activity_id":"` + actID + `",
		"controls":[
			{"sequence_index":0,"role":"start","primitive":"point","geometry_shape":"point","geometry":{"type":"Point","coordinates":[8,49]},"hit_radius_m":30,"required":true},
			{"sequence_index":1,"role":"finish","primitive":"point","geometry_shape":"point","geometry":{"type":"Point","coordinates":[8.002,49.002]},"hit_radius_m":30,"required":true}
		]
	}`
	rec = performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments", checkpointBody, userID)
	if rec.Code != http.StatusConflict {
		t.Fatalf("checkpoint create without confirmation status = %d, want 409; body: %s", rec.Code, rec.Body.String())
	}
	checkpointBody = strings.Replace(checkpointBody, `"source_activity_id":"`+actID+`",`, `"source_activity_id":"`+actID+`","source_activity_publish_confirmed":true,`, 1)
	rec = performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments", checkpointBody, userID)
	if rec.Code != http.StatusCreated {
		t.Fatalf("checkpoint create with confirmation status = %d, want 201; body: %s", rec.Code, rec.Body.String())
	}
	var checkpointSeg model.Segment
	if err := json.Unmarshal(rec.Body.Bytes(), &checkpointSeg); err != nil {
		t.Fatalf("unmarshal checkpoint create response: %v", err)
	}
	assertSourceActivityPublishConfirmationStored(t, pool, checkpointSeg.ID, userID)
}

func TestPublishSegmentFromPrivacyZoneSourceRequiresCurrentVersionConfirmation_DB(t *testing.T) {
	pool := fusionTestPool(t)
	db := newTestHandler(t, pool).DB
	h := &Handler{DB: db}
	r := chi.NewRouter()
	r.Post("/api/v1/segments", h.CreateSegment)
	shutdown.Shutdown(time.Millisecond)
	t.Cleanup(shutdown.Reset)

	userID := insertTestUser(t, pool)
	pts := [][2]float64{
		{49.0000, 8.0000},
		{49.0005, 8.0005},
		{49.0010, 8.0010},
	}
	actID := insertActivityWithTrack(t, db, userID, "cycling", "LINESTRING(8 49, 8.0005 49.0005, 8.001 49.001)", pts)
	insertActivePrivacyZone(t, pool, userID, "POINT(8 49)", 100)

	createBody := `{
		"name":"publish-privacy-confirm",
		"sport_group":"bike",
		"segment_type":"standard",
		"visibility":"private",
		"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[8,49],[8.001,49.001]]}",
		"source_activity_id":"` + actID + `"
	}`
	rec := performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments", createBody, userID)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create private source segment status = %d, want 201; body: %s", rec.Code, rec.Body.String())
	}
	var seg model.Segment
	if err := json.Unmarshal(rec.Body.Bytes(), &seg); err != nil {
		t.Fatalf("unmarshal create response: %v", err)
	}

	published, _, _, err := db.PublishSegmentAndSeedRecalculationRun(context.Background(), seg.ID, userID, false, "publish-privacy-red", false, nil)
	if !errors.Is(err, database.ErrSegmentPublishPrivacyConfirmationRequired) {
		t.Fatalf("publish without confirmation error = %v, want ErrSegmentPublishPrivacyConfirmationRequired", err)
	}
	if published {
		t.Fatal("publish without confirmation returned published=true")
	}
	published, _, _, err = db.PublishSegmentAndSeedRecalculationRun(context.Background(), seg.ID, userID, false, "publish-privacy-confirmed", true, nil)
	if err != nil {
		t.Fatalf("publish with confirmation: %v", err)
	}
	if !published {
		t.Fatal("publish with confirmation returned published=false")
	}
	assertSourceActivityPublishConfirmationStored(t, pool, seg.ID, userID)
}

func TestSharingSegmentAsksForZoneConfirmationEachTime_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/api/v1/segments", h.CreateSegment)
	r.Put("/api/v1/segments/{id}", h.UpdateSegment)
	shutdown.Shutdown(time.Millisecond)
	t.Cleanup(shutdown.Reset)

	userID := insertTestUser(t, pool)
	viewerID := insertTestUser(t, pool)
	pts := [][2]float64{{49.0000, 8.0000}, {49.0010, 8.0010}}
	actID := insertActivityWithTrack(t, h.DB, userID, "cycling", "LINESTRING(8 49, 8.001 49.001)", pts)
	insertActivePrivacyZone(t, pool, userID, "POINT(8 49)", 100)
	scope, err := h.DB.CreateObjectAccessScope(t.Context(), model.ObjectAccessScopeInput{
		OwnerUserID: userID, CreatedBy: userID, ScopeKind: "manual",
		Grants: []model.ObjectAccessGrantInput{{PrincipalKind: "user", PrincipalUserID: &viewerID}},
	})
	if err != nil {
		t.Fatalf("CreateObjectAccessScope: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by = $1`, userID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM object_access_scopes WHERE id = $1`, scope.ID)
	})

	for name, geometry := range map[string]string{
		"line": `"segment_type":"standard","geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[8,49],[8.001,49.001]]}"`,
		"checkpoints": `"course_kind":"checkpoint_sequence","controls":[
			{"sequence_index":0,"role":"start","primitive":"point","geometry_shape":"point","geometry":{"type":"Point","coordinates":[8,49]},"hit_radius_m":30,"required":true},
			{"sequence_index":1,"role":"finish","primitive":"point","geometry_shape":"point","geometry":{"type":"Point","coordinates":[8.001,49.001]},"hit_radius_m":30,"required":true}
		]`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments",
				`{"name":"zone `+name+`","sport_group":"bike","visibility":"private","source_activity_id":"`+actID+`",`+geometry+`}`, userID)
			if rec.Code != http.StatusCreated {
				t.Fatalf("create status = %d, body: %s", rec.Code, rec.Body.String())
			}
			var seg model.Segment
			if err := json.Unmarshal(rec.Body.Bytes(), &seg); err != nil {
				t.Fatalf("unmarshal segment: %v", err)
			}
			setAccess := func(step, body string, wantStatus int, wantVisibility string) {
				t.Helper()
				rec := performSegmentRequest(t, r, http.MethodPut, "/api/v1/segments/"+seg.ID, body, userID)
				var visibility string
				if err := pool.QueryRow(t.Context(), `SELECT visibility FROM segments WHERE id = $1`, seg.ID).Scan(&visibility); err != nil {
					t.Fatalf("load visibility: %v", err)
				}
				if rec.Code != wantStatus || visibility != wantVisibility {
					t.Fatalf("%s: status %d, segment %s, want %d and %s; body: %s", step, rec.Code, visibility, wantStatus, wantVisibility, rec.Body.String())
				}
			}
			share := `{"visibility":"shared","access_scope_id":"` + scope.ID + `"}`
			shareConfirmed := `{"visibility":"shared","access_scope_id":"` + scope.ID + `","privacy_zone_confirmed":true}`
			withdraw := `{"visibility":"private"}`
			publish := func(step string, confirmed bool, wantErr error) {
				t.Helper()
				_, _, _, err := h.DB.PublishSegmentAndSeedRecalculationRun(t.Context(), seg.ID, userID, false, "zone-"+name+"-"+step, confirmed, nil)
				if !errors.Is(err, wantErr) {
					t.Fatalf("%s: publish error = %v, want %v", step, err, wantErr)
				}
			}

			setAccess("share", share, http.StatusConflict, "private")
			setAccess("share confirmed", shareConfirmed, http.StatusOK, "shared")
			assertSourceActivityPublishConfirmationStored(t, pool, seg.ID, userID)
			publish("shared to public", false, database.ErrSegmentPublishPrivacyConfirmationRequired)
			publish("shared to public confirmed", true, nil)
			setAccess("public to shared", share, http.StatusOK, "shared")
			setAccess("withdraw", withdraw, http.StatusOK, "private")
			setAccess("share again", share, http.StatusConflict, "private")
			publish("publish again", false, database.ErrSegmentPublishPrivacyConfirmationRequired)
			if name == "line" {
				setAccess("share with a new version",
					`{"visibility":"shared","access_scope_id":"`+scope.ID+`","privacy_zone_confirmed":true,"new_version":true}`,
					http.StatusOK, "shared")
				assertSourceActivityPublishConfirmationStored(t, pool, seg.ID, userID)
			}
		})
	}
}

// The steps on existing versions answer like publishing and sharing do.
func TestSegmentCourseStepsAskInPrivacyZone_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Put("/api/v1/segments/{id}", h.UpdateSegment)
	r.Patch("/api/v1/segments/{id}/versions/{version_id}/validity", h.UpdateSegmentVersionValidity)
	r.Patch("/api/v1/segments/{id}/versions/{version_id}/geometry", h.UpdateSegmentVersionGeometry)
	r.Post("/api/v1/segments/{id}/versions/revisions/{revision_id}/rollback", h.RollbackSegmentVersionRevision)
	shutdown.Shutdown(time.Millisecond)
	t.Cleanup(shutdown.Reset)

	ownerID, adminID := insertTestUser(t, pool), insertTestUser(t, pool)
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by = $1`, ownerID) })
	insertActivePrivacyZone(t, pool, ownerID, "POINT(8 49)", 100)
	segmentID := insertTestSegment(t, pool, ownerID, TestSegmentOpts{Track: "LINESTRING(8.1 49.1, 8.101 49.101)"})
	path := "/api/v1/segments/" + segmentID

	request := func(step, method, target, body, userID string, isAdmin bool, wantStatus int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req = req.WithContext(withUserAndAdmin(req.Context(), userID, isAdmin))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != wantStatus {
			t.Fatalf("%s: status = %d, want %d; body: %s", step, rec.Code, wantStatus, rec.Body.String())
		}
		var answer map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		return answer
	}
	ask := func(step, method, target, body string, wantStatus int) map[string]any {
		t.Helper()
		refused := request(step, method, target, body, ownerID, false, http.StatusConflict)
		if refused["code"] != "segment_publish_privacy_confirmation_required" {
			t.Fatalf("%s: code = %v", step, refused["code"])
		}
		confirmed := strings.TrimSuffix(body, "}") + `,"privacy_zone_confirmed":true}`
		return request(step+" confirmed", method, target, confirmed, ownerID, false, wantStatus)
	}
	validity := func(from, until string) string {
		return `{"operation_id":"` + uuid.NewString() + `","valid_from_at":` + from + `,"valid_until_at":` + until + `}`
	}
	geometry := func(track string) string {
		return `{"operation_id":"` + uuid.NewString() + `","equivalence_decision":"new_group","recalculate":true,"track_geojson":{"type":"LineString","coordinates":` + track + `}}`
	}
	first := segmentCurrentVersionID(t, pool, segmentID)
	ask("course", http.MethodPatch, path+"/versions/"+first+"/geometry", geometry(`[[8,49],[8.001,49.001]]`), http.StatusOK)
	second := segmentCurrentVersionID(t, pool, segmentID)
	moved := request("course outside", http.MethodPatch, path+"/versions/"+second+"/geometry", geometry(`[[8.1,49.1],[8.102,49.102]]`), ownerID, false, http.StatusOK)
	revisionID, _ := moved["id"].(string)
	ask("undo", http.MethodPost, path+"/versions/revisions/"+revisionID+"/rollback", `{"reason":"undo"}`, http.StatusOK)

	request("course outside again", http.MethodPatch, path+"/versions/"+second+"/geometry", geometry(`[[8.1,49.1],[8.103,49.103]]`), ownerID, false, http.StatusOK)
	later := `"` + time.Now().Add(48*time.Hour).UTC().Format(time.RFC3339) + `"`
	request("start later", http.MethodPatch, path+"/versions/"+segmentCurrentVersionID(t, pool, segmentID)+"/validity", validity(later, "null"), ownerID, false, http.StatusOK)
	var from time.Time
	if err := pool.QueryRow(t.Context(), `SELECT valid_from_at FROM segment_versions WHERE id = $1`, second).Scan(&from); err != nil {
		t.Fatalf("load start of the version: %v", err)
	}
	ask("validity", http.MethodPatch, path+"/versions/"+second+"/validity", validity(`"`+from.Format(time.RFC3339Nano)+`"`, later), http.StatusOK)

	request("withdraw", http.MethodPut, path, `{"visibility":"private"}`, ownerID, false, http.StatusOK)
	scope, err := h.DB.CreateObjectAccessScope(t.Context(), model.ObjectAccessScopeInput{
		OwnerUserID: ownerID, CreatedBy: ownerID, ScopeKind: "manual",
		Grants: []model.ObjectAccessGrantInput{{PrincipalKind: "user", PrincipalUserID: &adminID}},
	})
	if err != nil {
		t.Fatalf("CreateObjectAccessScope: %v", err)
	}
	share := `{"visibility":"shared","access_scope_id":"` + scope.ID + `"}`
	request("share as admin", http.MethodPut, path, share, adminID, true, http.StatusForbidden)
	ask("share", http.MethodPut, path, share, http.StatusOK)
}

func TestUpdateSegmentReturnsValidationErrorForIneligiblePredicate_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Put("/api/v1/segments/{id}", h.UpdateSegment)

	userID := insertTestUser(t, pool)
	segID := insertTestSegment(t, pool, userID, TestSegmentOpts{SegmentType: "wassersport"})
	body := `{"allowed_predicates":[{"sport":"diving"}]}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/segments/"+segID, bytes.NewReader([]byte(body)))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body: %s", rec.Code, rec.Body.String())
	}
}

func TestUpdateSegmentRejectsTypeChangeWithExistingIneligiblePredicate_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Put("/api/v1/segments/{id}", h.UpdateSegment)

	userID := insertTestUser(t, pool)
	segID := insertTestSegment(t, pool, userID, TestSegmentOpts{SegmentType: "standard"})
	if _, err := pool.Exec(context.Background(), `
		UPDATE segments
		SET sport_group = 'bike',
		    allowed_predicates = '[{"sport":"cycling","sub_type":"mountain"}]'::jsonb
		WHERE id = $1`, segID); err != nil {
		t.Fatalf("seed segment predicates: %v", err)
	}

	body := `{"segment_type":"wintersport"}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/segments/"+segID, bytes.NewReader([]byte(body)))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body: %s", rec.Code, rec.Body.String())
	}
}

func TestSegmentsHandlerParityExplicitQueryParsing(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Get("/api/v1/segments", h.ListSegments)

	userID := insertTestUser(t, pool)
	segID := insertTestSegment(t, pool, userID, TestSegmentOpts{SegmentType: "standard"})
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, segID)
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/segments?segment_types=standard,trail&limit=-1&include_geojson=true&completed_only=false&bbox=-1,-1,2,2&sac_scale=T1&mtb_scale=S1&surface=Asphalt&visibility=public", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var resp model.ListSegmentsResult
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.Segments == nil {
		t.Fatalf("segments = nil, want response envelope with slice")
	}
	if resp.HasMore {
		t.Fatalf("has_more = true, want false for limit=-1")
	}
}

func TestNewSegmentsArePrivateAndListedForTheirCreator(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Get("/api/v1/segments", h.ListSegments)
	r.Post("/api/v1/segments", h.CreateSegment)
	shutdown.Shutdown(time.Millisecond)
	t.Cleanup(shutdown.Reset)

	userID := insertTestUser(t, pool)
	otherID := insertTestUser(t, pool)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by = $1`, userID)
	})
	list := func(viewerID, query string) []model.Segment {
		t.Helper()
		rec := performSegmentRequest(t, r, http.MethodGet, "/api/v1/segments?limit=-1&course_kinds=line,checkpoint_sequence&"+query, "", viewerID)
		var result model.ListSegmentsResult
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("list status = %d, error = %v", rec.Code, err)
		}
		return result.Segments
	}

	for name, geometry := range map[string]string{
		"line": `"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[8,49],[8.001,49.001]]}"`,
		"checkpoints": `"course_kind":"checkpoint_sequence","controls":[
			{"sequence_index":0,"role":"start","primitive":"point","geometry_shape":"point","geometry":{"type":"Point","coordinates":[8,49]},"hit_radius_m":30,"required":true},
			{"sequence_index":1,"role":"finish","primitive":"point","geometry_shape":"point","geometry":{"type":"Point","coordinates":[8.02,49.02]},"hit_radius_m":30,"required":true}
		]`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments", `{"name":"default `+name+`",`+geometry+`}`, userID)
			if rec.Code != http.StatusCreated {
				t.Fatalf("create status = %d; body: %s", rec.Code, rec.Body.String())
			}
			var segment model.Segment
			if err := json.Unmarshal(rec.Body.Bytes(), &segment); err != nil {
				t.Fatal(err)
			}
			if segment.Visibility != "private" {
				t.Errorf("visibility = %q, want private", segment.Visibility)
			}
			if !segmentListContains(list(userID, "ridden_or_own=true"), segment.ID) {
				t.Error("the creator does not see the new segment before the first ride")
			}
			if segmentListContains(list(userID, "completed_only=true"), segment.ID) {
				t.Error("completed_only lists a segment without efforts")
			}
			if segmentListContains(list(otherID, "ridden_or_own=true"), segment.ID) {
				t.Error("another account sees the private segment")
			}
		})
	}
}

func TestSegmentSharedVisibilityHandlersEnforceAccessScope(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Get("/api/v1/segments", h.ListSegments)
	r.Post("/api/v1/segments", h.CreateSegment)
	r.Get("/api/v1/segments/{id}", h.GetSegment)
	r.Get("/api/v1/segments/{id}/favorite", h.GetSegmentFavoriteStatus)
	r.Get("/api/v1/segments/{id}/performances", h.GetSegmentPerformances)
	r.Get("/api/v1/segments/{id}/export", h.ExportSegment)
	r.Post("/api/v1/segments/export", h.ExportSegments)
	shutdown.Shutdown(time.Millisecond)
	t.Cleanup(shutdown.Reset)

	ownerID := insertTestUser(t, pool)
	viewerID := insertTestUser(t, pool)
	strangerID := insertTestUser(t, pool)
	scope, err := h.DB.CreateObjectAccessScope(context.Background(), routeObjectAccessScopeInput(ownerID, viewerID))
	if err != nil {
		t.Fatalf("CreateObjectAccessScope: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM segments WHERE access_scope_id = $1`, scope.ID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM object_access_scopes WHERE id = $1`, scope.ID)
	})

	createBody := `{
		"name":"shared-segment",
		"sport_group":"bike",
		"segment_type":"standard",
		"visibility":"shared",
		"access_scope_id":"` + scope.ID + `",
		"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0,0],[1,1]]}"
	}`
	rec := performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments", createBody, ownerID)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body: %s", rec.Code, rec.Body.String())
	}
	var seg model.Segment
	if err := json.Unmarshal(rec.Body.Bytes(), &seg); err != nil {
		t.Fatalf("unmarshal create response: %v", err)
	}

	rec = performSegmentRequest(t, r, http.MethodGet, "/api/v1/segments?visibility=shared&limit=-1", "", viewerID)
	if rec.Code != http.StatusOK {
		t.Fatalf("shared list status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var list model.ListSegmentsResult
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("unmarshal list response: %v", err)
	}
	if !segmentListContains(list.Segments, seg.ID) {
		t.Fatalf("shared list did not include granted segment %s", seg.ID)
	}

	for _, target := range []string{
		"/api/v1/segments/" + seg.ID,
		"/api/v1/segments/" + seg.ID + "/favorite",
		"/api/v1/segments/" + seg.ID + "/performances",
		"/api/v1/segments/" + seg.ID + "/export?format=geojson",
	} {
		rec = performSegmentRequest(t, r, http.MethodGet, target, "", viewerID)
		if rec.Code != http.StatusOK {
			t.Fatalf("viewer GET %s status = %d, want 200; body: %s", target, rec.Code, rec.Body.String())
		}
		rec = performSegmentRequest(t, r, http.MethodGet, target, "", strangerID)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("stranger GET %s status = %d, want 404; body: %s", target, rec.Code, rec.Body.String())
		}
	}

	exportBody := `{"ids":["` + seg.ID + `"],"format":"geojson"}`
	rec = performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments/export", exportBody, viewerID)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer bulk export status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	if got := zipEntryCount(t, rec.Body.Bytes()); got != 1 {
		t.Fatalf("viewer bulk export entries = %d, want 1", got)
	}
	rec = performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments/export", exportBody, strangerID)
	if rec.Code != http.StatusOK {
		t.Fatalf("stranger bulk export status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	if got := zipEntryCount(t, rec.Body.Bytes()); got != 0 {
		t.Fatalf("stranger bulk export entries = %d, want 0", got)
	}
}

func TestSegmentSharedVisibilityRejectsInvalidAccessScopePairs(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/api/v1/segments", h.CreateSegment)
	r.Put("/api/v1/segments/{id}", h.UpdateSegment)
	shutdown.Shutdown(time.Millisecond)
	t.Cleanup(shutdown.Reset)

	ownerID := insertTestUser(t, pool)
	viewerID := insertTestUser(t, pool)
	scope, err := h.DB.CreateObjectAccessScope(context.Background(), routeObjectAccessScopeInput(ownerID, viewerID))
	if err != nil {
		t.Fatalf("CreateObjectAccessScope: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM segments WHERE access_scope_id = $1`, scope.ID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM object_access_scopes WHERE id = $1`, scope.ID)
	})

	base := `"name":"invalid-share","sport_group":"bike","segment_type":"standard","geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0,0],[1,1]]}"`
	for _, body := range []string{
		`{` + base + `,"visibility":"shared"}`,
		`{` + base + `,"visibility":"private","access_scope_id":"` + scope.ID + `"}`,
		`{` + base + `,"visibility":"public","access_scope_id":"` + scope.ID + `"}`,
	} {
		rec := performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments", body, ownerID)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("create status = %d, want 422; body: %s", rec.Code, rec.Body.String())
		}
	}

	segID := insertTestSegment(t, pool, ownerID, TestSegmentOpts{})
	rec := performSegmentRequest(t, r, http.MethodPut, "/api/v1/segments/"+segID, `{"visibility":"shared"}`, ownerID)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("update shared without scope status = %d, want 422; body: %s", rec.Code, rec.Body.String())
	}
	rec = performSegmentRequest(t, r, http.MethodPut, "/api/v1/segments/"+segID, `{"access_scope_id":"`+scope.ID+`"}`, ownerID)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("update public with scope status = %d, want 422; body: %s", rec.Code, rec.Body.String())
	}
}

func TestSegmentsHandlerLapForcesFlatElevationKind(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/api/v1/segments", h.CreateSegment)
	r.Put("/api/v1/segments/{id}", h.UpdateSegment)

	userID := insertTestUser(t, pool)
	body := `{
		"name":"lap-elevation",
		"sport_group":"bike",
		"segment_type":"lap",
		"climb_type":"bergauf",
		"elevation_kind":"uphill",
		"geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0,0],[0.001,0],[0,0]]}"
	}`
	rec := performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments", body, userID)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body: %s", rec.Code, rec.Body.String())
	}
	var seg model.Segment
	if err := json.Unmarshal(rec.Body.Bytes(), &seg); err != nil {
		t.Fatalf("unmarshal create response: %v", err)
	}
	if seg.ElevationKind != "flat" {
		t.Fatalf("created elevation_kind = %s, want flat", seg.ElevationKind)
	}
	if seg.ClimbType == nil || *seg.ClimbType != "standard" {
		t.Fatalf("created climb_type = %#v, want standard", seg.ClimbType)
	}

	rec = performSegmentRequest(t, r, http.MethodPut, "/api/v1/segments/"+seg.ID, `{"climb_type":"bergab","elevation_kind":"downhill"}`, userID)
	if rec.Code != http.StatusOK {
		t.Fatalf("update status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &seg); err != nil {
		t.Fatalf("unmarshal update response: %v", err)
	}
	if seg.ElevationKind != "flat" {
		t.Fatalf("updated elevation_kind = %s, want flat", seg.ElevationKind)
	}
	if seg.ClimbType == nil || *seg.ClimbType != "standard" {
		t.Fatalf("updated climb_type = %#v, want standard", seg.ClimbType)
	}
}

func TestSegmentsHandlerLegacyClimbTypeMapsToElevationKind(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/api/v1/segments", h.CreateSegment)
	r.Put("/api/v1/segments/{id}", h.UpdateSegment)

	userID := insertTestUser(t, pool)
	for _, tc := range []struct {
		climb string
		want  string
	}{
		{"standard", "flat"},
		{"bergauf", "uphill"},
		{"bergfahrt", "uphill"},
		{"bergab", "downhill"},
		{"talfahrt", "downhill"},
	} {
		t.Run("create_"+tc.climb, func(t *testing.T) {
			body := `{"name":"legacy-map","sport_group":"bike","segment_type":"standard","climb_type":"` + tc.climb + `","geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0,0],[1,1]]}"}`
			rec := performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments", body, userID)
			if rec.Code != http.StatusCreated {
				t.Fatalf("status = %d, want 201; body: %s", rec.Code, rec.Body.String())
			}
			var seg model.Segment
			if err := json.Unmarshal(rec.Body.Bytes(), &seg); err != nil {
				t.Fatalf("unmarshal response: %v", err)
			}
			if seg.ElevationKind != tc.want {
				t.Fatalf("elevation_kind = %s, want %s", seg.ElevationKind, tc.want)
			}
		})
	}

	seed := `{"name":"legacy-update","sport_group":"bike","segment_type":"standard","geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0,0],[1,1]]}"}`
	rec := performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments", seed, userID)
	if rec.Code != http.StatusCreated {
		t.Fatalf("seed status = %d, want 201; body: %s", rec.Code, rec.Body.String())
	}
	var seg model.Segment
	if err := json.Unmarshal(rec.Body.Bytes(), &seg); err != nil {
		t.Fatalf("unmarshal seed response: %v", err)
	}
	rec = performSegmentRequest(t, r, http.MethodPut, "/api/v1/segments/"+seg.ID, `{"climb_type":"bergfahrt"}`, userID)
	if rec.Code != http.StatusOK {
		t.Fatalf("update status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &seg); err != nil {
		t.Fatalf("unmarshal update response: %v", err)
	}
	if seg.ElevationKind != "uphill" {
		t.Fatalf("updated elevation_kind = %s, want uphill", seg.ElevationKind)
	}
}

func TestSegmentsHandlerRejectsRouteStyleElevationKinds(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Get("/api/v1/segments", h.ListSegments)
	r.Post("/api/v1/segments", h.CreateSegment)
	r.Put("/api/v1/segments/{id}", h.UpdateSegment)

	userID := insertTestUser(t, pool)
	for _, invalid := range []string{"rolling", "mountainous", "variable", "steep"} {
		t.Run("create_"+invalid, func(t *testing.T) {
			body := `{"name":"invalid-elevation","sport_group":"bike","segment_type":"standard","elevation_kind":"` + invalid + `","geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0,0],[1,1]]}"}`
			rec := performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments", body, userID)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body: %s", rec.Code, rec.Body.String())
			}
		})
		t.Run("list_"+invalid, func(t *testing.T) {
			rec := performSegmentRequest(t, r, http.MethodGet, "/api/v1/segments?elevation_kind="+invalid, "", userID)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body: %s", rec.Code, rec.Body.String())
			}
		})
	}

	segID := insertTestSegment(t, pool, userID, TestSegmentOpts{})
	rec := performSegmentRequest(t, r, http.MethodPut, "/api/v1/segments/"+segID, `{"elevation_kind":"variable"}`, userID)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("update status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
}

func TestSegmentsHandlerUpdatePreservesElevationKindWhenOmitted(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Post("/api/v1/segments", h.CreateSegment)
	r.Put("/api/v1/segments/{id}", h.UpdateSegment)

	userID := insertTestUser(t, pool)
	body := `{"name":"hilly-preserve","sport_group":"bike","segment_type":"standard","elevation_kind":"hilly","geojson_track":"{\"type\":\"LineString\",\"coordinates\":[[0,0],[1,1]]}"}`
	rec := performSegmentRequest(t, r, http.MethodPost, "/api/v1/segments", body, userID)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body: %s", rec.Code, rec.Body.String())
	}
	var seg model.Segment
	if err := json.Unmarshal(rec.Body.Bytes(), &seg); err != nil {
		t.Fatalf("unmarshal create response: %v", err)
	}
	rec = performSegmentRequest(t, r, http.MethodPut, "/api/v1/segments/"+seg.ID, `{"description":"still hilly"}`, userID)
	if rec.Code != http.StatusOK {
		t.Fatalf("update status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &seg); err != nil {
		t.Fatalf("unmarshal update response: %v", err)
	}
	if seg.ElevationKind != "hilly" {
		t.Fatalf("elevation_kind = %s, want hilly", seg.ElevationKind)
	}
}

func TestSegmentsHandlerRejectsInvalidElevationKindQuery(t *testing.T) {
	h := &Handler{}
	r := chi.NewRouter()
	r.Get("/api/v1/segments", h.ListSegments)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/segments?elevation_kind=rolling", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), "00000000-0000-0000-0000-000000000001", false))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
}

func TestSubTypeResponsesAreDeterministic(t *testing.T) {
	got := subTypeResponses(sport.SportDef{
		SportType: "test",
		SubTypes: map[string]sport.SubTypeDef{
			"z_last":  {SubType: "z_last", LabelDE: "Z"},
			"a_first": {SubType: "a_first", LabelDE: "A"},
		},
	})
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2", len(got))
	}
	if got[0].SubType != "a_first" || got[1].SubType != "z_last" {
		t.Fatalf("subtype order = %#v, want sorted by sub_type", got)
	}
}

func segmentListContains(segments []model.Segment, id string) bool {
	for _, segment := range segments {
		if segment.ID == id {
			return true
		}
	}
	return false
}

func zipEntryCount(t *testing.T, raw []byte) int {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("open zip response: %v", err)
	}
	return len(reader.File)
}

func performSegmentRequest(t *testing.T, r http.Handler, method, target, body, userID string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body == "" {
		reader = bytes.NewReader(nil)
	} else {
		reader = bytes.NewReader([]byte(body))
	}
	req := httptest.NewRequest(method, target, reader)
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// Once a new zone hides a segment, every address answers other accounts as if
// the segment did not exist. An admin still sees it, but not why it is private.
func TestSegmentHiddenByPrivacyZoneIsGoneForOthers(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	r := chi.NewRouter()
	r.Get("/api/v1/segments", h.ListSegments)
	r.Get("/api/v1/segments/{id}", h.GetSegment)
	r.Get("/api/v1/segments/{id}/leaderboard", h.GetSegmentLeaderboard)
	r.Get("/api/v1/segments/{id}/export", h.ExportSegment)
	r.Post("/api/v1/segments/export", h.ExportSegments)
	ownerID, strangerID, adminID := insertTestUser(t, pool), insertTestUser(t, pool), insertTestUser(t, pool)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by = $1`, ownerID)
	})
	segment, err := h.DB.CreateSegment(t.Context(), ownerID, &model.SegmentCreate{
		Name: "zone-hidden", SportGroup: "bike", SegmentType: "standard", Visibility: "public",
		GeoJSONTrack: `{"type":"LineString","coordinates":[[7,47],[7.001,47.001]]}`,
	})
	if err != nil {
		t.Fatalf("CreateSegment: %v", err)
	}
	request := func(viewerID string, isAdmin bool, method, target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req.WithContext(withUserAndAdmin(req.Context(), viewerID, isAdmin)))
		return rec
	}
	check := func(step, viewerID string, isAdmin, visible, marked bool) {
		t.Helper()
		one := "/api/v1/segments/" + segment.ID
		for _, target := range []string{one, one + "/leaderboard", one + "/export?format=geojson"} {
			rec := request(viewerID, isAdmin, http.MethodGet, target, "")
			want := http.StatusNotFound
			if visible {
				want = http.StatusOK
			}
			if rec.Code != want {
				t.Errorf("%s: GET %s = %d, want %d", step, target, rec.Code, want)
			}
			if got := strings.Contains(rec.Body.String(), "zone_hidden_at"); got != (marked && target == one) {
				t.Errorf("%s: GET %s tells about the zone: %t", step, target, got)
			}
		}
		rec := request(viewerID, isAdmin, http.MethodGet, "/api/v1/segments?limit=-1&name=zone-hidden", "")
		var list model.ListSegmentsResult
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
			t.Fatalf("%s: list: %v", step, err)
		}
		if got := segmentListContains(list.Segments, segment.ID); got != visible {
			t.Errorf("%s: listed = %t, want %t", step, got, visible)
		}
		if got := strings.Contains(rec.Body.String(), "zone_hidden_at"); got != marked {
			t.Errorf("%s: list tells about the zone: %t", step, got)
		}
		rec = request(viewerID, isAdmin, http.MethodPost, "/api/v1/segments/export", `{"ids":["`+segment.ID+`"],"format":"geojson"}`)
		archive, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
		if err != nil {
			t.Fatalf("%s: export: %v", step, err)
		}
		if got := len(archive.File) > 0; got != visible {
			t.Errorf("%s: exported = %t, want %t", step, got, visible)
		}
	}
	check("before, other account", strangerID, false, true, false)
	if _, hidden, err := h.DB.CreatePrivacyZone(t.Context(), ownerID, "Zone", 47, 7, 50, model.DefaultPrivacyZoneColor, "circle", nil); err != nil || len(hidden) != 1 {
		t.Fatalf("CreatePrivacyZone = %v, %v", hidden, err)
	}
	check("after, other account", strangerID, false, false, false)
	check("after, admin", adminID, true, true, false)
	check("after, owner", ownerID, false, true, true)
}

func insertActivePrivacyZone(t *testing.T, pool *pgxpool.Pool, userID, centerWKT string, radiusM int) string {
	t.Helper()
	var id string
	err := pool.QueryRow(context.Background(), `
		INSERT INTO user_privacy_zones (user_id, name, center, radius_m, is_active, zone_type)
		VALUES ($1, 'source publish confirmation', ST_GeomFromText($2, 4326), $3, true, 'circle')
		RETURNING id
	`, userID, centerWKT, radiusM).Scan(&id)
	if err != nil {
		t.Fatalf("insert privacy zone: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM user_privacy_zones WHERE id = $1`, id)
	})
	return id
}

func assertSourceActivityPublishConfirmationStored(t *testing.T, pool *pgxpool.Pool, segmentID, userID string) {
	t.Helper()
	var confirmedBy, confirmedVersionID, activeVersionID *string
	if err := pool.QueryRow(context.Background(), `
		SELECT c.confirmed_by::text, c.segment_version_id::text, sv.id::text
		FROM segments s
		LEFT JOIN segment_zone_confirmations c ON c.segment_id = s.id
		JOIN LATERAL (
			SELECT id
			FROM segment_versions
			WHERE segment_id = s.id
			  AND validity_basis <> 'rollback_retired'
			  AND (valid_from_at IS NULL OR valid_from_at <= NOW())
			  AND (valid_until_at IS NULL OR NOW() < valid_until_at)
			ORDER BY COALESCE(valid_from_at, '-infinity'::timestamptz) DESC, version_number DESC
			LIMIT 1
		) sv ON true
		WHERE s.id = $1
	`, segmentID).Scan(&confirmedBy, &confirmedVersionID, &activeVersionID); err != nil {
		t.Fatalf("load segment privacy zone confirmation: %v", err)
	}
	if confirmedBy == nil || *confirmedBy != userID {
		t.Fatalf("confirmed_by = %v, want %s", confirmedBy, userID)
	}
	if *confirmedVersionID != *activeVersionID {
		t.Fatalf("confirmed version = %s, active version = %s", *confirmedVersionID, *activeVersionID)
	}
}

func TestSubTypeResponsesUseTaxonomyOrder(t *testing.T) {
	cycling, ok := sport.GetSportDef("cycling")
	if !ok {
		t.Fatal("missing cycling sport definition")
	}
	got := subTypeResponses(cycling)
	want := []string{"road", "mountain", "downhill", "recumbent", "cyclocross", "hand_cycling", "track_cycling", "indoor_cycling", "spin", "gravel_cycling", "unicycling", "mixed_surface", "bmx"}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d", len(got), len(want))
	}
	for i, wantSubType := range want {
		if got[i].SubType != wantSubType {
			t.Fatalf("subtype[%d] = %q, want taxonomy order %q", i, got[i].SubType, wantSubType)
		}
	}
}

// TestGetSegment_IncludeGeoJSON_FlagControlsResponseField verifies that the
// include_geojson query parameter controls whether TrackGeoJSON is populated
// in the GetSegment response.
//
//   - Without the flag → TrackGeoJSON is nil (field omitted from JSON).
//   - With include_geojson=true → TrackGeoJSON contains a GeoJSON LineString.
//
// Requires DB. The test inserts a segment with a known track geometry so that
// the GeoJSON content can be asserted on.
func TestGetSegment_IncludeGeoJSON_FlagControlsResponseField(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)

	r := chi.NewRouter()
	r.Get("/api/v1/segments/{id}", h.GetSegment)

	userID := insertTestUser(t, pool)
	segID := insertTestSegment(t, pool, userID, TestSegmentOpts{
		Track: "LINESTRING(10.0 47.0, 10.1 47.1)",
	})

	t.Run("without_flag_track_geojson_is_nil", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/segments/"+segID, nil)
		req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
		}
		var seg model.Segment
		if err := json.Unmarshal(rec.Body.Bytes(), &seg); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		if seg.TrackGeoJSON != nil {
			t.Errorf("TrackGeoJSON = %q, want nil when include_geojson not set", *seg.TrackGeoJSON)
		}
	})

	t.Run("with_flag_track_geojson_is_linestring", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/segments/"+segID+"?include_geojson=true", nil)
		req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
		}
		var seg model.Segment
		if err := json.Unmarshal(rec.Body.Bytes(), &seg); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		if seg.TrackGeoJSON == nil {
			t.Fatal("TrackGeoJSON is nil, want GeoJSON LineString string")
		}
		if !strings.Contains(*seg.TrackGeoJSON, `"LineString"`) {
			t.Errorf("TrackGeoJSON = %q, want string containing \"LineString\"", *seg.TrackGeoJSON)
		}
	})
}

func TestNormalizeSurfaceLabel(t *testing.T) {
	cases := []struct {
		input, want string
	}{
		{"", ""},
		{"Asphalt", "Asphalt"},
		{"Pflaster", "Pflaster"},
		{"Schotter", "Schotter (grob)"}, // historic: promoted to grob
		{"Schotter (fein)", "Schotter (fein)"},
		{"Schotter (grob)", "Schotter (grob)"},
		{"Erde", "Naturweg"}, // historic
		{"Naturweg", "Naturweg"},
		{"Naturweg (fest)", "Naturweg (fest)"}, // user-only sub-type: pass through
		{"Holz", "Holz"},
		{"Sportbelag", "Sportbelag"},
		{"Schnee", "Schnee"},
		{"Wechselnd", "Wechselnd"},  // editor-only: pass through
		{"   Asphalt  ", "Asphalt"}, // trim whitespace
		{"Unbekannt", "Unbekannt"},
		{"NonsenseValue", "NonsenseValue"}, // unknown stays raw (UI falls back)
	}
	for _, c := range cases {
		got := normalizeSurfaceLabel(c.input)
		if got != c.want {
			t.Errorf("normalizeSurfaceLabel(%q) = %q, want %q", c.input, got, c.want)
		}
	}
}
