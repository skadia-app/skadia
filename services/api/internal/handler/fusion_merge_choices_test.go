package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

func TestFusionMergeTagChoices(t *testing.T) {
	pool := fusionTestPool(t)
	user := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	meta := insertMinimalActivity(t, h.DB, user)
	other := insertMinimalActivity(t, h.DB, user)
	for _, tc := range []struct {
		name   string
		source *string
		union  bool
		want   []string
	}{
		{"default", nil, false, []string{"alpha"}},
		{"selected", &other, false, []string{"beta"}},
		{"union", nil, true, []string{"alpha", "beta"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx) //nolint:errcheck
			for id, name := range map[string]string{meta: "alpha", other: "beta"} {
				if _, err := tx.Exec(ctx, `
					WITH tag AS (
						INSERT INTO tags (user_id, name, color, activity_count)
						VALUES ($1, $2, '#ffffff', 1) RETURNING id
					)
					INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
					SELECT $3, id, 'test' FROM tag`, user, name, id); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, `UPDATE activities SET tags = ARRAY[$2::text] WHERE id = $1`, id, name); err != nil {
					t.Fatal(err)
				}
			}
			merged, err := createMergedActivity(ctx, tx, &model.Activity{ID: meta})
			if err != nil {
				t.Fatal(err)
			}
			warnings, err := h.applyFusionSelections(ctx, tx, fusionFinalizeParams{
				merged: merged, metadataSourceID: meta, allSourceIDs: []string{meta, other},
				tagsSource: tc.source, tagsMerge: tc.union,
			})
			if err != nil || len(warnings) != 0 {
				t.Fatalf("applying tags returned %v, %v", warnings, err)
			}
			var cached, linked []string
			var countsOK bool
			if err := tx.QueryRow(ctx, `
				SELECT a.tags, array_agg(t.name ORDER BY t.name), bool_and(t.activity_count = 2)
				FROM activities a JOIN activity_tags atg ON atg.activity_id = a.id
				JOIN tags t ON t.id = atg.tag_id WHERE a.id = $1 GROUP BY a.id`,
				merged.ID).Scan(&cached, &linked, &countsOK); err != nil {
				t.Fatal(err)
			}
			slices.Sort(cached)
			if !countsOK || !slices.Equal(cached, tc.want) || !slices.Equal(linked, tc.want) {
				t.Fatalf("cached %v, linked %v, counts correct %t, want %v", cached, linked, countsOK, tc.want)
			}
		})
	}
}

func insertTestGearForFusion(t *testing.T, h *Handler, userID, name string) string {
	t.Helper()
	gearID := uuid.New().String()
	if _, err := h.DB.Pool.Exec(t.Context(),
		`INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $2, $3, 'bike', 'bike')`,
		gearID, userID, name,
	); err != nil {
		t.Fatalf("insert gear %q: %v", name, err)
	}
	return gearID
}

func assignTestPrimaryGear(t *testing.T, h *Handler, userID, activityID, gearID string) {
	t.Helper()
	if _, err := h.DB.Pool.Exec(t.Context(), `
		INSERT INTO activity_gear_assignments
			(id, user_id, activity_id, gear_id, role_key, source, quantity)
		VALUES (gen_random_uuid(), $1, $2, $3, 'primary', 'user', 1)`,
		userID, activityID, gearID,
	); err != nil {
		t.Fatalf("assign primary gear %s to %s: %v", gearID, activityID, err)
	}
}

