package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestUpdateSegmentVersionValidityRequiresBothBoundKeys_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	segmentID := insertTestSegment(t, pool, userID, TestSegmentOpts{})
	versionID := segmentCurrentVersionID(t, pool, segmentID)

	r := chi.NewRouter()
	r.Patch("/api/v1/segments/{id}/versions/{version_id}/validity", h.UpdateSegmentVersionValidity)
	body := `{"operation_id":"missing-until","valid_from_at":null,"recalculate":true}`
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/segments/"+segmentID+"/versions/"+versionID+"/validity", bytes.NewBufferString(body))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body: %s", rec.Code, rec.Body.String())
	}
}

func TestUpdateSegmentVersionValidityRejectsDateOnlyInput_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	segmentID := insertTestSegment(t, pool, userID, TestSegmentOpts{})
	versionID := segmentCurrentVersionID(t, pool, segmentID)

	r := chi.NewRouter()
	r.Patch("/api/v1/segments/{id}/versions/{version_id}/validity", h.UpdateSegmentVersionValidity)
	body := `{"operation_id":"date-only","valid_from_at":"2026-05-20","valid_until_at":null,"recalculate":true}`
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/segments/"+segmentID+"/versions/"+versionID+"/validity", bytes.NewBufferString(body))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body: %s", rec.Code, rec.Body.String())
	}
}

func TestUpdateSegmentVersionValidityCanScheduleAndListRevision_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	segmentID := insertTestSegment(t, pool, userID, TestSegmentOpts{})
	versionID := segmentCurrentVersionID(t, pool, segmentID)

	r := chi.NewRouter()
	r.Patch("/api/v1/segments/{id}/versions/{version_id}/validity", h.UpdateSegmentVersionValidity)
	r.Get("/api/v1/segments/{id}/versions/revisions", h.ListSegmentVersionRevisions)
	r.Get("/api/v1/segments/{id}/versions/revisions/{revision_id}", h.GetSegmentVersionRevision)
	body := `{"operation_id":"validity-handler-ok","valid_from_at":null,"valid_until_at":null}`
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/segments/"+segmentID+"/versions/"+versionID+"/validity", bytes.NewBufferString(body))
	req = req.WithContext(withUserAndAdmin(req.Context(), userID, false))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", rec.Code, rec.Body.String())
	}
	var revision struct {
		ID                 string  `json:"id"`
		Operation          string  `json:"operation"`
		RecalculationRunID *string `json:"recalculation_run_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &revision); err != nil {
		t.Fatalf("decode revision: %v", err)
	}
	if revision.ID == "" || revision.Operation != "validity_update" || revision.RecalculationRunID == nil {
		t.Fatalf("revision response = %#v, want validity revision with recalculation run", revision)
	}

	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/segments/"+segmentID+"/versions/revisions", nil)
	listReq = listReq.WithContext(withUserAndAdmin(listReq.Context(), userID, false))
	listRec := httptest.NewRecorder()
	r.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200; body: %s", listRec.Code, listRec.Body.String())
	}
	var listBody struct {
		Revisions []struct {
			ID           string `json:"id"`
			HasSnapshots bool   `json:"has_snapshots"`
		} `json:"revisions"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listBody); err != nil {
		t.Fatalf("decode revision list: %v", err)
	}
	if len(listBody.Revisions) != 1 || listBody.Revisions[0].ID != revision.ID || !listBody.Revisions[0].HasSnapshots {
		t.Fatalf("revision list = %#v, want summary for created revision", listBody)
	}

	detailReq := httptest.NewRequest(http.MethodGet, "/api/v1/segments/"+segmentID+"/versions/revisions/"+revision.ID, nil)
	detailReq = detailReq.WithContext(withUserAndAdmin(detailReq.Context(), userID, false))
	detailRec := httptest.NewRecorder()
	r.ServeHTTP(detailRec, detailReq)
	if detailRec.Code != http.StatusOK {
		t.Fatalf("detail status = %d, want 200; body: %s", detailRec.Code, detailRec.Body.String())
	}
	if !bytes.Contains(detailRec.Body.Bytes(), []byte("before_snapshot")) || !bytes.Contains(detailRec.Body.Bytes(), []byte("after_snapshot")) {
		t.Fatalf("detail response missing snapshots: %s", detailRec.Body.String())
	}
}

