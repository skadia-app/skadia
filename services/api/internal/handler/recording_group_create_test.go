package handler

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

func groupRecordingsBody(ids ...string) map[string]any { return map[string]any{"activity_ids": ids} }

func recordingGroupCount(t *testing.T, db *database.DB, userID string) int {
	t.Helper()
	var n int
	if err := db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM recording_groups WHERE user_id = $1`, userID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Two recordings of one trip are grouped without a merge: the automatic rule
// chooses the primary, only that one counts, and the pair leaves the queue.
func TestCreateRecordingGroup(t *testing.T) {
	pool := fusionTestPool(t)
	t.Cleanup(shutdown.Reset)
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}
	userID := insertTestUser(t, pool)
	full := insertPrimaryChoiceActivity(t, db, userID, 900, 150000, 3)
	gearID := insertGroupRefreshGear(t, pool, userID)
	partial := insertGroupRefreshGPSActivity(t, db, userID, gearID, 20000)
	if _, err := pool.Exec(t.Context(), `UPDATE activities a SET started_at = f.started_at, ended_at = f.started_at + INTERVAL '3 hours'
		FROM activities f WHERE a.id = $1 AND f.id = $2`, partial, full); err != nil {
		t.Fatal(err)
	}
	insertPrimaryChoiceCandidate(t, pool, userID, partial, full, 60, 6, 3)
	if n := groupRefreshGearActivities(t, pool, gearID); n != 1 {
		t.Fatalf("gear activities before = %d, want 1", n)
	}
	if queue, err := db.GetCachedFusionCandidates(t.Context(), userID, 50); err != nil || len(queue) != 1 {
		t.Fatalf("queue before = %d entries, err %v; want 1", len(queue), err)
	}

	rr := requestRecordingGroup(t, h.CreateRecordingGroup, userID, "", groupRecordingsBody(partial, full))
	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body)
	}
	var group database.RecordingGroup
	if err := json.Unmarshal(rr.Body.Bytes(), &group); err != nil {
		t.Fatal(err)
	}
	if group.PrimaryActivityID == nil || *group.PrimaryActivityID != full || group.PrimaryChoice != database.PrimaryChoiceAuto {
		t.Errorf("group = %+v, want primary %s (auto)", group, full)
	}
	assertPrimaryChoiceFlags(t, pool, full, partial, full)
	if queue, err := db.GetCachedFusionCandidates(t.Context(), userID, 50); err != nil || len(queue) != 0 {
		t.Errorf("queue after = %d entries, err %v; want none", len(queue), err)
	}
	drainCountingRefresh(t, h, userID)
	if groupRefreshGearActivities(t, pool, gearID) != 0 {
		t.Fatal("no gear refresh after grouping")
	}
}

func TestCreateRecordingGroup_Rejects(t *testing.T) {
	pool := fusionTestPool(t)
	t.Cleanup(shutdown.Reset)
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}
	userID, otherUser := insertTestUser(t, pool), insertTestUser(t, pool)
	free := insertMinimalActivity(t, db, userID)
	foreign := insertMinimalActivity(t, db, otherUser)
	source, merged := insertMinimalActivity(t, db, userID), insertMinimalActivity(t, db, userID)
	if _, err := pool.Exec(t.Context(), `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
		VALUES ($1, $2, 'gps', $3)`, merged, source, userID); err != nil {
		t.Fatal(err)
	}
	grouped, peer := insertMinimalActivity(t, db, userID), insertMinimalActivity(t, db, userID)
	if _, err := db.CreateRecordingGroup(t.Context(), userID, []string{grouped, peer}, "", ""); err != nil {
		t.Fatal(err)
	}
	many := make([]string, maxCreatedGroupMembers+1)
	for i := range many {
		many[i] = uuid.NewString()
	}

	for name, tc := range map[string]struct {
		body any
		want int
	}{
		"no body fields":     {map[string]any{}, http.StatusBadRequest},
		"one activity":       {groupRecordingsBody(free), http.StatusBadRequest},
		"the same twice":     {groupRecordingsBody(free, free), http.StatusBadRequest},
		"not an id":          {groupRecordingsBody(free, "x"), http.StatusBadRequest},
		"too many":           {groupRecordingsBody(many...), http.StatusBadRequest},
		"unknown activity":   {groupRecordingsBody(free, uuid.NewString()), http.StatusNotFound},
		"foreign activity":   {groupRecordingsBody(free, foreign), http.StatusNotFound},
		"fusion source":      {groupRecordingsBody(free, source), http.StatusBadRequest},
		"already in a group": {groupRecordingsBody(free, grouped), http.StatusConflict},
	} {
		t.Run(name, func(t *testing.T) {
			if rr := requestRecordingGroup(t, h.CreateRecordingGroup, userID, "", tc.body); rr.Code != tc.want {
				t.Errorf("status = %d, want %d; body = %s", rr.Code, tc.want, rr.Body)
			}
		})
	}
	rr := requestRecordingGroup(t, h.CreateRecordingGroup, userID, "", groupRecordingsBody(free, source))
	if code := problemCode(t, rr); code != "fusion_source" {
		t.Errorf("fusion source: code = %q", code)
	}
	if n := recordingGroupCount(t, db, userID); n != 1 {
		t.Errorf("groups = %d, want only the one from the setup", n)
	}
}

func TestCreateRecordingGroup_RejectsMultisportLeg(t *testing.T) {
	h, userID, ids := multisportGroupTestHandler(t)
	if w := requestMultisportGroup(t, h, userID, ids); w.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body)
	}
	other := insertMinimalActivity(t, h.DB, userID)
	rr := requestRecordingGroup(t, h.CreateRecordingGroup, userID, "", groupRecordingsBody(ids[0], other))
	if code := problemCode(t, rr); rr.Code != http.StatusConflict || code != "multisport_leg" {
		t.Errorf("status = %d, code = %q; want 409 multisport_leg", rr.Code, code)
	}
}
