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

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

func fusionGearUsageTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return testdb.Open(t)
}

func insertFusionGearUsageUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO users (id, username, email, email_verified, registration_source)
        VALUES ($1, $2, $3, true, 'test')`, id, "fusion-gear-"+id, id+"@example.com"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, query := range []string{
			`DELETE FROM activities WHERE user_id = $1`,
			`UPDATE tags SET is_system = false, system_code = NULL WHERE user_id = $1`,
			`DELETE FROM users WHERE id = $1`,
		} {
			if _, err := pool.Exec(ctx, query, id); err != nil {
				t.Errorf("clean synthetic fixture: %v", err)
			}
		}
	})
	return id
}

func insertFusionGearUsageActivity(t *testing.T, db *database.DB, userID string) string {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	activity, err := db.InsertActivity(t.Context(), userID, &model.ActivityData{
		SportType: "cycling", StartedAt: now, EndedAt: now.Add(30 * time.Minute), FileHash: uuid.NewString(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return activity.ID
}

func insertFusionGearUsageGear(t *testing.T, h *Handler, userID, name string) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := h.DB.Pool.Exec(t.Context(), `INSERT INTO gear (id, user_id, name, type, scope)
        VALUES ($1, $2, $3, 'bike', 'bike')`, id, userID, name); err != nil {
		t.Fatal(err)
	}
	return id
}

func assignFusionGearUsagePrimary(t *testing.T, h *Handler, userID, activityID, gearID string) {
	t.Helper()
	if _, err := h.DB.AddActivityGearAssignment(t.Context(), userID, activityID, gearID, "primary"); err != nil {
		t.Fatal(err)
	}
}

func fusionGearUsageContext(ctx context.Context, userID string, admin bool) context.Context {
	ctx = context.WithValue(ctx, middleware.UserIDKey, userID)
	return context.WithValue(ctx, middleware.IsAdminKey, admin)
}

func fusionGearUsageJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Commit the real transaction before simulating a disconnected client. The
// post-commit recount must repair the persisted counters with no request left.
type cancelOnFusionCommitTx struct {
	pgx.Tx
	cancel context.CancelFunc
}

func (tx cancelOnFusionCommitTx) Commit(ctx context.Context) error {
	if err := tx.Tx.Commit(ctx); err != nil {
		return err
	}
	tx.cancel()
	return nil
}

// A merged activity keeps the shoes and the helmet of all its recordings, also
// where one recording has them in first place, and counts each of them once.
func TestFusionMergeKeepsSecondaryGear(t *testing.T) {
	pool := fusionGearUsageTestPool(t)
	h := &Handler{DB: &database.DB{Pool: pool}}
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	for name, tc := range map[string]struct {
		switched bool
		warnings []string
		gear     []string
		open     []string
	}{
		"before the switch": {gear: []string{"Bike:primary", "Glasses:worn", "Helmet:worn", "Shoes:worn"}},
		"after the switch":  {switched: true, warnings: []string{"gear_unavailable"}, gear: []string{"Bike:primary", "Helmet:worn", "Shoes:worn"}, open: []string{"Glasses:worn"}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			user := insertFusionGearUsageUser(t, pool)
			t.Cleanup(shutdown.Reset)
			items := map[string]string{}
			for item, typeKey := range map[string]string{"Bike": "bike", "Spare": "bike", "Shoes": "shoes", "Helmet": "helmet"} {
				var id string
				if err := pool.QueryRow(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,$2,$3,$3) RETURNING id`, user, item, typeKey).Scan(&id); err != nil {
					t.Fatal(err)
				}
				items[item] = id
			}
			first, second, third := insertFusionGearUsageActivity(t, h.DB, user), insertFusionGearUsageActivity(t, h.DB, user), insertFusionGearUsageActivity(t, h.DB, user)
			if _, err := pool.Exec(ctx, `UPDATE activities SET distance_m=25000, started_at=$2, ended_at=$3 WHERE user_id=$1`, user, at, at.Add(30*time.Minute)); err != nil {
				t.Fatal(err)
			}
			var glasses string
			if tc.switched {
				commit := func(revision string, change database.WorkshopChange) database.WorkshopResult {
					t.Helper()
					request := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: revision, Changes: []database.WorkshopChange{change}}
					preview, err := h.DB.PreviewWorkshop(ctx, user, request)
					if err != nil {
						t.Fatal(err)
					}
					request.Digest = preview.Digest
					result, err := h.DB.CommitWorkshop(ctx, user, request)
					if err != nil {
						t.Fatal(err)
					}
					return result
				}
				result := commit("0", database.WorkshopChange{Kind: "takeover", At: at.Add(-time.Hour), Target: database.WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)})
				// The history of the glasses starts after the recordings.
				items["Glasses"] = commit(result.Revision, database.WorkshopChange{Kind: "create", At: at.Add(30 * time.Minute), Target: database.WorkshopRef{Kind: "gear", LocalRef: "a"},
					Data: json.RawMessage(`{"identity":{"typeKey":"helmet","name":"Glasses"}}`)}).References["a"].ID
			} else if err := pool.QueryRow(ctx, `INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Glasses','helmet','helmet') RETURNING id`, user).Scan(&glasses); err != nil {
				t.Fatal(err)
			} else {
				items["Glasses"] = glasses
			}
			for _, a := range []struct{ activity, gear, role string }{
				{first, "Bike", "primary"}, {first, "Helmet", "worn"}, {second, "Shoes", "primary"}, {second, "Helmet", "worn"}, {second, "Glasses", "worn"}, {third, "Spare", "primary"},
			} {
				if _, err := pool.Exec(ctx, `INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES($1,$2,$3,$4,'import')`, user, a.activity, items[a.gear], a.role); err != nil {
					t.Fatal(err)
				}
			}
			rr := httptest.NewRecorder()
			h.FusionMerge(rr, httptest.NewRequestWithContext(fusionGearUsageContext(ctx, user, false), http.MethodPost, "/api/v1/fusion-merge",
				strings.NewReader(fusionGearUsageJSON(t, FusionMergeRequest{GroupID: mergeTestGroup(t, h.DB, user, []string{first, second, third}), Sources: []string{first, second, third}, FieldMap: map[string]string{"hr": second}, GearSource: &first}))))
			var response fusionMergeResponse
			if rr.Code != http.StatusCreated || json.Unmarshal(rr.Body.Bytes(), &response) != nil {
				t.Fatalf("merge: %d %s", rr.Code, rr.Body)
			}
			var warnings, gear, open, uses []string
			for _, w := range response.WarningDetails {
				warnings = append(warnings, w.Code)
			}
			if err := pool.QueryRow(ctx, `SELECT
 ARRAY(SELECT g.name||':'||s.role_key FROM activity_gear_assignments s JOIN gear g ON g.id=s.gear_id WHERE s.activity_id=$2 ORDER BY 1),
 ARRAY(SELECT g.name||':'||r.role_key FROM workshop_assignment_reviews r JOIN gear g ON g.id=r.gear_id WHERE r.activity_id=$2 AND r.source='fusion' ORDER BY 1),
 ARRAY(SELECT name||' '||total_activities||' '||total_distance_m FROM gear WHERE user_id=$1 AND name IN ('Bike','Helmet','Shoes','Spare') ORDER BY 1)`,
				user, response.ID).Scan(&gear, &open, &uses); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(warnings, tc.warnings) || !slices.Equal(gear, tc.gear) || !slices.Equal(open, tc.open) {
				t.Errorf("warnings %v, gear %v, open %v", warnings, gear, open)
			}
			if want := []string{"Bike 1 25000", "Helmet 1 25000", "Shoes 1 25000", "Spare 0 0"}; !slices.Equal(uses, want) {
				t.Errorf("usage %v, want %v", uses, want)
			}
		})
	}
}

