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
		{"shape before lookup", FusionMergeRequest{Sources: []string{missing}, FieldMap: fields},
			http.StatusBadRequest, "at least 2 sources required"},
		{"conflicting tag choices before lookup", FusionMergeRequest{Sources: []string{a, missing}, FieldMap: fields, TagsMerge: true, TagsSource: &a},
			http.StatusBadRequest, "tags_merge and tags_source are mutually exclusive"},
		{"missing activity before field check", FusionMergeRequest{Sources: []string{a, missing}, FieldMap: map[string]string{"unknown": a}},
			http.StatusNotFound, "activity " + missing + " not found"},
		{"ownership before field check", FusionMergeRequest{Sources: []string{a, other}, FieldMap: map[string]string{"unknown": a}},
			http.StatusForbidden, "not your activity"},
		{"unlisted stream source", FusionMergeRequest{Sources: sources, FieldMap: map[string]string{"hr": other}},
			http.StatusBadRequest, "source " + other + " not in sources list"},
		{"non-GPS stitching", FusionMergeRequest{Sources: sources, FieldMap: map[string]string{"hr": "fuse"}},
			http.StatusBadRequest, "fuse only allowed for gps field"},
		{"unlisted tags", FusionMergeRequest{Sources: sources, FieldMap: fields, TagsSource: &other},
			http.StatusBadRequest, "tags_source not in sources list"},
		{"unlisted title", FusionMergeRequest{Sources: sources, FieldMap: fields, TitleSource: &other},
			http.StatusBadRequest, "title_source not in sources list"},
		{"unlisted gear", FusionMergeRequest{Sources: sources, FieldMap: fields, GearSource: &other},
			http.StatusBadRequest, "gear_source not in sources list"},
		{"unknown group", FusionMergeRequest{Sources: sources, FieldMap: fields, GroupID: &missing},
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