func TestFusionMergeGearChoices(t *testing.T) {
	pool := fusionTestPool(t)
	user := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	gearA := insertTestGearForFusion(t, h, user, "Road Bike")
	gearB := insertTestGearForFusion(t, h, user, "Gravel Bike")

	t.Run("selection_matrix", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			metaGear    string
			otherGear   string
			selectMeta  bool
			selectOther bool
			wantGear    string // empty means no primary gear assignment
			wantWarn    bool
		}{
			{"default_from_metadata", gearA, gearB, false, false, gearA, false},
			{"default_metadata_without_gear", "", gearB, false, false, "", false},
			{"explicit_metadata_source", gearA, gearB, true, false, gearA, false},
			{"explicit_metadata_source_without_gear", "", gearB, true, false, "", false},
			{"explicit_other_source", gearA, gearB, false, true, gearB, false},
			{"explicit_other_without_gear_retains_metadata", gearA, "", false, true, gearA, true},
			{"explicit_other_and_metadata_without_gear", "", "", false, true, "", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := t.Context()
				meta := insertMinimalActivity(t, h.DB, user)
				other := insertMinimalActivity(t, h.DB, user)

				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx) //nolint:errcheck

				for id, gid := range map[string]string{meta: tc.metaGear, other: tc.otherGear} {
					if gid == "" {
						continue
					}
					if _, err := tx.Exec(ctx, `
						INSERT INTO activity_gear_assignments
							(id, user_id, activity_id, gear_id, role_key, source, quantity)
						VALUES (gen_random_uuid(), $1, $2, $3, 'primary', 'user', 1)`,
						user, id, gid,
					); err != nil {
						t.Fatalf("insert source gear: %v", err)
					}
				}

				merged, err := createMergedActivity(ctx, tx, &model.Activity{ID: meta})
				if err != nil {
					t.Fatal(err)
				}
				var gearSource *string
				if tc.selectMeta {
					gearSource = &meta
				} else if tc.selectOther {
					gearSource = &other
				}
				// Leave GearID nil in p.activities to also verify applyFusionGear reads
				// the authoritative in-transaction assignment rather than stale pre-tx structs.
				warnings, err := h.applyFusionSelections(ctx, tx, fusionFinalizeParams{
					merged:           merged,
					metadataSourceID: meta,
					allSourceIDs:     []string{meta, other},
					activities: map[string]*model.Activity{
						meta:  {ID: meta},
						other: {ID: other},
					},
					gearSource: gearSource,
				})
				if err != nil {
					t.Fatalf("applyFusionSelections returned error: %v", err)
				}
				if tc.wantWarn {
					if len(warnings) != 1 || warnings[0].Code != "gear_missing" {
						t.Fatalf("expected one gear fallback warning, got: %v", warnings)
					}
				} else if len(warnings) != 0 {
					t.Fatalf("applyFusionSelections returned unexpected warnings: %v", warnings)
				}

				var gotGear, gotSource string
				err = tx.QueryRow(ctx, `
					SELECT gear_id::text, source
					FROM activity_gear_assignments
					WHERE activity_id = $1 AND role_key = 'primary'`,
					merged.ID,
				).Scan(&gotGear, &gotSource)
				if tc.wantGear == "" {
					if !errors.Is(err, pgx.ErrNoRows) {
						t.Fatalf("expected no primary gear assignment, got gear=%q source=%q err=%v", gotGear, gotSource, err)
					}
					return
				}
				if err != nil {
					t.Fatalf("query merged primary gear: %v", err)
				}
				if gotGear != tc.wantGear || gotSource != "fusion" {
					t.Fatalf("got gear=%q source=%q, want gear=%q source=%q", gotGear, gotSource, tc.wantGear, "fusion")
				}
			})
		}
	})

	t.Run("missing_gear_source_errors", func(t *testing.T) {
		ctx := t.Context()
		meta := insertMinimalActivity(t, h.DB, user)
		missing := uuid.New().String()

		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx) //nolint:errcheck

		merged, err := createMergedActivity(ctx, tx, &model.Activity{ID: meta})
		if err != nil {
			t.Fatal(err)
		}
		_, err = h.applyFusionSelections(ctx, tx, fusionFinalizeParams{
			merged:           merged,
			metadataSourceID: meta,
			allSourceIDs:     []string{meta},
			activities: map[string]*model.Activity{
				meta: {ID: meta},
			},
			gearSource: &missing,
		})
		if err == nil {
			t.Fatal("expected error for gearSource missing from activities map, got nil")
		}
	})

	t.Run("copy_failure_warns_nonfatal", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			selectMeta bool
		}{
			{"default_metadata_gear", false},
			{"explicit_metadata_gear", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := t.Context()
				meta := insertMinimalActivity(t, h.DB, user)

				realTx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer realTx.Rollback(ctx) //nolint:errcheck

				if _, err := realTx.Exec(ctx, `
					INSERT INTO activity_gear_assignments
						(id, user_id, activity_id, gear_id, role_key, source, quantity)
					VALUES (gen_random_uuid(), $1, $2, $3, 'primary', 'user', 1)`,
					user, meta, gearA,
				); err != nil {
					t.Fatalf("insert meta gear: %v", err)
				}

				merged, err := createMergedActivity(ctx, realTx, &model.Activity{ID: meta})
				if err != nil {
					t.Fatal(err)
				}
				mt := &mockTx{
					Tx:          realTx,
					shouldFail:  sqlContains("INSERT INTO activity_gear_assignments"),
					injectedErr: errors.New("injected gear insert failure"),
				}
				var gearSource *string
				if tc.selectMeta {
					gearSource = &meta
				}
				warnings, err := h.applyFusionSelections(ctx, mt, fusionFinalizeParams{
					merged:           merged,
					metadataSourceID: meta,
					allSourceIDs:     []string{meta},
					activities: map[string]*model.Activity{
						meta: {ID: meta},
					},
					gearSource: gearSource,
				})
				if err != nil {
					t.Fatalf("expected non-fatal warning on gear copy failure, got error: %v", err)
				}
				if !mt.tripped.Load() {
					t.Fatal("expected mockTx to intercept activity_gear_assignments insert")
				}
				found := false
				for _, w := range warnings {
					if w.Code == "gear_not_copied" {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("expected gear warning, got: %v", warnings)
				}
			})
		}
	})

	t.Run("copy_failure_savepoint_keeps_tx_usable", func(t *testing.T) {
		ctx := t.Context()
		meta := insertMinimalActivity(t, h.DB, user)

		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx) //nolint:errcheck

		merged, err := createMergedActivity(ctx, tx, &model.Activity{ID: meta})
		if err != nil {
			t.Fatal(err)
		}
		// A nonexistent gear UUID triggers a real PostgreSQL error inside
		// SetPrimaryGearForActivityTx. The savepoint must roll back cleanly so
		// subsequent SQL in the same transaction does not hit SQLSTATE 25P02.
		nonexistentGear := uuid.New().String()
		warning := h.copyGearIfPresent(ctx, tx, merged.ID, meta, &nonexistentGear)
		if warning == nil || warning.Code != "gear_not_copied" {
			t.Fatalf("expected gear warning on real DB failure, got %v", warning)
		}
		var one int
		if err := tx.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil || one != 1 {
			t.Fatalf("transaction aborted after copyGearIfPresent error: one=%d err=%v", one, err)
		}
	})
}

