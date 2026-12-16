package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestFusionMerge_AuditFailureRollsBackResult(t *testing.T) {
	ctx := t.Context()
	pool := fusionTestPool(t)
	user := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	a := insertMinimalActivity(t, h.DB, user)
	b := insertMinimalActivity(t, h.DB, user)
	tx := &mockTx{
		shouldFail:  sqlContains("insert into activity_edits"),
		injectedErr: errors.New("audit unavailable"),
	}
	h.TxFactory = func(ctx context.Context) (pgx.Tx, error) {
		var err error
		tx.Tx, err = pool.Begin(ctx)
		return tx, err
	}
	body := mustJSON(FusionMergeRequest{Sources: []string{a, b}, FieldMap: map[string]string{"hr": b}})
	req := httptest.NewRequestWithContext(withUserAndAdmin(ctx, user, false),
		http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(body))
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, req)
	tx.requireClosed(t)
	if !tx.tripped.Load() || rr.Code != http.StatusInternalServerError || !strings.Contains(rr.Body.String(), "audit record insert") {
		t.Fatalf("audit failure returned %d %s", rr.Code, rr.Body.String())
	}
	var retained, unexpected int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE id IN ($2, $3) AND parent_id IS NULL),
		       count(*) FILTER (WHERE id NOT IN ($2, $3))
		FROM activities WHERE user_id = $1`, user, a, b).Scan(&retained, &unexpected); err != nil {
		t.Fatal(err)
	}
	if retained != 2 || unexpected != 0 {
		t.Fatalf("retained %d visible sources and %d unexpected activities", retained, unexpected)
	}
}