// Keep the original gear assignments on legacy sources and inherit them
// on the result, so deletion and undo exercise both sets of assignments.
func seedLegacyGearFusion(t *testing.T, db *database.DB, owner string, sources []string, gearSource *string) string {
	t.Helper()
	ctx := t.Context()
	acts := map[string]*model.Activity{}
	for _, id := range sources {
		a, err := db.GetActivity(ctx, id)
		if err != nil || a == nil {
			t.Fatalf("load source %s: %v", id, err)
		}
		acts[id] = a
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	merged, err := createMergedActivity(ctx, tx, acts[sources[0]])
	if err != nil {
		t.Fatal(err)
	}
	warnings, err := applyFusionGear(ctx, tx, fusionFinalizeParams{userID: owner, merged: merged, metadataSourceID: sources[0], allSourceIDs: sources, activities: acts, gearSource: gearSource})
	if err != nil || len(warnings) > 0 {
		t.Fatalf("seed gear: %v %v", warnings, err)
	}
	if err := legacyFusionLinks(t, tx, owner, merged.ID, hrAndPowerFields(sources), sources); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RefreshGearUsageForActivityVisibilityChange(ctx, append([]string{merged.ID}, sources...), owner); err != nil {
		t.Fatal(err)
	}
	db.StartCountingRefresh(ctx, owner)
	return merged.ID
}

// A fusion retains source assignments for undo, but its sources must stop
// contributing to every gear they used, including non-primary gear. Older
// fusions hide their sources under the result.
func TestFusionGearUsageAndRevert(t *testing.T) {
	pool := fusionGearUsageTestPool(t)
	h := &Handler{DB: &database.DB{Pool: pool}}
	for _, choice := range []string{"omitted", "metadata", "other", "reassigned_result", "delete_keep_sources", "delete_keep_sources_failure", "revert_delete_failure", "canceled_after_commit", "multisport_revert", "multisport_delete_keep_sources"} {
		t.Run(choice, func(t *testing.T) {
			ctx := t.Context()
			user := insertFusionGearUsageUser(t, pool)
			t.Cleanup(shutdown.Reset)
			gearA := insertFusionGearUsageGear(t, h, user, "Road Bike")
			gearB := insertFusionGearUsageGear(t, h, user, "Gravel Bike")
			accessory := insertFusionGearUsageGear(t, h, user, "Spare Equipment")
			meta := insertFusionGearUsageActivity(t, h.DB, user)
			other := insertFusionGearUsageActivity(t, h.DB, user)
			if _, err := pool.Exec(ctx, `UPDATE activities SET
				title = 'Morning Ride', description = 'Primary recording', distance_m = 25000
				WHERE id = $1`, meta); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `UPDATE activities SET distance_m = 18000 WHERE id = $1`, other); err != nil {
				t.Fatal(err)
			}
			assignFusionGearUsagePrimary(t, h, user, meta, gearA)
			assignFusionGearUsagePrimary(t, h, user, other, gearB)
			if _, err := pool.Exec(ctx, `INSERT INTO activity_gear_assignments
				(user_id, activity_id, gear_id, role_key, source, distance_m_override)
				VALUES ($1, $2, $3, 'additional', 'user', 12000)`, user, meta, accessory); err != nil {
				t.Fatal(err)
			}
			sourceAssignments := func() string {
				t.Helper()
				var state string
				if err := pool.QueryRow(ctx, `SELECT jsonb_agg(to_jsonb(aga) ORDER BY aga.id)::text
					FROM activity_gear_assignments aga WHERE user_id = $1 AND activity_id IN ($2, $3)`,
					user, meta, other).Scan(&state); err != nil {
					t.Fatal(err)
				}
				return state
			}
			originalAssignments := sourceAssignments()
			sources := []string{meta, other}
			gearIDs := []string{gearA, gearB, accessory}
			var legGear string
			if strings.HasPrefix(choice, "multisport_") {
				parent := insertFusionGearUsageActivity(t, h.DB, user)
				leg := insertFusionGearUsageActivity(t, h.DB, user)
				if _, err := pool.Exec(ctx, `UPDATE activities SET sport_type = 'multisport' WHERE id = $1`, parent); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `UPDATE activities SET parent_id = $1, distance_m = 24000 WHERE id = $2`, parent, leg); err != nil {
					t.Fatal(err)
				}
				legGear = insertFusionGearUsageGear(t, h, user, "Leg Bike")
				assignFusionGearUsagePrimary(t, h, user, leg, legGear)
				sources = append(sources, parent)
				gearIDs = append(gearIDs, legGear)
			}
			assertUsage := func(gearID string, count int, distance float64) {
				t.Helper()
				var gotCount int
				var gotDistance float64
				if err := pool.QueryRow(ctx, `SELECT total_activities, total_distance_m
					FROM gear WHERE id = $1`, gearID).Scan(&gotCount, &gotDistance); err != nil {
					t.Fatal(err)
				}
				if gotCount != count || gotDistance != distance {
					t.Errorf("gear usage = (%d, %.0f), want (%d, %.0f)", gotCount, gotDistance, count, distance)
				}
			}
			for _, gearID := range gearIDs {
				if err := h.DB.UpdateGearStatsOwnerVerified(ctx, gearID); err != nil {
					t.Fatal(err)
				}
			}
			assertUsage(gearA, 1, 25000)
			assertUsage(gearB, 1, 18000)
			assertUsage(accessory, 1, 12000)
			if legGear != "" {
				assertUsage(legGear, 1, 24000)
			}
			var gearSource *string
			selected, unselected := gearA, gearB
			switch choice {
			case "metadata":
				gearSource = &meta
			case "other":
				gearSource = &other
				selected, unselected = gearB, gearA
			}
			var response fusionMergeResponse
			rr := httptest.NewRecorder()
			if choice == "canceled_after_commit" {
				group := mergeTestGroup(t, h.DB, user, sources)
				body := fusionGearUsageJSON(t, FusionMergeRequest{GroupID: group, Sources: sources, FieldMap: map[string]string{"hr": meta}})
				mergeCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				mergeHandler := &Handler{DB: h.DB}
				mergeHandler.TxFactory = func(txCtx context.Context) (pgx.Tx, error) {
					tx, err := pool.Begin(txCtx)
					if err != nil {
						return nil, err
					}
					return cancelOnFusionCommitTx{Tx: tx, cancel: cancel}, nil
				}
				mergeHandler.FusionMerge(rr, httptest.NewRequestWithContext(fusionGearUsageContext(mergeCtx, user, false), http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(body)))
				if !errors.Is(mergeCtx.Err(), context.Canceled) || rr.Code != http.StatusCreated || json.Unmarshal(rr.Body.Bytes(), &response) != nil || len(response.Warnings) != 0 {
					t.Fatalf("merge with cancellation on commit: %d %s, %v", rr.Code, rr.Body, mergeCtx.Err())
				}
			} else {
				response.ID = seedLegacyGearFusion(t, h.DB, user, sources, gearSource)
			}
			var assignedPrimary string
			if err := pool.QueryRow(ctx, `SELECT gear_id::text FROM activity_gear_assignments
				WHERE user_id = $1 AND activity_id = $2 AND role_key = 'primary'`, user, response.ID).Scan(&assignedPrimary); err != nil || assignedPrimary != selected {
				t.Fatalf("merged primary = %q, err = %v; want %q", assignedPrimary, err, selected)
			}
			assertUsage(selected, 1, 25000)
			assertUsage(unselected, 0, 0)
			assertUsage(accessory, 1, 12000)
			if legGear != "" {
				assertUsage(legGear, 0, 0)
			}
			if sourceAssignments() != originalAssignments {
				t.Error("merge changed retained source assignments")
			}

			var replacementGear string
			if choice == "reassigned_result" || strings.HasPrefix(choice, "delete_keep_sources") {
				replacementGear = insertFusionGearUsageGear(t, h, user, "Replacement Bike")
				if _, err := h.DB.AddActivityGearAssignment(ctx, user, response.ID, replacementGear, "primary"); err != nil {
					t.Fatal(err)
				}
				// Selecting another primary retains the former primary as additional.
				assertUsage(selected, 1, 25000)
				assertUsage(replacementGear, 1, 25000)
				var assignments int
				if err := pool.QueryRow(ctx, `SELECT count(*) FROM activity_gear_assignments
					WHERE user_id = $1 AND activity_id = $2 AND
					((gear_id = $3 AND role_key = 'additional') OR (gear_id = $4 AND role_key = 'primary'))`,
					user, response.ID, selected, replacementGear).Scan(&assignments); err != nil || assignments != 2 {
					t.Fatalf("result primary/additional assignments = %d, err = %v; want 2", assignments, err)
				}
			}
			var deleteGuard string
			if choice == "delete_keep_sources_failure" || choice == "revert_delete_failure" {
				// An FK blocks the deletion of the result.
				schema := pgx.Identifier{"fusion_delete_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
				if _, err := pool.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if _, err := pool.Exec(ctx, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
						t.Errorf("drop synthetic deletion guard: %v", err)
					}
				}()
				deleteGuard = schema + ".guard"
				if _, err := pool.Exec(ctx, `CREATE TABLE `+deleteGuard+` (activity_id uuid REFERENCES public.activities(id))`); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `INSERT INTO `+deleteGuard+` VALUES ($1)`, response.ID); err != nil {
					t.Fatal(err)
				}
			}
			router := chi.NewRouter()
			router.Post("/api/v1/activities/{id}/revert-fusion", h.RevertFusion)
			router.Delete("/api/v1/activities/{id}", h.DeleteActivity)
			method, path := http.MethodPost, "/api/v1/activities/"+response.ID+"/revert-fusion"
			if strings.HasPrefix(choice, "delete_keep_sources") || choice == "multisport_delete_keep_sources" {
				method, path = http.MethodDelete, "/api/v1/activities/"+response.ID
			}
			rr = httptest.NewRecorder()
			router.ServeHTTP(rr, httptest.NewRequestWithContext(fusionGearUsageContext(ctx, user, false), method, path, nil))
			if choice == "delete_keep_sources_failure" {
				if rr.Code != http.StatusInternalServerError {
					t.Fatalf("delete must fail: %d %s", rr.Code, rr.Body.String())
				}
				assertUsage(selected, 1, 25000)
				assertUsage(unselected, 0, 0)
				assertUsage(accessory, 1, 12000)
				assertUsage(replacementGear, 1, 25000)
				var assignments int
				if err := pool.QueryRow(ctx, `SELECT count(*) FROM activity_gear_assignments
                    WHERE user_id = $1 AND activity_id = $2 AND
                    ((gear_id = $3 AND role_key = 'additional') OR (gear_id = $4 AND role_key = 'primary'))`,
					user, response.ID, selected, replacementGear).Scan(&assignments); err != nil || assignments != 2 {
					t.Fatalf("failed delete changed result assignments: %d, %v", assignments, err)
				}
				var hidden int
				if err := pool.QueryRow(ctx, `SELECT count(*) FROM activities WHERE user_id = $1 AND parent_id = $2`, user, response.ID).Scan(&hidden); err != nil || hidden != 2 {
					t.Errorf("retained hidden sources = %d, err = %v", hidden, err)
				}
				if sourceAssignments() != originalAssignments {
					t.Error("failed delete changed source assignments")
				}
				return
			}
			if choice == "revert_delete_failure" {
				if rr.Code != http.StatusInternalServerError {
					t.Fatalf("revert delete must fail: %d %s", rr.Code, rr.Body.String())
				}
				// Nothing changed: the result still counts instead of its sources.
				assertUsage(gearA, 1, 25000)
				assertUsage(gearB, 0, 0)
				assertUsage(accessory, 1, 12000)
				if sourceAssignments() != originalAssignments {
					t.Error("failed revert changed original assignments")
				}
				var linked bool
				if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM activity_gear_assignments
                    WHERE user_id = $1 AND activity_id = $2 AND gear_id = $3 AND role_key = 'primary')`, user, response.ID, gearA).Scan(&linked); err != nil || !linked {
					t.Fatalf("surviving result primary: %t, %v", linked, err)
				}
				var hiddenSources, memberships int
				if err := pool.QueryRow(ctx, `SELECT
					(SELECT count(*) FROM activities WHERE user_id = $1 AND id IN ($2, $3) AND parent_id = $4),
					(SELECT count(DISTINCT source_id) FROM activity_fusion_memberships WHERE user_id = $1 AND merged_id = $4)`,
					user, meta, other, response.ID).Scan(&hiddenSources, &memberships); err != nil || hiddenSources != 2 || memberships != 2 {
					t.Fatalf("failed revert: hidden sources = %d, memberships = %d, err = %v", hiddenSources, memberships, err)
				}
				// Only the merge has something to refresh.
				if n := drainCountingRefresh(t, h, user); n != 1 {
					t.Fatalf("%d refresh jobs after the merge, want 1", n)
				}
				h.DB.StartCountingRefresh(ctx, user)
				if n := drainCountingRefresh(t, h, user); n != 0 {
					t.Fatalf("%d refresh jobs after the failed revert, want none", n)
				}
				// The same request succeeds once the obstacle is gone.
				if _, err := pool.Exec(ctx, `DELETE FROM `+deleteGuard+` WHERE activity_id = $1`, response.ID); err != nil {
					t.Fatal(err)
				}
				rr = httptest.NewRecorder()
				router.ServeHTTP(rr, httptest.NewRequestWithContext(fusionGearUsageContext(ctx, user, false), method, path, nil))
				if n := drainCountingRefresh(t, h, user); n != 1 {
					t.Fatalf("%d refresh jobs after the revert, want 1", n)
				}
			}
			if rr.Code != http.StatusNoContent {
				t.Fatalf("revert/delete: %d %s", rr.Code, rr.Body.String())
			}
			var remainingResultAssignments int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM activity_gear_assignments
				WHERE user_id = $1 AND activity_id = $2`, user, response.ID).Scan(&remainingResultAssignments); err != nil || remainingResultAssignments != 0 {
				t.Fatalf("deleted result assignments = %d, err = %v; want 0", remainingResultAssignments, err)
			}
			if choice == "canceled_after_commit" {
				// The sources are still grouped after the undo, so only the
				// primary counts until the group is dissolved.
				group, err := h.DB.GetRecordingGroupForActivity(ctx, meta)
				if err != nil || group == nil || group.PrimaryActivityID == nil {
					t.Fatalf("group of the sources after the undo: %+v, %v", group, err)
				}
				if *group.PrimaryActivityID == meta {
					assertUsage(gearA, 1, 25000)
					assertUsage(gearB, 0, 0)
					assertUsage(accessory, 1, 12000)
				} else {
					assertUsage(gearA, 0, 0)
					assertUsage(gearB, 1, 18000)
					assertUsage(accessory, 0, 0)
				}
				if err := h.DB.DissolveRecordingGroup(ctx, user, group.ID); err != nil {
					t.Fatal(err)
				}
				drainCountingRefresh(t, h, user)
			}
			assertUsage(gearA, 1, 25000)
			assertUsage(gearB, 1, 18000)
			assertUsage(accessory, 1, 12000)
			if legGear != "" {
				assertUsage(legGear, 1, 24000)
			}
			if sourceAssignments() != originalAssignments {
				t.Error("undo did not preserve the exact source assignments")
			}
			if replacementGear != "" {
				assertUsage(replacementGear, 0, 0)
			}
		})
	}
}

