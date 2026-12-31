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

func TestRevertFusionPhotoRestoreFailureRollsBack(t *testing.T) {
	ctx := t.Context()
	pool := fusionTestPool(t)
	user := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	merged := insertMinimalActivity(t, h.DB, user)
	source := insertMinimalActivity(t, h.DB, user)
	if _, err := pool.Exec(ctx, `UPDATE activities SET parent_id = $1 WHERE id = $2`, merged, source); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
		VALUES ($1, $2, 'hr', $3)`, merged, source, user); err != nil {
		t.Fatal(err)
	}

	tx := &mockTx{
		shouldFail:  sqlContains("update activity_photos"),
		injectedErr: errors.New("photo restore unavailable"),
	}
	h.TxFactory = func(ctx context.Context) (pgx.Tx, error) {
		var err error
		tx.Tx, err = pool.Begin(ctx)
		return tx, err
	}
	req := httptest.NewRequestWithContext(withUserAndAdmin(ctx, user, false),
		http.MethodPost, "/api/v1/activities/"+merged+"/revert-fusion", nil)
	rr := httptest.NewRecorder()
	h.RevertFusion(rr, injectChiURLParam(req, "id", merged))
	tx.requireClosed(t)
	if !tx.tripped.Load() || rr.Code != http.StatusInternalServerError || !strings.Contains(rr.Body.String(), "failed to delete fusion result") {
		t.Fatalf("photo restore failure returned %d %s", rr.Code, rr.Body.String())
	}

	// Clearing the parent link precedes photo restoration. A retry needs
	// the original link, the membership and the merged row together.
	var intact bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM activity_fusion_memberships m
		JOIN activities source ON source.id = m.source_id AND source.parent_id = m.merged_id
		JOIN activities result ON result.id = m.merged_id
		WHERE m.merged_id = $1 AND m.source_id = $2 AND m.user_id = $3
	)`, merged, source, user).Scan(&intact); err != nil {
		t.Fatal(err)
	}
	if !intact {
		t.Fatal("fusion state changed despite failed photo restoration")
	}
}
