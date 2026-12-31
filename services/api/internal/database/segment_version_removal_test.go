package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Without retired versions, readSegmentEditState must yield the exact same
// SHA-256 token as the previous digest formula. Once a version is retired,
// its ID changes the digest so a delayed retry sees 409 segment_changed.
func TestReadSegmentEditStateUnchangedWithoutRetiredVersions(t *testing.T) {
	db, ownerID := segmentPRTestDB(t)
	ctx := t.Context()
	segmentID, _ := insertVersioningTestSegment(t, db, ownerID, "Edit State Parity")
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, segmentID)
	})

	at := time.Now().UTC()
	got, err := readSegmentEditState(ctx, db.Pool, segmentID, ownerID, false, &at)
	if err != nil {
		t.Fatalf("readSegmentEditState: %v", err)
	}
	if got.token == "" {
		t.Fatal("expected non-empty state token")
	}

	// Compute the legacy digest directly from the exact pre-change inputs.
	var values, rawPredicates, meta []byte
	if err := db.Pool.QueryRow(ctx, `
		SELECT s.allowed_predicates, s.segment_type_meta,
		       jsonb_build_array(s.segment_type, s.bidirectional, s.terrain_type, s.climb_type, s.elevation_kind,
		                         s.visibility, s.access_scope_id, periods.versions)
		FROM segments s
		CROSS JOIN LATERAL (
		  SELECT jsonb_agg(jsonb_build_array(sv.id, extract(epoch FROM sv.valid_from_at),
		                     extract(epoch FROM sv.valid_until_at), sv.change_note, gv.group_id,
		                     sv.reversed, (`+segmentVersionValidAtSQL("$2::timestamptz")+`)) ORDER BY sv.id) AS versions
		  FROM segment_versions sv
		  `+currentLeaderboardGroupJoin("sv.id", "gv")+`
		  WHERE sv.segment_id = s.id AND `+segmentTimelineFilterSQL()+`
		) periods
		WHERE s.id = $1
	`, segmentID, at).Scan(&rawPredicates, &meta, &values); err != nil {
		t.Fatalf("legacy query: %v", err)
	}
	predicates, err := decodeSegmentPredicates(rawPredicates)
	if err != nil {
		t.Fatal(err)
	}
	var sports []string
	if predicates != nil {
		sports = segmentPredicateKeys(predicates)
	}
	details, err := segmentWayDetailValues(meta)
	if err != nil {
		t.Fatal(err)
	}
	legacyRaw, err := json.Marshal([]any{json.RawMessage(values), sports, details})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(legacyRaw)
	wantLegacy := hex.EncodeToString(sum[:])
	if got.token != wantLegacy {
		t.Fatalf("state token without retired versions = %q, want exact legacy digest %q", got.token, wantLegacy)
	}

	// Create v2 and remove it: settings and active timeline match v1 again,
	// yet the edit state MUST differ because v2 is now rollback_retired.
	updated, err := updateSegmentWithState(t, db, segmentID, ownerID, false, model.SegmentUpdate{
		SegmentTypeMeta: new(json.RawMessage(`{"surface":"Asphalt"}`)),
		VersionChange:   changedSinceDaysAgo(2, false),
	})
	if err != nil {
		t.Fatalf("create v2: %v", err)
	}
	v2ID := latestSegmentVersionID(t, db, segmentID)
	removed, err := db.RemoveSegmentVersion(ctx, segmentID, v2ID, ownerID, model.SegmentVersionRemovalRequest{State: updated.State})
	if err != nil {
		t.Fatalf("RemoveSegmentVersion: %v", err)
	}
	if removed.State == got.token {
		t.Fatalf("state token after create+remove = %q, want different token than pre-v2 %q", removed.State, got.token)
	}
}

type deadlockPauseTracer struct {
	targetSQL string
	reached   chan struct{}
	resume    chan struct{}
	paused    bool
}

func (p *deadlockPauseTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !p.paused && strings.Contains(data.SQL, p.targetSQL) {
		p.paused = true
		return context.WithValue(ctx, deadlockPauseKey{}, true)
	}
	return ctx
}

func (p *deadlockPauseTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(deadlockPauseKey{}) != nil {
		close(p.reached)
		select {
		case <-p.resume:
		case <-ctx.Done():
		}
	}
}

type deadlockPauseKey struct{}

