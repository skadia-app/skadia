package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestSegmentVersionRevisionsListAndGet_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID := insertTestUser(t, pool)
	segmentID := insertTestSegment(t, pool, userID, TestSegmentOpts{})

	comparable := false
	if _, err := h.DB.UpdateSegment(t.Context(), segmentID, userID, false, &model.SegmentUpdate{
		State: segmentStateForTest(t, h, segmentID, userID),
		VersionChange: &model.SegmentVersionChange{
			Kind:         model.SegmentVersionChangeChangedSince,
			ValidFromDay: time.Now().UTC().Format(time.DateOnly),
			TimeZone:     "UTC",
			Comparable:   &comparable,
		},
	}); err != nil {
		t.Fatalf("UpdateSegment changed_since: %v", err)
	}

	r := chi.NewRouter()
	r.Get("/api/v1/segments/{id}/versions/revisions", h.ListSegmentVersionRevisions)
	r.Get("/api/v1/segments/{id}/versions/revisions/{revision_id}", h.GetSegmentVersionRevision)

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
			Operation    string `json:"operation"`
			HasSnapshots bool   `json:"has_snapshots"`
		} `json:"revisions"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listBody); err != nil {
		t.Fatalf("decode revision list: %v", err)
	}
	if len(listBody.Revisions) != 1 || listBody.Revisions[0].ID == "" || listBody.Revisions[0].Operation != "manual_new_version" || !listBody.Revisions[0].HasSnapshots {
		t.Fatalf("revision list = %#v, want summary for created revision", listBody)
	}

	detailReq := httptest.NewRequest(http.MethodGet, "/api/v1/segments/"+segmentID+"/versions/revisions/"+listBody.Revisions[0].ID, nil)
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
	comparable := false
	if _, err := h.DB.UpdateSegment(t.Context(), segmentID, userID, false, &model.SegmentUpdate{
		State: segmentStateForTest(t, h, segmentID, userID),
		VersionChange: &model.SegmentVersionChange{
			Kind:         model.SegmentVersionChangeChangedSince,
			ValidFromDay: time.Now().UTC().Format(time.DateOnly),
			TimeZone:     "UTC",
			Comparable:   &comparable,
		},
	}); err != nil {
		t.Fatalf("UpdateSegment changed_since: %v", err)
	}
	var revertedID string
	if err := pool.QueryRow(t.Context(), `
		SELECT id FROM segment_version_revisions
		WHERE segment_id = $1
		ORDER BY created_at DESC LIMIT 1
	`, segmentID).Scan(&revertedID); err != nil {
		t.Fatalf("load revision id: %v", err)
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
		RETURNING id`, revertedID).Scan(&rollbackID); err != nil {
		t.Fatalf("insert rollback revision: %v", err)
	}

	r := chi.NewRouter()
	r.Get("/api/v1/segments/{id}/versions/revisions", h.ListSegmentVersionRevisions)
	r.Get("/api/v1/segments/{id}/versions/revisions/{revision_id}", h.GetSegmentVersionRevision)
	for _, path := range []string{"", "/" + rollbackID} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/segments/"+segmentID+"/versions/revisions"+path, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req.WithContext(withUserAndAdmin(req.Context(), userID, false)))
		if want := `"rollback_of_revision_id":"` + revertedID + `"`; rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("GET revisions%s = %d, want %s in %s", path, rec.Code, want, rec.Body.String())
		}
	}
}

func TestSegmentVersionRevisionsRequiresOwnerOrAdmin_DB(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	ownerID := insertTestUser(t, pool)
	otherID := insertTestUser(t, pool)
	segmentID := insertTestSegment(t, pool, ownerID, TestSegmentOpts{})

	r := chi.NewRouter()
	r.Get("/api/v1/segments/{id}/versions/revisions", h.ListSegmentVersionRevisions)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/segments/"+segmentID+"/versions/revisions", nil)
	req = req.WithContext(withUserAndAdmin(req.Context(), otherID, false))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "not authorized") {
		t.Errorf("GET /revisions = %d %s, want 403 %q", rec.Code, rec.Body.String(), "not authorized")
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
	distance, ok := row["distance_m"].(float64)
	if !ok || distance <= 0 || len(row) != 9 || row["id"] != version || row["is_current"] != true || row["position"] != float64(1) ||
		row["comparable_with_previous"] != false || row["reversed"] != false || group == "" || !from || !until {
		t.Fatalf("unexpected public fields: %v", row)
	}
	const geometry = "?include=geometry"
	get("", false, geometry, http.StatusForbidden)
	get(stranger, false, geometry, http.StatusForbidden)
	for _, user := range []string{owner, stranger} {
		admin := user != owner
		if bytes.Contains(get(user, admin, "", 200), []byte("track_geojson")) {
			t.Fatal("unexpected geometry")
		}
		if !bytes.Contains(get(user, admin, geometry, 200), []byte("track_geojson")) {
			t.Fatal("missing geometry")
		}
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
	get(viewer, false, geometry, http.StatusForbidden)
	get("", false, geometry+"&link_token=period-link", http.StatusForbidden)
	get(stranger, false, "", http.StatusNotFound)
	get("", false, "?link_token=wrong", http.StatusNotFound)
	get("", false, "?link_token=period-link", http.StatusOK)
	if _, err := pool.Exec(t.Context(), `UPDATE segment_versions SET validity_basis='rollback_retired' WHERE id=$1`, version); err != nil {
		t.Fatal(err)
	}
	var retired model.SegmentVersions
	if got := get(owner, false, "", http.StatusOK); json.Unmarshal(got, &retired) != nil || retired.State == "" || len(retired.Versions) != 0 || len(retired.Sports) != 0 || retired.ReferenceVersionID != "" {
		t.Fatalf("retired version: %s", got)
	}
}