// Revisions stored by the former rollback of a revision stay readable.
func TestSegmentVersionRevisionNamesRevertedRevision_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	segmentID := insertTestSegment(t, pool, userID, TestSegmentOpts{})
	reverted, err := h.DB.UpdateSegmentVersionValidity(t.Context(), segmentID, segmentCurrentVersionID(t, pool, segmentID), userID, false,
		model.SegmentVersionValidityUpdate{OperationID: "reverted-" + segmentID, Recalculate: true})
	if err != nil {
		t.Fatalf("UpdateSegmentVersionValidity: %v", err)
	}
	var rollbackID string
	if err := pool.QueryRow(t.Context(), `
		INSERT INTO segment_version_revisions (
			segment_id, actor_user_id, operation, snapshot_schema_key, snapshot_schema_version,
			before_snapshot, after_snapshot, before_snapshot_sha256, after_snapshot_sha256, rollback_of_revision_id
		)
		SELECT segment_id, actor_user_id, 'rollback_revision', snapshot_schema_key, snapshot_schema_version,
		       after_snapshot, before_snapshot, after_snapshot_sha256, before_snapshot_sha256, id
		FROM segment_version_revisions
		WHERE id = $1
		RETURNING id`, reverted.ID).Scan(&rollbackID); err != nil {
		t.Fatalf("insert rollback revision: %v", err)
	}

	r := chi.NewRouter()
	r.Get("/api/v1/segments/{id}/versions/revisions", h.ListSegmentVersionRevisions)
	r.Get("/api/v1/segments/{id}/versions/revisions/{revision_id}", h.GetSegmentVersionRevision)
	for _, path := range []string{"", "/" + rollbackID} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/segments/"+segmentID+"/versions/revisions"+path, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req.WithContext(withUserAndAdmin(req.Context(), userID, false)))
		if want := `"rollback_of_revision_id":"` + reverted.ID + `"`; rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("GET revisions%s = %d, want %s in %s", path, rec.Code, want, rec.Body.String())
		}
	}
}

func TestUpdateSegmentVersionValidityRequiresOwnerOrAdmin_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	ownerID := insertTestUser(t, pool)
	otherID := insertTestUser(t, pool)
	segmentID := insertTestSegment(t, pool, ownerID, TestSegmentOpts{})
	versionID := segmentCurrentVersionID(t, pool, segmentID)

	r := chi.NewRouter()
	r.Patch("/api/v1/segments/{id}/versions/{version_id}/validity", h.UpdateSegmentVersionValidity)
	r.Get("/api/v1/segments/{id}/versions/revisions", h.ListSegmentVersionRevisions)
	for _, tc := range []struct{ method, path, body, want string }{
		{http.MethodPatch, "/" + versionID + "/validity",
			`{"operation_id":"not-owner","valid_from_at":null,"valid_until_at":null,"recalculate":true}`, "only the owner may show a segment"},
		// Reading the history is not a step that shows the segment to more people.
		{http.MethodGet, "/revisions", "", "not authorized"},
	} {
		req := httptest.NewRequest(tc.method, "/api/v1/segments/"+segmentID+"/versions"+tc.path, strings.NewReader(tc.body))
		req = req.WithContext(withUserAndAdmin(req.Context(), otherID, false))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%s %s = %d %s, want 403 %q", tc.method, tc.path, rec.Code, rec.Body.String(), tc.want)
		}
	}
}

func segmentCurrentVersionID(t *testing.T, pool *pgxpool.Pool, segmentID string) string {
	t.Helper()
	var versionID string
	if err := pool.QueryRow(context.Background(), `
		SELECT id
		FROM segment_versions
		WHERE segment_id = $1
		ORDER BY version_number DESC
		LIMIT 1
	`, segmentID).Scan(&versionID); err != nil {
		t.Fatalf("load segment version: %v", err)
	}
	return versionID
}