func TestDeleteLegacyFusionSourceParentRefreshesRetainedLegGear(t *testing.T) {
	pool := fusionGearUsageTestPool(t)
	h := &Handler{DB: &database.DB{Pool: pool}}
	userID := insertFusionGearUsageUser(t, pool)
	t.Cleanup(shutdown.Reset)
	ctx := t.Context()
	legs := []string{insertFusionGearUsageActivity(t, h.DB, userID), insertFusionGearUsageActivity(t, h.DB, userID)}
	otherSource := insertFusionGearUsageActivity(t, h.DB, userID)
	if _, err := pool.Exec(ctx, `UPDATE activities SET distance_m = 25000 WHERE id = $1 AND user_id = $2`,
		legs[0], userID); err != nil {
		t.Fatalf("set fixture leg distance: %v", err)
	}
	gearID := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO gear (id, user_id, name, type, scope)
		VALUES ($1, $2, 'Leg bike', 'bike', 'bike')`, gearID, userID); err != nil {
		t.Fatalf("insert fixture gear: %v", err)
	}
	if _, err := h.DB.AddActivityGearAssignment(ctx, userID, legs[0], gearID, "primary"); err != nil {
		t.Fatalf("assign gear only to the leg: %v", err)
	}
	assertUsage := func(wantCount int, wantDistance float64) {
		t.Helper()
		var count int
		var distance float64
		if err := pool.QueryRow(ctx, `SELECT total_activities, total_distance_m FROM gear WHERE id = $1 AND user_id = $2`,
			gearID, userID).Scan(&count, &distance); err != nil {
			t.Fatalf("read leg gear totals: %v", err)
		}
		if count != wantCount || distance != wantDistance {
			t.Fatalf("hidden source leg gear usage = (%d, %.0f), want (%d, %.0f)", count, distance, wantCount, wantDistance)
		}
	}

	router := chi.NewRouter()
	router.Post("/api/v1/activities/group", h.GroupActivities)
	router.Delete("/api/v1/activities/{id}", h.DeleteActivity)
	ownerCtx := fusionGearUsageContext(ctx, userID, false)
	request := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequestWithContext(ownerCtx, method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		return rr
	}
	group := request(http.MethodPost, "/api/v1/activities/group", fusionGearUsageJSON(t, map[string][]string{"activity_ids": legs}))
	if group.Code != http.StatusCreated {
		t.Fatalf("create multisport parent: status = %d, body = %s", group.Code, group.Body.String())
	}
	var parent model.Activity
	if err := json.Unmarshal(group.Body.Bytes(), &parent); err != nil || parent.ID == "" {
		t.Fatalf("read created multisport parent ID: %q, err = %v", parent.ID, err)
	}
	assertUsage(1, 25000)

	resultID := insertFusionGearUsageActivity(t, h.DB, userID)
	seedLegacyFusion(t, h.DB, userID, resultID, otherSource, parent.ID)
	if _, err := h.DB.RefreshGearUsageForActivityVisibilityChange(ctx, []string{resultID, otherSource, parent.ID}, userID); err != nil {
		t.Fatal(err)
	}
	var hiddenNonSecondarySource bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM activities a JOIN activity_fusion_memberships fm
		ON fm.source_id = a.id AND fm.user_id = a.user_id
		WHERE a.id = $1 AND a.user_id = $2 AND a.parent_id = $3 AND fm.merged_id = $3 AND NOT a.is_group_secondary)`,
		parent.ID, userID, resultID).Scan(&hiddenNonSecondarySource); err != nil || !hiddenNonSecondarySource {
		t.Fatalf("parent is hidden fusion source rather than group secondary = %t, err = %v", hiddenNonSecondarySource, err)
	}
	assertUsage(0, 0)

	deleted := request(http.MethodDelete, "/api/v1/activities/"+parent.ID, "")
	if deleted.Code != http.StatusNoContent {
		t.Fatalf("delete fused source parent only: status = %d, body = %s", deleted.Code, deleted.Body.String())
	}
	var parentExists, resultExists bool
	var retained int
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM activities WHERE id = $1 AND user_id = $2),
		EXISTS (SELECT 1 FROM activities WHERE id = $3 AND user_id = $2),
		(SELECT count(*) FROM activities WHERE user_id = $2 AND id = ANY($4::uuid[]) AND parent_id IS NULL AND NOT is_group_secondary)`,
		parent.ID, userID, resultID, legs).Scan(&parentExists, &resultExists, &retained); err != nil || parentExists || !resultExists || retained != len(legs) {
		t.Fatalf("after parent-only delete: parent exists = %t, result exists = %t, visible detached legs = %d, err = %v", parentExists, resultExists, retained, err)
	}
	var assignments int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM activity_gear_assignments
		WHERE activity_id = $1 AND user_id = $2 AND gear_id = $3 AND role_key = 'primary' AND source = 'user'`,
		legs[0], userID, gearID).Scan(&assignments); err != nil || assignments != 1 {
		t.Fatalf("retained leg primary assignment count = %d, err = %v; want 1", assignments, err)
	}
	assertUsage(1, 25000)
}

