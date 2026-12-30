package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestFusionMergeValidatesOwnedSourcesBeforeStartingTransaction(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	user := insertTestUser(t, pool)
	a := insertMinimalActivity(t, h.DB, user)
	b := insertMinimalActivity(t, h.DB, user)
	other := insertMinimalActivity(t, h.DB, insertTestUser(t, pool))
	missing := uuid.NewString()
	sources := []string{a, b}
	fields := map[string]string{"hr": a}

	for _, tc := range []struct {
		name   string
		body   FusionMergeRequest
		status int
		detail string
	}{
		{"shape before lookup", FusionMergeRequest{Sources: []string{missing}, FieldMap: fields, GroupID: missing},
			http.StatusBadRequest, "at least 2 sources required"},
		{"conflicting tag choices before lookup", FusionMergeRequest{Sources: []string{a, missing}, FieldMap: fields, TagsMerge: true, TagsSource: &a, GroupID: missing},
			http.StatusBadRequest, "tags_merge and tags_source are mutually exclusive"},
		{"missing activity before field check", FusionMergeRequest{Sources: []string{a, missing}, FieldMap: map[string]string{"unknown": a}, GroupID: missing},
			http.StatusNotFound, "activity " + missing + " not found"},
		{"ownership before field check", FusionMergeRequest{Sources: []string{a, other}, FieldMap: map[string]string{"unknown": a}, GroupID: missing},
			http.StatusForbidden, "not your activity"},
		{"unlisted stream source", FusionMergeRequest{Sources: sources, FieldMap: map[string]string{"hr": other}, GroupID: missing},
			http.StatusBadRequest, "source " + other + " not in sources list"},
		{"non-GPS stitching", FusionMergeRequest{Sources: sources, FieldMap: map[string]string{"hr": "fuse"}, GroupID: missing},
			http.StatusBadRequest, "fuse only allowed for gps field"},
		{"unlisted tags", FusionMergeRequest{Sources: sources, FieldMap: fields, TagsSource: &other, GroupID: missing},
			http.StatusBadRequest, "tags_source not in sources list"},
		{"unlisted title", FusionMergeRequest{Sources: sources, FieldMap: fields, TitleSource: &other, GroupID: missing},
			http.StatusBadRequest, "title_source not in sources list"},
		{"unlisted gear", FusionMergeRequest{Sources: sources, FieldMap: fields, GearSource: &other, GroupID: missing},
			http.StatusBadRequest, "gear_source not in sources list"},
		{"unknown group", FusionMergeRequest{Sources: sources, FieldMap: fields, GroupID: missing},
			http.StatusNotFound, "recording group not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.TxFactory = func(context.Context) (pgx.Tx, error) {
				t.Fatal("started a transaction for invalid sources")
				return nil, nil
			}
			req := httptest.NewRequestWithContext(withUserAndAdmin(t.Context(), user, false),
				http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(mustJSON(tc.body)))
			rr := httptest.NewRecorder()
			h.FusionMerge(rr, req)
			var problem model.ProblemDetail
			if err := json.Unmarshal(rr.Body.Bytes(), &problem); err != nil {
				t.Fatal(err)
			}
			if rr.Code != tc.status || problem.Status != tc.status || problem.Detail != tc.detail || problem.Instance != req.URL.Path {
				t.Fatalf("got %d %s, want %d %q", rr.Code, rr.Body.String(), tc.status, tc.detail)
			}
		})
	}
}

// Recordings are fused within a recording group of the account only. Anything
// else is refused and nothing changes.
func TestFusionMergeRefusesWithoutFittingRecordingGroup(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	ctx := t.Context()
	user := insertTestUser(t, pool)
	a := insertMinimalActivity(t, h.DB, user)
	b := insertMinimalActivity(t, h.DB, user)
	outside := insertMinimalActivity(t, h.DB, user)
	group := mergeTestGroup(t, h.DB, user, []string{a, b})
	stranger := insertTestUser(t, pool)
	foreign := mergeTestGroup(t, h.DB, stranger, []string{
		insertMinimalActivity(t, h.DB, stranger), insertMinimalActivity(t, h.DB, stranger),
	})

	stored := func() string {
		t.Helper()
		var state string
		if err := pool.QueryRow(ctx, `SELECT jsonb_build_array(
			(SELECT jsonb_agg(jsonb_build_array(id, parent_id) ORDER BY id) FROM activities WHERE user_id = $1),
			(SELECT jsonb_agg(jsonb_build_array(m.group_id, m.activity_id) ORDER BY m.activity_id)
			   FROM recording_group_members m JOIN recording_groups g ON g.id = m.group_id WHERE g.user_id = $1),
			(SELECT count(*) FROM activity_fusion_memberships WHERE user_id = $1),
			(SELECT count(*) FROM activity_edits WHERE user_id = $1))::text`, user).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := stored()

	body := func(second, groupField string) string {
		return `{"sources":["` + a + `","` + second + `"],"field_map":{"hr":"` + a + `"}` + groupField + `}`
	}
	for _, tc := range []struct {
		name, body string
		status     int
		code       string
	}{
		{"no group field", body(b, ""), http.StatusBadRequest, "fusion_group_required"},
		{"empty group", body(b, `,"group_id":""`), http.StatusBadRequest, "fusion_group_required"},
		{"null group", body(b, `,"group_id":null`), http.StatusBadRequest, "fusion_group_required"},
		{"no group, unknown source", body(uuid.NewString(), ""), http.StatusBadRequest, "fusion_group_required"},
		{"unknown group", body(b, `,"group_id":"`+uuid.NewString()+`"`), http.StatusNotFound, "fusion_source_missing"},
		{"group of another account", body(b, `,"group_id":"`+foreign+`"`), http.StatusForbidden, ""},
		{"source named twice", body(a, `,"group_id":"`+group+`"`), http.StatusBadRequest, ""},
		{"source spelled twice", body(strings.ToUpper(a), `,"group_id":"`+group+`"`), http.StatusBadRequest, ""},
		{"source outside the group", body(outside, `,"group_id":"`+group+`"`), http.StatusBadRequest, "fusion_source_not_member"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(withUserAndAdmin(t.Context(), user, false),
				http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(tc.body))
			rr := httptest.NewRecorder()
			h.FusionMerge(rr, req)
			if rr.Code != tc.status || problemCode(t, rr) != tc.code {
				t.Fatalf("got %d %s, want %d %q", rr.Code, rr.Body, tc.status, tc.code)
			}
			if after := stored(); after != before {
				t.Fatalf("stored state changed:\n before %s\n after  %s", before, after)
			}
		})
	}
}