func TestSegmentVersionsVisibilityAndFields(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	owner, viewer, stranger := insertTestUser(t, pool), insertTestUser(t, pool), insertTestUser(t, pool)
	id := insertTestSegment(t, pool, owner, TestSegmentOpts{})
	version := segmentCurrentVersionID(t, pool, id)
	r := chi.NewRouter()
	r.Get("/api/v1/segments/{id}/versions", h.GetSegmentVersions)
	get := func(user string, admin bool, query string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/segments/"+id+"/versions"+query, nil)
		if user != "" {
			req = req.WithContext(withUserAndAdmin(req.Context(), user, admin))
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("versions for %q (admin %t, %q): %d, want %d: %s", user, admin, query, rec.Code, want, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	body := get("", false, "", http.StatusOK)
	get(stranger, false, "", http.StatusOK)
	var response struct {
		ReferenceVersionID string                          `json:"reference_version_id"`
		Versions           []map[string]any                `json:"versions"`
		Sports             []model.SegmentLeaderboardSport `json:"sports"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&response); err != nil || response.Sports == nil || len(response.Sports) != 0 || len(response.Versions) != 1 || response.ReferenceVersionID != version {
		t.Fatalf("public periods: %s, %v", body, err)
	}
	row := response.Versions[0]
	group, _ := row["leaderboard_group_id"].(string)
	_, from := row["valid_from_at"]
	_, until := row["valid_until_at"]
	if len(row) != 6 || row["id"] != version || row["is_current"] != true || row["position"] != float64(1) || group == "" || !from || !until {
		t.Fatalf("unexpected public fields: %v", row)
	}
	effort := insertTestEffort(t, pool, id, viewer, true)
	if _, err := pool.Exec(t.Context(), `UPDATE segment_efforts SET in_leaderboard=true, in_privacy_zone=true WHERE id=$1`, effort); err != nil {
		t.Fatal(err)
	}
	if got := get(viewer, false, "", http.StatusOK); !bytes.Contains(got, []byte(`"own":{"forward":0,"reverse":1}`)) {
		t.Fatalf("own directions: %s", got)
	}
	for _, other := range []string{"", owner, stranger} {
		if got := get(other, false, "", http.StatusOK); !bytes.Contains(got, []byte(`"sports":[]`)) {
			t.Fatalf("other viewer: %s", got)
		}
	}
	if _, err := pool.Exec(t.Context(), `UPDATE segments SET visibility='private' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	get("", false, "", http.StatusNotFound)
	get(stranger, false, "", http.StatusNotFound)
	get(owner, false, "", http.StatusOK)
	get(stranger, true, "", http.StatusOK)

	input := routeObjectAccessScopeInput(owner, viewer)
	linkHash := hashObjectAccessLinkToken("period-link")
	input.Grants = append(input.Grants, model.ObjectAccessGrantInput{PrincipalKind: "link_token", LinkTokenHash: &linkHash, Permission: "view"})
	scope, err := h.DB.CreateObjectAccessScope(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE segments SET visibility='shared', access_scope_id=$2 WHERE id=$1`, id, scope.ID); err != nil {
		t.Fatal(err)
	}
	get(viewer, false, "", http.StatusOK)
	get(stranger, false, "", http.StatusNotFound)
	get("", false, "?link_token=wrong", http.StatusNotFound)
	get("", false, "?link_token=period-link", http.StatusOK)
	if _, err := pool.Exec(t.Context(), `UPDATE segment_versions SET validity_basis='rollback_retired' WHERE id=$1`, version); err != nil {
		t.Fatal(err)
	}
	if got := get(owner, false, "", http.StatusOK); string(bytes.TrimSpace(got)) != `{"versions":[],"sports":[]}` {
		t.Fatalf("retired version: %s", got)
	}
}