// Metadata gear must be counted once, not once for each retained recording.
func TestFusionMerge_MetadataGearCount(t *testing.T) {
	pool := fusionGearUsageTestPool(t)
	h := &Handler{DB: &database.DB{Pool: pool}}
	for _, explicit := range []bool{false, true} {
		name := "omitted"
		if explicit {
			name = "explicit_metadata"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			user := insertFusionGearUsageUser(t, pool)
			t.Cleanup(shutdown.Reset)
			meta := insertFusionGearUsageActivity(t, h.DB, user)
			other := insertFusionGearUsageActivity(t, h.DB, user)
			gear := insertFusionGearUsageGear(t, h, user, "Metadata Bike")
			if _, err := pool.Exec(ctx, `UPDATE activities SET distance_m = 25000 WHERE id = $1`, meta); err != nil {
				t.Fatal(err)
			}
			assignFusionGearUsagePrimary(t, h, user, meta, gear)
			var source *string
			if explicit {
				source = &meta
			}
			body := fusionGearUsageJSON(t, FusionMergeRequest{GroupID: mergeTestGroup(t, h.DB, user, []string{meta, other}), Sources: []string{meta, other}, FieldMap: map[string]string{"hr": meta}, GearSource: source})
			rr := httptest.NewRecorder()
			h.FusionMerge(rr, httptest.NewRequestWithContext(fusionGearUsageContext(ctx, user, false), http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(body)))
			if rr.Code != http.StatusCreated {
				t.Fatalf("merge: %d %s", rr.Code, rr.Body.String())
			}
			var result fusionMergeResponse
			if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil || result.ID == "" || len(result.Warnings) != 0 {
				t.Fatalf("merge response: %+v, %v", result, err)
			}
			assertGear := func(activityID string) {
				t.Helper()
				var count int
				var distance float64
				var attached bool
				if err := pool.QueryRow(ctx, `SELECT g.total_activities, g.total_distance_m,
                    EXISTS (SELECT 1 FROM activity_gear_assignments aga WHERE aga.user_id = g.user_id
                        AND aga.gear_id = g.id AND aga.activity_id = $3 AND aga.role_key = 'primary')
                    FROM gear g WHERE g.id = $1 AND g.user_id = $2`, gear, user, activityID).Scan(&count, &distance, &attached); err != nil {
					t.Fatal(err)
				}
				if count != 1 || distance != 25000 || !attached {
					t.Fatalf("usage/primary attachment = %d / %v / %t, want 1 / 25000 / true", count, distance, attached)
				}
			}
			assertGear(result.ID)
			router := chi.NewRouter()
			router.Post("/api/v1/activities/{id}/revert-fusion", h.RevertFusion)
			rr = httptest.NewRecorder()
			router.ServeHTTP(rr, httptest.NewRequestWithContext(fusionGearUsageContext(ctx, user, false), http.MethodPost, "/api/v1/activities/"+result.ID+"/revert-fusion", nil))
			if rr.Code != http.StatusNoContent {
				t.Fatalf("revert: %d %s", rr.Code, rr.Body.String())
			}
			assertGear(meta)
		})
	}
}