func TestFusionMerge_GearSourceHTTP(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)

	for _, tc := range []struct {
		name        string
		metaHasGear bool
		otherGear   bool
		selectMeta  bool
		selectOther bool
		wantMeta    bool
		wantOther   bool
		wantWarn    bool
	}{
		{"explicit_metadata_source", true, true, true, false, true, false, false},
		{"omitted_defaults_to_metadata", true, true, false, false, true, false, false},
		{"explicit_other_source", true, true, false, true, false, true, false},
		{"explicit_other_when_metadata_has_no_gear", false, true, false, true, false, true, false},
		{"explicit_other_without_gear_retains_metadata", true, false, false, true, true, false, true},
		{"omitted_when_metadata_has_no_gear", false, true, false, false, false, false, false},
		{"explicit_metadata_when_metadata_has_no_gear", false, true, true, false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			user := insertTestUser(t, pool)
			// Register after insertTestUser so LIFO cleanup drains post-commit
			// goroutines before user/activity rows are deleted and pool closes.
			t.Cleanup(shutdown.Reset)

			gearA := insertTestGearForFusion(t, h, user, "Road Bike")
			gearB := insertTestGearForFusion(t, h, user, "Gravel Bike")

			meta := insertMinimalActivity(t, h.DB, user)
			other := insertMinimalActivity(t, h.DB, user)

			// Ensure meta wins pickRichestSource even when other has gear and meta does not.
			if _, err := pool.Exec(ctx,
				`UPDATE activities SET title = 'Morning Ride', description = 'Primary recording' WHERE id = $1`,
				meta,
			); err != nil {
				t.Fatalf("enrich meta activity: %v", err)
			}
			if tc.metaHasGear {
				assignTestPrimaryGear(t, h, user, meta, gearA)
			}
			if tc.otherGear {
				assignTestPrimaryGear(t, h, user, other, gearB)
			}

			var gearSource *string
			if tc.selectMeta {
				gearSource = &meta
			} else if tc.selectOther {
				gearSource = &other
			}
			body := mustJSON(FusionMergeRequest{
				Sources:    []string{meta, other},
				FieldMap:   map[string]string{"hr": meta},
				GearSource: gearSource,
			})
			req := httptest.NewRequestWithContext(withUserAndAdmin(ctx, user, false),
				http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(body))
			rr := httptest.NewRecorder()
			h.FusionMerge(rr, req)

			if rr.Code != http.StatusCreated {
				t.Fatalf("FusionMerge returned %d: %s", rr.Code, rr.Body.String())
			}
			var resp fusionMergeResponse
			if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if tc.wantWarn {
				if len(resp.Warnings) != 1 || !strings.Contains(strings.ToLower(resp.Warnings[0]), "gear") ||
					len(resp.WarningDetails) != 1 || resp.WarningDetails[0].Code != "gear_missing" || resp.WarningDetails[0].Message != resp.Warnings[0] {
					t.Fatalf("expected one gear fallback warning, got: %+v", resp)
				}
			} else if len(resp.Warnings) != 0 {
				t.Fatalf("unexpected warnings: %v", resp.Warnings)
			}

			merged, err := h.DB.GetActivity(ctx, resp.ID)
			if err != nil || merged == nil {
				t.Fatalf("GetActivity(%s): merged=%v err=%v", resp.ID, merged, err)
			}

			wantGear := ""
			if tc.wantMeta {
				wantGear = gearA
			} else if tc.wantOther {
				wantGear = gearB
			}

			if wantGear == "" {
				if merged.GearID != nil {
					t.Fatalf("expected merged GearID nil, got %q", *merged.GearID)
				}
				return
			}
			if merged.GearID == nil || *merged.GearID != wantGear {
				got := "<nil>"
				if merged.GearID != nil {
					got = *merged.GearID
				}
				t.Fatalf("merged GearID = %s, want %s", got, wantGear)
			}

			var agaSource string
			if err := pool.QueryRow(ctx, `
				SELECT source FROM activity_gear_assignments
				WHERE activity_id = $1 AND role_key = 'primary' AND gear_id = $2`,
				resp.ID, wantGear,
			).Scan(&agaSource); err != nil {
				t.Fatalf("query merged activity_gear_assignments: %v", err)
			}
			if agaSource != "fusion" {
				t.Fatalf("activity_gear_assignments.source = %q, want %q", agaSource, "fusion")
			}
		})
	}
}

