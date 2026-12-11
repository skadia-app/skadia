package dataimport

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

// An imported elevation decision dem becomes the dem_unavailable fallback:
// the imported activity's streams are rebuilt from its file, whose altitude
// is the recorded one, so the file value applies until a stream write
// re-applies the elevation model. Other decisions are imported as they are.
//
// The test runs the phase that inserts the decision rows on activities
// already in place (as Phase 5 leaves them), so it does not depend on the
// schema version check of RunImport.
func TestImportValueDecisionDEMBecomesFallback(t *testing.T) {
	ctx := context.Background()
	pool := testDB(t)
	userID := createTestUser(t, pool)
	src := uuid.NewString()
	now := time.Date(2031, 4, 5, 9, 0, 0, 0, time.UTC)

	idMap := NewIDMap(src, userID)
	activity := func(gain, loss float64, elevSrc string) (oldID, newID string) {
		oldID, newID = uuid.NewString(), uuid.NewString()
		if _, err := pool.Exec(ctx, `
			INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, elevation_gain_m, elevation_loss_m, elevation_source)
			VALUES ($1, $2, 'hiking', $3, $4, $5, $6, $7)`,
			newID, userID, now, now.Add(time.Hour), gain, loss, elevSrc); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
		idMap.Set(oldID, newID)
		return oldID, newID
	}
	knownOld, known := activity(120, 110, "dem")
	unknownOld, unknown := activity(140, 130, "dem")
	otherOld, other := activity(250, 240, "recording")

	decision := func(activityID, source string, fileValue, fileLoss, fileOrigin any, applied, appliedLoss float64) map[string]any {
		return map[string]any{
			"activity_id": activityID, "user_id": src, "metric": "elevation",
			"source": source, "origin": "user", "verdict": "plausible",
			"review_state": "acknowledged", "acknowledged_at": now.Format(time.RFC3339),
			"file_value": fileValue, "file_loss_value": fileLoss, "file_origin": fileOrigin,
			"applied_value": applied, "applied_loss_value": appliedLoss, "version": 3,
		}
	}
	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID: src,
		columns: map[string][]string{
			"activity_value_decisions": {
				"activity_id", "user_id", "metric", "source", "origin", "verdict", "review_state", "acknowledged_at",
				"file_value", "file_loss_value", "file_origin", "applied_value", "applied_loss_value", "version",
			},
		},
		extraFiles: map[string][]byte{
			"data/activity_value_decisions.json": mustMarshalJSON(t, []map[string]any{
				decision(knownOld, "dem", 300.0, 290.0, "device_session", 120, 110),
				decision(unknownOld, "dem", nil, nil, nil, 140, 130),
				decision(otherOld, "recording", 300.0, 290.0, "device_session", 250, 240),
			}),
		},
	})

	schemaMap, err := introspectAllTables(ctx, pool)
	if err != nil {
		t.Fatalf("introspect: %v", err)
	}
	result := &ImportResult{UserID: userID}
	var deferred []deferredFK
	spec := findSpec("activity_value_decisions", allTables())
	if err := newEngine(pool).runSingleTXPhase(ctx, spec.Phase, []tableSpec{spec},
		ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID},
		idMap, schemaMap, 302, result, &deferred); err != nil {
		t.Fatalf("runSingleTXPhase: %v", err)
	}
	if result.EntitiesImported != 3 || len(result.Errors) > 0 {
		t.Fatalf("imported %d, errors %+v, want 3 rows", result.EntitiesImported, result.Errors)
	}

	type state struct {
		reason, review       *string
		acked                bool
		applied, appliedLoss *float64
		version              int
		gain, loss           *float64
		mirror               *string
	}
	load := func(id string) state {
		t.Helper()
		var s state
		if err := pool.QueryRow(ctx, `
			SELECT d.reason_code, d.review_state, d.acknowledged_at IS NOT NULL,
			       d.applied_value, d.applied_loss_value, d.version,
			       a.elevation_gain_m, a.elevation_loss_m, a.elevation_source
			FROM activity_value_decisions d JOIN activities a ON a.id = d.activity_id
			WHERE d.activity_id = $1 AND d.metric = 'elevation'`, id).Scan(&s.reason, &s.review, &s.acked,
			&s.applied, &s.appliedLoss, &s.version, &s.gain, &s.loss, &s.mirror); err != nil {
			t.Fatalf("load decision: %v", err)
		}
		return s
	}
	str := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		return *p
	}
	eq := func(p *float64, want float64) bool { return p != nil && *p == want }

	if s := load(other); s.reason != nil || str(s.review) != "acknowledged" || !s.acked || !eq(s.applied, 250) ||
		s.version != 3 || !eq(s.gain, 250) || str(s.mirror) != "recording" {
		t.Fatalf("recording decision changed: reason %s review %s acked %t applied %v version %d gain %v mirror %s",
			str(s.reason), str(s.review), s.acked, s.applied, s.version, s.gain, str(s.mirror))
	}

	s := load(known)
	if str(s.reason) != "dem_unavailable" || str(s.review) != "open" || s.acked || s.version != 4 {
		t.Fatalf("dem decision: reason %s review %s acked %t version %d, want the open dem_unavailable fallback",
			str(s.reason), str(s.review), s.acked, s.version)
	}
	if !eq(s.applied, 300) || !eq(s.appliedLoss, 290) || !eq(s.gain, 300) || !eq(s.loss, 290) || str(s.mirror) != "device" {
		t.Fatalf("dem fallback: applied %v/%v columns %v/%v mirror %s, want the file values 300/290 device",
			s.applied, s.appliedLoss, s.gain, s.loss, str(s.mirror))
	}

	// Without a known file value the values stay; the mirror no longer
	// claims model altitude.
	s = load(unknown)
	if str(s.reason) != "dem_unavailable" || str(s.review) != "open" || !eq(s.applied, 140) || !eq(s.appliedLoss, 130) ||
		!eq(s.gain, 140) || !eq(s.loss, 130) || str(s.mirror) != "device" {
		t.Fatalf("dem fallback without file value: reason %s review %s applied %v/%v columns %v/%v mirror %s",
			str(s.reason), str(s.review), s.applied, s.appliedLoss, s.gain, s.loss, str(s.mirror))
	}
}