// Forces a real PostgreSQL 40P01 deadlock between a timeline writer (holding
// segments FOR UPDATE, waiting on segment_efforts FOR NO KEY UPDATE) and a
// concurrent transaction (holding segment_efforts FOR NO KEY UPDATE, waiting on
// segments FOR KEY SHARE). Verifies that without retry (attempts=1) the call
// fails with IsDeadlock, and with the shared retry it succeeds. A change that
// retires no efforts (patch, dated) locks none of them, so it meets no deadlock
// and has nothing to retry.
func TestRemoveSegmentVersionDeadlockRetryAndCounterCheck(t *testing.T) {
	runScenario := func(t *testing.T, attempts int, op string) error {
		t.Helper()
		ctx := t.Context()
		zones := newSegmentZoneFixture(t)
		zones.setZone(t, true)
		adminDB, ownerID := zones.db, zones.ownerID
		segID := zones.create(t, "public", segmentZoneOutside)

		updated, err := updateSegmentWithState(t, adminDB, segID, ownerID, false, model.SegmentUpdate{
			SegmentTypeMeta: new(json.RawMessage(`{"surface":"Asphalt"}`)),
			VersionChange:   changedSinceDaysAgo(2, false),
		})
		if err != nil {
			t.Fatalf("create v2: %v", err)
		}
		v2ID := latestSegmentVersionID(t, adminDB, segID)
		patchDay := changedSinceDaysAgo(3, false).ValidFromDay

		if op == "restore" {
			// The older line to be exposed again runs through a zone.
			if _, err := adminDB.Pool.Exec(ctx, `UPDATE segment_versions SET track=ST_SetSRID(ST_GeomFromGeoJSON($2),4326) WHERE segment_id=$1 AND version_number=1`, segID, segmentZoneInside); err != nil {
				t.Fatal(err)
			}
		}
		// Seed an active activity and effort on v2 so timeline writer locks it.
		actID := uuid.NewString()
		started := time.Now().UTC().Add(-24 * time.Hour)
		if _, err := adminDB.Pool.Exec(ctx, `
			INSERT INTO activities (id, user_id, title, sport_type, started_at, ended_at, visibility)
			VALUES ($1, $2, 'Deadlock Ride', 'cycling', $3, $4, 'public')
		`, actID, ownerID, started, started.Add(time.Hour)); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
		t.Cleanup(func() {
			_, _ = adminDB.Pool.Exec(context.Background(), `DELETE FROM activities WHERE id = $1`, actID)
		})
		var effortID string
		if err := adminDB.Pool.QueryRow(ctx, `
			INSERT INTO segment_efforts (
				segment_id, segment_version_id, activity_id, user_id,
				started_at, elapsed_time_s, is_reverse, sport_type, sub_type,
				leaderboard_sport_type, in_leaderboard, rank_overall
			)
			VALUES ($1, $2, $3, $4, $5, 120, false, 'cycling', '', 'cycling', false, 7)
			RETURNING id::text
		`, segID, v2ID, actID, ownerID, started.Add(5*time.Minute)).Scan(&effortID); err != nil {
			t.Fatalf("insert effort: %v", err)
		}

		// Configure the timeline writer pool with a short deadlock_timeout
		// so PostgreSQL deterministically chooses timeline writer as victim.
		tracer := &deadlockPauseTracer{
			targetSQL: "FROM segments s",
			reached:   make(chan struct{}),
			resume:    make(chan struct{}),
		}
		cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		cfg.ConnConfig.Tracer = tracer
		cfg.MaxConns = 1
		cfg.ConnConfig.RuntimeParams["deadlock_timeout"] = "40ms"
		removePool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(removePool.Close)
		removeDB := &DB{Pool: removePool}

		// Concurrent tx B acquires segment_efforts FOR NO KEY UPDATE first.
		txB, err := adminDB.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer txB.Rollback(context.Background()) //nolint:errcheck
		if _, err := txB.Exec(ctx, `SET LOCAL deadlock_timeout = '5s'`); err != nil {
			t.Fatal(err)
		}
		if _, err := txB.Exec(ctx, `SELECT 1 FROM segment_efforts WHERE id = $1 FOR NO KEY UPDATE`, effortID); err != nil {
			t.Fatal(err)
		}

		// Start timeline writer; it acquires segments FOR UPDATE and pauses.
		removeDone := make(chan error, 1)
		go func() {
			var err error
			switch op {
			case "patch":
				_, err = removeDB.updateSegmentVersion(ctx, segID, v2ID, ownerID, &model.SegmentVersionUpdate{
					State: updated.State, ValidFromDay: model.OptionalValue(patchDay),
					TimeZone: model.OptionalValue("UTC"), Note: model.OptionalValue("Moved"),
				}, attempts)
			case "remove", "restore":
				_, err = removeDB.removeSegmentVersion(ctx, segID, v2ID, ownerID, model.SegmentVersionRemovalRequest{State: updated.State, PrivacyZoneConfirmed: op == "restore"}, attempts)
			default:
				change := segmentCorrection
				if op == "dated" {
					change = changedSinceDaysAgo(1, false)
				}
				_, err = removeDB.changeSegmentCourse(ctx, segID, ownerID, model.SegmentCourseUpdate{
					State: updated.State, GeoJSONTrack: segmentZoneInside, VersionChange: change, PrivacyZoneConfirmed: true,
				}, attempts)
			}
			removeDone <- err
		}()

		select {
		case <-tracer.reached:
		case err := <-removeDone:
			t.Fatalf("timeline writer returned before pausing: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for timeline writer to lock segment")
		}

		// Now tx B requests segments FOR KEY SHARE (blocks on timeline writer).
		holderPID := txB.Conn().PgConn().PID()
		txBDone := make(chan error, 1)
		go func() {
			if _, err := txB.Exec(ctx, `SELECT 1 FROM segments WHERE id = $1 FOR KEY SHARE`, segID); err != nil {
				txBDone <- err
				return
			}
			txBDone <- txB.Commit(ctx)
		}()

		waitForLockWait(t, adminDB, holderPID, "concurrent effort writer")

		// Resume timeline writer -> it reaches the effort, hits
		// the cycle, and PostgreSQL aborts timeline writer with 40P01.
		close(tracer.resume)

		removeErr := <-removeDone
		if errB := <-txBDone; errB != nil {
			t.Fatalf("concurrent tx B failed: %v", errB)
		}

		if removeErr == nil {
			if op == "patch" {
				var saved bool
				if err := adminDB.Pool.QueryRow(ctx, `
					SELECT change_note = 'Moved' AND valid_from_at = $2::date AT TIME ZONE 'UTC'
					FROM segment_versions WHERE id = $1`, v2ID, patchDay).Scan(&saved); err != nil || !saved {
					t.Fatalf("version start and note not saved: %v", err)
				}
				return nil
			}
			if op != "remove" && zones.confirmedVersion(t, segID) == nil {
				t.Fatal("missing zone consent")
			}
			var basis string
			if err := adminDB.Pool.QueryRow(ctx, `SELECT validity_basis FROM segment_versions WHERE id = $1`, v2ID).Scan(&basis); err != nil {
				t.Fatal(err)
			}
			if op == "dated" {
				var count int
				if err := adminDB.Pool.QueryRow(ctx, `SELECT count(*) FROM segment_versions WHERE segment_id=$1 AND validity_basis <> 'rollback_retired'`, segID).Scan(&count); err != nil || count != 3 || basis == "rollback_retired" {
					t.Fatalf("dated change: count=%d basis=%s: %v", count, basis, err)
				}
				return nil
			}
			if basis != "rollback_retired" {
				t.Fatalf("v2 validity_basis = %q, want rollback_retired", basis)
			}
			var activeCount int
			if err := adminDB.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM segment_efforts WHERE segment_version_id = $1 AND superseded_at IS NULL`, v2ID).Scan(&activeCount); err != nil {
				t.Fatal(err)
			}
			if activeCount != 0 {
				t.Fatalf("active efforts on removed v2 = %d, want 0", activeCount)
			}
		}
		return removeErr
	}

	for _, op := range []string{"remove", "patch", "restore", "correction", "dated"} {
		if op == "patch" || op == "dated" {
			t.Run(op+" without retry locks no efforts", func(t *testing.T) {
				if err := runScenario(t, 1, op); err != nil {
					t.Fatalf("attempts=1 error = %v, want none", err)
				}
			})
			continue
		}
		t.Run(op+" counter-check without retry fails with deadlock", func(t *testing.T) {
			err := runScenario(t, 1, op)
			if !IsDeadlock(err) {
				t.Fatalf("attempts=1 error = %v, want PostgreSQL deadlock (40P01)", err)
			}
		})
		t.Run(op+" with retry recovers from deadlock and commits cleanly", func(t *testing.T) {
			if err := runScenario(t, SegmentEffortAttempts, op); err != nil {
				t.Fatalf("timeline writer with retry failed: %v", err)
			}
		})
	}
}

// Rejects new version-bound ratings, reports, observations, collection pinned
// versions, governance bindings and route publication continuations against a
// retired segment version, while keeping earlier version-bound overlays intact.
func TestRemoveSegmentVersionExternalIDRejections(t *testing.T) {
	db, ownerID := routeSubTypeTestDB(t)
	ctx := t.Context()

	_, snap1 := createRoutePublicationTestSnapshot(t, db, ownerID, "rejections v1")
	pub1, err := db.PublishRouteSnapshotAsCourse(ctx, model.PublishRouteSnapshotInput{
		RouteSnapshotID:     snap1.ID,
		ActorUserID:         ownerID,
		SourceRouteVersion:  snap1.SourceRouteVersion,
		PublishPolicy:       "new_course",
		EquivalenceDecision: "version_specific",
		Visibility:          "private",
		CompatibilityPreset: "standard",
		OperationID:         "retired-v1-" + uuid.NewString(),
	})
	if err != nil {
		t.Fatalf("publish v1: %v", err)
	}
	segID := pub1.CourseSegmentID
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, segID)
	})

	// Add an own v2 on top of the route course, attach a report & rating to v2
	// BEFORE removal, then remove v2.
	updated, err := updateSegmentWithState(t, db, segID, ownerID, false, model.SegmentUpdate{
		SegmentTypeMeta: new(json.RawMessage(`{"surface":"Asphalt"}`)),
		VersionChange:   changedSinceDaysAgo(2, false),
	})
	if err != nil {
		t.Fatalf("create own v2: %v", err)
	}
	v2ID := latestSegmentVersionID(t, db, segID)

	preReport, err := db.CreateTargetReport(ctx, ownerID, model.CreateTargetReportInput{
		SubjectKind:     "course",
		SubjectID:       segID,
		TargetVersionID: &v2ID,
		ReportType:      "condition",
		Visibility:      "private",
		Description:     "Pre-removal note on v2",
	})
	if err != nil {
		t.Fatalf("pre-removal CreateTargetReport: %v", err)
	}
	if _, err := db.CreateTargetUserContent(ctx, ownerID, model.CreateTargetUserContentInput{
		SubjectKind:     "course",
		SubjectID:       segID,
		TargetVersionID: &v2ID,
		ContentKind:     "rating",
		Payload:         json.RawMessage(`{"rating":4}`),
		Visibility:      "private",
	}); err != nil {
		t.Fatalf("pre-removal CreateTargetUserContent: %v", err)
	}

	if _, err := db.RemoveSegmentVersion(ctx, segID, v2ID, ownerID, model.SegmentVersionRemovalRequest{State: updated.State}); err != nil {
		t.Fatalf("RemoveSegmentVersion: %v", err)
	}

	// Pre-existing report on the retired version remains stored and readable.
	existingReport, err := db.GetTargetReport(ctx, ownerID, false, preReport.ID, nil)
	if err != nil || existingReport == nil || existingReport.ID != preReport.ID {
		t.Fatalf("pre-existing report on retired version = %+v, err=%v; want stored report", existingReport, err)
	}

	// New rating on the retired version is rejected.
	if _, err := db.CreateTargetUserContent(ctx, ownerID, model.CreateTargetUserContentInput{
		SubjectKind:     "course",
		SubjectID:       segID,
		TargetVersionID: &v2ID,
		ContentKind:     "rating",
		Payload:         json.RawMessage(`{"rating":5}`),
		Visibility:      "private",
	}); !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("rating on retired version err = %v, want ErrTargetNotFound", err)
	}

	// New report on the retired version is rejected.
	if _, err := db.CreateTargetReport(ctx, ownerID, model.CreateTargetReportInput{
		SubjectKind:     "course",
		SubjectID:       segID,
		TargetVersionID: &v2ID,
		ReportType:      "issue",
		Visibility:      "private",
		Description:     "Should fail",
	}); !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("report on retired version err = %v, want ErrTargetNotFound", err)
	}

	// New observation on the retired version is rejected.
	if _, err := db.CreateTargetActivityObservation(ctx, model.TargetOverlayActor{UserID: ownerID}, model.CreateTargetActivityObservationInput{
		SubjectKind:         "course",
		SubjectID:           segID,
		TargetVersionID:     &v2ID,
		ObservationType:     "visit",
		SourceType:          "manual",
		SourceID:            uuid.NewString(),
		SourceOccurrenceKey: "once",
		Visibility:          "private",
	}); !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("observation on retired version err = %v, want ErrTargetNotFound", err)
	}

	// Pinning the retired version in a collection is rejected.
	collection := createTargetCollectionFixture(t, db, ownerID, "retired pin check", "private", nil)
	bindingMode := "pinned_version"
	if _, err := db.AddTargetCollectionMember(ctx, ownerID, collection.ID, model.TargetCollectionMemberCreate{
		MemberKind:            "course",
		MemberID:              &segID,
		BindingMode:           &bindingMode,
		PinnedTargetVersionID: &v2ID,
		OriginKey:             "manual",
	}); !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("collection pinned retired version err = %v, want ErrTargetNotFound", err)
	}

	member, err := db.AddTargetCollectionMember(ctx, ownerID, collection.ID, model.TargetCollectionMemberCreate{
		MemberKind: "course", MemberID: &segID, OriginKey: "manual",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpdateTargetCollectionMember(ctx, ownerID, false, collection.ID, member.ID, model.TargetCollectionMemberUpdate{
		BindingMode: &bindingMode, PinnedTargetVersionID: &v2ID,
	}); !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("update collection pin: %v", err)
	}

	scope := createGovernanceScopeFixture(t, db, ownerID, "course", segID)
	if _, err := db.AddGovernanceScopeTargetBinding(ctx, ownerID, scope.ID, model.GovernanceScopeTargetBindingCreate{
		TargetKind: "course", TargetID: segID, TargetVersionID: &v2ID,
	}); !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("add governance binding: %v", err)
	}
	binding := addGovernanceBindingFixture(t, db, ownerID, scope.ID, "course", segID, "metadata")
	if _, err := db.UpdateGovernanceScopeTargetBinding(ctx, ownerID, scope.ID, binding.ID, model.GovernanceScopeTargetBindingUpdate{
		TargetVersionID: &v2ID,
	}); !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("update governance binding: %v", err)
	}

	// Route publication continuing from the retired version is rejected.
	_, snap2 := createRoutePublicationTestSnapshot(t, db, ownerID, "rejections continue")
	if _, err := db.PublishRouteSnapshotAsCourse(ctx, model.PublishRouteSnapshotInput{
		RouteSnapshotID:              snap2.ID,
		ActorUserID:                  ownerID,
		SourceRouteVersion:           snap2.SourceRouteVersion,
		PublishPolicy:                "continue_equivalence_group",
		Visibility:                   "private",
		CompatibilityPreset:          "standard",
		TargetPublicationID:          &pub1.ID,
		TargetCourseSegmentID:        &segID,
		TargetCourseSegmentVersionID: &v2ID,
		OperationID:                  "retired-continue-" + uuid.NewString(),
	}); !errors.Is(err, ErrRoutePublicationValidation) {
		t.Fatalf("route continuation on retired version err = %v, want ErrRoutePublicationValidation", err)
	}

	// Leaderboard scope=version for the retired version returns ErrSegmentNotFound (404).
	if _, err := db.GetSegmentLeaderboardWithQuery(ctx, model.SegmentLeaderboardQuery{
		SegmentID: segID,
		Scope:     "version",
		VersionID: v2ID,
	}); !errors.Is(err, ErrSegmentNotFound) {
		t.Fatalf("leaderboard scope=version on retired version err = %v, want ErrSegmentNotFound", err)
	}
}

func TestSegmentVersionEditableErrorPriority(t *testing.T) {
	for _, tc := range []struct {
		name    string
		current segmentUpdateState
		want    error
	}{
		{"map lift", segmentUpdateState{mapLift: true}, ErrSegmentOSMLift},
		{"checkpoint", segmentUpdateState{checkpoint: true}, ErrSegmentValidation},
		{"regular", segmentUpdateState{}, ErrSegmentVersionsReadOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkSegmentVersionEditable(&tc.current, segmentEditState{readOnly: true}); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}