// Release the ordinary gear edit at the start of the real Fusion row-lock
// statement. The two transactions overlap, but the result does not depend on
// goroutine scheduling or on how long PostgreSQL would wait for a row lock.
type fusionGearEditBarrierTx struct {
	pgx.Tx
	edit            pgx.Tx
	editCommitted   bool
	groupLockIssued bool
}

func (tx *fusionGearEditBarrierTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "FROM recording_groups") && strings.HasSuffix(sql, "FOR NO KEY UPDATE") {
		tx.groupLockIssued = true
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

func (tx *fusionGearEditBarrierTx) releaseEditAtMemberLock(ctx context.Context, sql string) error {
	if tx.editCommitted || !strings.HasSuffix(sql, "FOR UPDATE OF a NOWAIT") {
		return nil
	}
	if !tx.groupLockIssued {
		return errors.New("activity lock preceded the recording group lock statement")
	}
	if err := tx.edit.Commit(ctx); err != nil {
		return err
	}
	tx.editCommitted = true
	return nil
}

func (tx *fusionGearEditBarrierTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.HasSuffix(sql, "FOR UPDATE OF g NOWAIT") {
		tx.groupLockIssued = true
	}
	if err := tx.releaseEditAtMemberLock(ctx, sql); err != nil {
		return nil, err
	}
	return tx.Tx.Query(ctx, sql, args...)
}

func (tx *fusionGearEditBarrierTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := tx.releaseEditAtMemberLock(ctx, sql); err != nil {
		return pgconn.CommandTag{}, err
	}
	return tx.Tx.Exec(ctx, sql, args...)
}

func TestFusionMerge_CopiesCommittedConcurrentPrimaryGearEdit(t *testing.T) {
	pool := fusionTestPool(t)
	for _, tc := range []struct {
		name                    string
		grouped, adHocWithGroup bool
	}{{"ad_hoc", false, false}, {"grouped", true, false}, {"ad_hoc_with_source_group", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHandler(t, pool)
			user := insertTestUser(t, pool)
			t.Cleanup(shutdown.Reset)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()

			meta := insertMinimalActivity(t, h.DB, user)
			other := insertMinimalActivity(t, h.DB, user)
			oldGear := insertTestGearForFusion(t, h, user, "Road Bike")
			newGear := insertTestGearForFusion(t, h, user, "Gravel Bike")
			assignTestPrimaryGear(t, h, user, meta, oldGear)
			input := FusionMergeRequest{Sources: []string{meta, other}, FieldMap: map[string]string{"hr": meta}}
			var peerID, oldGroupID string
			if tc.grouped {
				groupID := insertTestFusionGearGroup(t, h, user, meta, other)
				input.GroupID = &groupID
			} else if tc.adHocWithGroup {
				peerID = insertMinimalActivity(t, h.DB, user)
				oldGroupID = insertTestFusionGearGroup(t, h, user, meta, peerID)
			}
			merge := func() *httptest.ResponseRecorder {
				req := httptest.NewRequestWithContext(withUserAndAdmin(ctx, user, false),
					http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(mustJSON(input)))
				rr := httptest.NewRecorder()
				h.FusionMerge(rr, req)
				return rr
			}

			assertBusy := func(wantDetail string, activityCount int) {
				t.Helper()
				rr := merge()
				if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), wantDetail) || !strings.Contains(rr.Body.String(), `"code":"fusion_busy"`) {
					t.Fatalf("Fusion with a busy recording: got %d %s", rr.Code, rr.Body.String())
				}
				var count int
				if err := pool.QueryRow(ctx, `SELECT count(*) FROM activities WHERE user_id = $1`, user).Scan(&count); err != nil || count != activityCount {
					t.Fatalf("busy Fusion left unexpected activities: got %d, want %d; err=%v", count, activityCount, err)
				}
			}
			if tc.adHocWithGroup {
				// Group cleanup touches this unselected peer. It must not be
				// omitted from the early activity lock fence.
				peerEdit, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer peerEdit.Rollback(ctx) //nolint:errcheck
				if _, err := peerEdit.Exec(ctx, `SELECT id FROM activities WHERE id = $1 AND user_id = $2 FOR UPDATE`, peerID, user); err != nil {
					t.Fatal(err)
				}
				assertBusy("group or activity is being updated", 3)
				if err := peerEdit.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}

			edit, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer edit.Rollback(ctx) //nolint:errcheck
			// Use the same assignment function as a normal activity edit.
			// Releasing its savepoint leaves the source locked until commit.
			if _, err := database.SetUserPrimaryGearTx(ctx, edit, user, newGear, []string{meta}); err != nil {
				t.Fatalf("edit primary gear: %v", err)
			}
			if tc.grouped {
				assertBusy("member is being updated", 2)
			}

			var barrier *fusionGearEditBarrierTx
			h.TxFactory = func(ctx context.Context) (pgx.Tx, error) {
				tx, err := pool.Begin(ctx)
				if err != nil {
					return nil, err
				}
				barrier = &fusionGearEditBarrierTx{Tx: tx, edit: edit}
				return barrier, nil
			}
			rr := merge()
			if rr.Code != http.StatusCreated || barrier == nil || !barrier.editCommitted {
				t.Fatalf("gear edit and Fusion did not both commit: %d %s", rr.Code, rr.Body.String())
			}
			var resp fusionMergeResponse
			if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if len(resp.Warnings) != 0 {
				t.Fatalf("unexpected merge warnings: %v", resp.Warnings)
			}
			for _, want := range []struct{ activity, source string }{{meta, "user"}, {resp.ID, "fusion"}} {
				var gear, source string
				if err := pool.QueryRow(ctx, `SELECT gear_id::text, source FROM activity_gear_assignments
					WHERE activity_id = $1 AND user_id = $2 AND role_key = 'primary'`, want.activity, user).Scan(&gear, &source); err != nil {
					t.Fatal(err)
				}
				if gear != newGear || source != want.source {
					t.Fatalf("primary assignment for %s: got (%s, %s), want (%s, %s)", want.activity, gear, source, newGear, want.source)
				}
			}
			if tc.adHocWithGroup {
				var dissolved bool
				if err := pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM recording_groups WHERE id = $1 AND user_id = $2)`, oldGroupID, user).Scan(&dissolved); err != nil || !dissolved {
					t.Fatalf("ad-hoc Fusion did not dissolve the old two-member group: dissolved=%t err=%v", dissolved, err)
				}
			}
		})
	}
}

func insertTestFusionGearGroup(t *testing.T, h *Handler, user, meta, other string) string {
	t.Helper()
	var groupID string
	if err := h.DB.Pool.QueryRow(t.Context(), `
		INSERT INTO recording_groups (user_id, primary_activity_id)
		VALUES ($1, $2) RETURNING id::text`,
		user, meta,
	).Scan(&groupID); err != nil {
		t.Fatalf("insert recording group: %v", err)
	}
	if _, err := h.DB.Pool.Exec(t.Context(), `
		INSERT INTO recording_group_members (group_id, activity_id)
		VALUES ($1, $2), ($1, $3)`,
		groupID, meta, other,
	); err != nil {
		t.Fatalf("insert group members: %v", err)
	}
	// Mark secondary as group secondary (matching steady-state group invariant).
	if _, err := h.DB.Pool.Exec(t.Context(), `UPDATE activities SET is_group_secondary = true WHERE id = $1`, other); err != nil {
		t.Fatalf("mark secondary: %v", err)
	}
	return groupID
}

func TestFusionMerge_GearSourceGroupRefreshesGearUsage(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	ctx := t.Context()

	user := insertTestUser(t, pool)
	t.Cleanup(shutdown.Reset)

	gearA := insertTestGearForFusion(t, h, user, "Road Bike")
	gearB := insertTestGearForFusion(t, h, user, "Gravel Bike")

	meta := insertMinimalActivity(t, h.DB, user)
	other := insertMinimalActivity(t, h.DB, user)

	// Give meta a title, description, and distance; no streams exist so
	// ApplyActivityTotalsTx sees EffectiveChanged == false.
	if _, err := pool.Exec(ctx,
		`UPDATE activities SET title = 'Group Ride', description = 'Primary', distance_m = 25000 WHERE id = $1`,
		meta,
	); err != nil {
		t.Fatalf("enrich meta activity: %v", err)
	}
	assignTestPrimaryGear(t, h, user, meta, gearA)
	assignTestPrimaryGear(t, h, user, other, gearB)

	groupID := insertTestFusionGearGroup(t, h, user, meta, other)

	body := mustJSON(FusionMergeRequest{
		Sources:    []string{meta, other},
		FieldMap:   map[string]string{"hr": meta},
		GearSource: &other,
		GroupID:    &groupID,
	})
	req := httptest.NewRequestWithContext(withUserAndAdmin(ctx, user, false),
		http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(body))
	rr := httptest.NewRecorder()
	h.FusionMerge(rr, req)

	if rr.Code != http.StatusCreated {
		t.Fatalf("FusionMerge returned %d: %s", rr.Code, rr.Body.String())
	}
	var resp fusionMergeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", resp.Warnings)
	}

	var totalActivities int
	var totalDistanceM float64
	if err := pool.QueryRow(ctx, `
		SELECT total_activities, total_distance_m FROM gear WHERE id = $1`, gearB,
	).Scan(&totalActivities, &totalDistanceM); err != nil {
		t.Fatalf("query gearB usage: %v", err)
	}
	if totalActivities != 1 || totalDistanceM != 25000 {
		t.Fatalf("gearB usage = (%d activities, %.1f m), want (1, 25000.0)", totalActivities, totalDistanceM)
	}
}
