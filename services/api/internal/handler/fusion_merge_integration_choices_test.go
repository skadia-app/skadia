package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TestFusionMerge_TitleSourceFailureRollsBackTX covers two sub-cases for
// TitleSource failure semantics:
//
//  1. missing_source_errors_out: TitleSource ID is not in the Sources list
//     → applyFusionTxExtras returns a fatal error → 5xx + TX rollback.
//     (In practice the handler validates Sources before reaching applyFusionTxExtras;
//     this exercises the guard inside applyFusionTxExtras itself via a crafted
//     activities map that omits the TitleSource.)
//
//  2. nil_title_warns_continues: TitleSource is in Sources but its title is NULL
//     → non-fatal warn → 201 + merged activity exists, no rollback.
func TestFusionMerge_TitleSourceFailureRollsBackTX(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	t.Run("nil_title_warns_continues", func(t *testing.T) {
		userID := insertTestUser(t, pool)

		// Both activities have NULL title (insertMinimalActivity default).
		// actA = metadata source (Sources[0], wins tie-break in pickRichestSource).
		// actB = TitleSource — has NULL title.
		// The metadataSource optimisation skips TitleSource when it equals the
		// metadata source, so we use actB (non-metadata) as TitleSource.
		actA := insertMinimalActivity(t, db, userID)
		actB := insertMinimalActivity(t, db, userID)

		h := &Handler{DB: db}
		titleSrc := actB
		reqBody := mustJSON(FusionMergeRequest{
			Sources:     []string{actA, actB},
			FieldMap:    map[string]string{"hr": actA},
			TitleSource: &titleSrc,
		})
		r := httptest.NewRequest(http.MethodPost, "/fusion-merge", strings.NewReader(reqBody))
		r = r.WithContext(context.WithValue(r.Context(), middleware.UserIDKey, userID))
		rr := httptest.NewRecorder()
		h.FusionMerge(rr, r)

		if rr.Code != http.StatusCreated {
			t.Errorf("nil-title TitleSource: expected 201, got %d: %s", rr.Code, rr.Body.String())
		}

		// Verify merged activity membership was persisted (no rollback).
		var newCount int
		_ = pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM activity_fusion_memberships WHERE merged_id IN (SELECT id FROM activities WHERE user_id = $1 AND id NOT IN ($2, $3))`,
			userID, actA, actB,
		).Scan(&newCount)
		if newCount == 0 {
			t.Error("nil-title TitleSource: expected merged activity memberships, found none")
		}

		// R2-21 regression: nil-title path must surface a title-related warning so
		// the caller knows the merged activity retained the metadata-source title.
		var resp struct {
			ID       string   `json:"id"`
			Warnings []string `json:"warnings"`
		}
		if err := json.NewDecoder(strings.NewReader(rr.Body.String())).Decode(&resp); err != nil {
			t.Fatalf("nil-title TitleSource: decode response: %v", err)
		}
		titleWarnFound := false
		for _, w := range resp.Warnings {
			if strings.Contains(w, "title") {
				titleWarnFound = true
				break
			}
		}
		if !titleWarnFound {
			t.Errorf("nil-title TitleSource: expected title-related warning in response, got warnings: %v", resp.Warnings)
		}
	})

	t.Run("missing_source_errors_out", func(t *testing.T) {
		// Directly invoke applyFusionTxExtras with a TitleSource that is not
		// present in the activities map — this is the fatal path.
		userID := insertTestUser(t, pool)
		actA := insertMinimalActivity(t, db, userID)
		actB := insertMinimalActivity(t, db, userID)

		// Build a minimal activities map that intentionally omits actB.
		missingID := actB
		activities := map[string]*model.Activity{
			actA: {ID: actA},
			// actB intentionally absent
		}

		h := &Handler{DB: db}

		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx: %v", err)
		}
		defer tx.Rollback(ctx) //nolint:errcheck

		p := fusionFinalizeParams{
			merged:           &model.Activity{ID: actA},
			metadataSourceID: actA,
			userID:           userID,
			allSourceIDs:     []string{actA, actB},
			activities:       activities,
			titleSource:      &missingID,
			auditData:        []byte(`{}`),
		}
		_, _, applyErr := h.applyFusionTxExtras(ctx, tx, p)
		if applyErr == nil {
			t.Error("missing TitleSource in activities map: expected fatal error, got nil")
		}
	})
}

// ─── Finding R2-2: fusionMergeActivityTags inner-loop warnings ────────────────

// TestFusionMergeActivityTags_InsertFailureReturnsWarning verifies that when the
// inner-loop tag-INSERT inside fusionMergeActivityTags fails, the function returns
// a non-empty warnings slice (not just slog-only) and no fatal error.
func TestFusionMergeActivityTags_InsertFailureReturnsWarning(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	// Create activities and a tag on the source.
	sourceAct := insertMinimalActivity(t, db, userID)
	targetAct := insertMinimalActivity(t, db, userID)

	tagID := uuid.New().String()
	if _, err := pool.Exec(ctx,
		`INSERT INTO tags (id, user_id, name, color, activity_count) VALUES ($1, $2, 'test-warn-tag', '#ffffff', 0)`,
		tagID, userID,
	); err != nil {
		t.Fatalf("insert tag: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM tags WHERE id = $1", tagID) //nolint:errcheck
	})
	if _, err := pool.Exec(ctx,
		`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'test')`,
		sourceAct, tagID,
	); err != nil {
		t.Fatalf("assign tag to source: %v", err)
	}

	// Wrap in a real tx and inject a mockTx that fails on the activity_tags INSERT.
	realTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer realTx.Rollback(ctx) //nolint:errcheck

	injectedErr := fmt.Errorf("injected: activity_tags insert failure")
	mt := &mockTx{
		Tx:          realTx,
		shouldFail:  sqlContains("insert into activity_tags"),
		injectedErr: injectedErr,
	}

	warns, err := fusionMergeActivityTags(ctx, mt, targetAct, sourceAct)
	if err != nil {
		t.Fatalf("fusionMergeActivityTags returned fatal error: %v", err)
	}
	if len(warns) == 0 {
		t.Error("expected non-empty warnings after tag INSERT failure, got none")
	}
	found := false
	for _, w := range warns {
		if strings.Contains(strings.ToLower(w), "tag") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected tag-related warning, got: %v", warns)
	}
}

// TestFusionMerge_GearCopyFailureReturnsWarning verifies that a non-fatal gear
// copy failure produces a warning string in fusionMergeResponse.Warnings.
// It calls applyFusionTxExtras directly via a mockTx that injects a failure on
// the gear UPDATE, avoiding the complexity of the full HTTP handler path.
func TestFusionMerge_GearCopyFailureReturnsWarning(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)

	// actA = merged target (metadata source), actB = gear source.
	actA := insertMinimalActivity(t, db, userID)
	actB := insertMinimalActivity(t, db, userID)

	// Give actB a primary gear assignment so copyGearIfPresent attempts the
	// aga upsert on the merged activity (which the mock tx below fails).
	gearID := uuid.New().String()
	if _, err := pool.Exec(ctx,
		`INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $2, 'test-gear', 'bike', 'bike')`,
		gearID, userID,
	); err != nil {
		t.Fatalf("insert gear: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), "DELETE FROM gear WHERE id = $1", gearID) //nolint:errcheck
	})
	if _, err := pool.Exec(ctx, `
		INSERT INTO activity_gear_assignments
			(id, user_id, activity_id, gear_id, role_key, source, quantity)
		VALUES (gen_random_uuid(), $1, $2, $3, 'primary', 'test', 1)
	`, userID, actB, gearID); err != nil {
		t.Fatalf("set gear on actB via aga: %v", err)
	}

	// Load activities to populate the map (mirrors what loadAndVerifyActivities does).
	mergedAct, err := db.GetActivity(ctx, actA)
	if err != nil || mergedAct == nil {
		t.Fatalf("get actA: %v", err)
	}
	srcAct, err := db.GetActivity(ctx, actB)
	if err != nil || srcAct == nil {
		t.Fatalf("get actB: %v", err)
	}

	h := &Handler{DB: db}

	// Wrap in a transaction; inject a mockTx that fails on the gear UPDATE.
	injectedErr := fmt.Errorf("injected: gear update failure")
	realTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer realTx.Rollback(ctx) //nolint:errcheck

	// copyGearIfPresent now writes activity_gear_assignments via an
	// INSERT … ON CONFLICT upsert. Match on the aga INSERT to inject failure.
	mt := &mockTx{
		Tx:          realTx,
		shouldFail:  sqlContains("INSERT INTO activity_gear_assignments"),
		injectedErr: injectedErr,
	}

	gearSrc := actB
	p := fusionFinalizeParams{
		merged:           mergedAct,
		allSourceIDs:     []string{actA, actB},
		activities:       map[string]*model.Activity{actA: mergedAct, actB: srcAct},
		userID:           userID,
		metadataSourceID: actA,
		gearSource:       &gearSrc,
		auditData:        []byte(`{}`),
	}

	warnings, _, applyErr := h.applyFusionTxExtras(ctx, mt, p)
	if applyErr != nil {
		t.Fatalf("applyFusionTxExtras returned fatal error: %v", applyErr)
	}
	if len(warnings) == 0 {
		t.Error("expected warnings to be non-empty after gear copy failure, got none")
	}
	found := false
	for _, w := range warnings {
		if strings.Contains(strings.ToLower(w), "gear") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected a gear-related warning, got: %v", warnings)
	}
}
