package importer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/fusion"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestMultisportRecordingIdentity(t *testing.T) {
	e := newIVEnv(t)
	makeLegs := func() []*model.ActivityData {
		return []*model.ActivityData{
			{FileFormat: "fit", SportType: "cycling", SubType: "mountain", StartedAt: ivStart, EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60},
			{FileFormat: "fit", SportType: "cycling", IsElectric: true, StartedAt: ivStart.Add(time.Minute), EndedAt: ivStart.Add(2 * time.Minute), ElapsedTimeS: 60},
		}
	}
	run := func(hash string, strategy ConflictStrategy, id int64) (*MultisportResult, error) {
		legs := makeLegs()
		if hash == "changed" {
			legs[0].AvgHeartRate = 143
		}
		return e.svc.ProcessMultisport(e.ctx, e.user, legs, nil, hash, "fit", "profiles.fit", ImportMetadata{ConflictStrategy: strategy, StravaActivityID: id})
	}
	legacy := makeLegs()[0]
	legacy.FileHash = "legacy"
	original, err := e.db.InsertActivity(e.ctx, e.user, legacy)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := run("legacy", StrategySkip, 0)
	if err != nil || duplicate.Status != "skipped" || duplicate.ParentID != original.ID || len(duplicate.Children) != 0 {
		t.Fatalf("legacy duplicate = %+v, %v", duplicate, err)
	}
	if _, err := run("legacy", StrategySkip, 11223); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var results [2]*MultisportResult
	var errs [2]error
	for i := range results {
		wg.Go(func() { results[i], errs[i] = run("first", StrategySkip, 45543) })
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || results[0].ParentID != results[1].ParentID || results[0].ParentCreated == results[1].ParentCreated {
		t.Fatalf("concurrent results %+v, %+v: %v", results[0], results[1], errs)
	}
	id := results[0].ParentID
	// The file decides if the ID belongs to another recording.
	if got, err := run("first", StrategySkip, 11223); err != nil || got.ParentID != id || !got.IDTaken {
		t.Fatalf("recording with the ID of another one = %+v, %v", got, err)
	}
	if held, err := e.db.GetActivityIDByStravaID(e.ctx, e.user, 11223); err != nil || held != original.ID {
		t.Fatalf("ID of the other recording moved to %q, %v", held, err)
	}
	for _, step := range []struct {
		strategy     ConflictStrategy
		status, hash string
	}{
		{StrategySkip, "skipped", "first"},
		{StrategyEnrichMissing, "enriched", "first"},
		{StrategyReplaceAll, "replaced", "changed"},
	} {
		got, err := run("changed", step.strategy, 45543)
		if err != nil || got.Status != step.status || got.ParentID != id || got.ParentCreated {
			t.Fatalf("%s result: %+v, %v", step.strategy, got, err)
		}
		parent, err := e.db.GetActivity(e.ctx, id)
		if err != nil || parent.FileHash == nil || *parent.FileHash != step.hash {
			t.Fatalf("%s original hash not preserved or replaced: %v", step.strategy, err)
		}
		legs, err := e.db.GetChildActivities(e.ctx, id)
		if err != nil || len(legs) != 2 {
			t.Fatalf("%s: %d legs, %v", step.strategy, len(legs), err)
		}
		for i, leg := range legs {
			if leg.ID != results[0].Children[i].ActivityID || leg.FileHash == nil || *leg.FileHash != MultisportSessionHash(step.hash, i) {
				t.Fatalf("%s: identity of leg %d changed", step.strategy, i)
			}
		}
		if step.strategy == StrategyEnrichMissing && (legs[0].AvgHeartRate == nil || *legs[0].AvgHeartRate != 143) {
			t.Fatal("missing data was not enriched")
		}
	}
}

// brick is a recording of a ride and a run, imported as the one or the other
// activity of a service.
type brick struct {
	*ivEnv
	hash string
}

func (b brick) process(strategy ConflictStrategy, meta ImportMetadata, describe ...func(legs []*model.ActivityData)) *MultisportResult {
	b.t.Helper()
	var legs []*model.ActivityData
	for i, sport := range []string{"cycling", "running"} {
		start := ivStart.Add(time.Duration(i) * time.Hour)
		legs = append(legs, &model.ActivityData{FileFormat: "fit", SportType: sport, StartedAt: start, EndedAt: start.Add(50 * time.Minute), ElapsedTimeS: 3000})
	}
	for _, d := range describe {
		d(legs)
	}
	meta.SourcePlatform, meta.ConflictStrategy, meta.PreserveExistingSport = "strava", strategy, true
	result, err := b.svc.ProcessMultisport(b.ctx, b.user, legs, nil, b.hash, "fit", "brick.fit", meta)
	if err != nil || len(result.Children) != 2 {
		b.t.Fatalf("%+v = %+v, %v", meta, result, err)
	}
	return result
}

// state lists Strava ID, commute flag and text of the recording and its legs.
func (b brick) state(parentID string) (state string) {
	b.t.Helper()
	if err := b.db.Pool.QueryRow(b.ctx, `SELECT string_agg(format('%s %s %s', COALESCE(strava_activity_id::text, '-'), is_commute, COALESCE(description, '-')), ', '
			ORDER BY parent_id NULLS FIRST, started_at)
		FROM activities WHERE user_id = $1 AND (id = $2 OR parent_id = $2)`, b.user, parentID).Scan(&state); err != nil {
		b.t.Fatal(err)
	}
	return state
}

func twoActivities(ride, run int64) ImportMetadata {
	return ImportMetadata{Legs: []RecordingLeg{{StravaActivityID: ride}, {StravaActivityID: run}}}
}

func describeLegs(legs []*model.ActivityData) {
	legs[0].Description, legs[1].Description, legs[1].IsCommute = "Synthetic ride", "Synthetic run", true
}

func TestLegsTakeTheirOwnDetails(t *testing.T) {
	b := brick{newIVEnv(t), "own"}
	const linked = "- f -, 71 f Synthetic ride, 72 t Synthetic run"
	created := b.process(StrategySkip, twoActivities(71, 72), describeLegs)
	if got := b.state(created.ParentID); got != linked {
		t.Errorf("new recording = %s, want %s", got, linked)
	}
	// What the user clears stays cleared once a leg is linked.
	b.exec(`UPDATE activities SET is_commute = false, description = '' WHERE user_id = $1`, b.user)
	again := b.process(StrategyEnrichMissing, twoActivities(71, 72), describeLegs)
	if got := b.state(created.ParentID); again.ParentID != created.ParentID || got != "- f , 71 f , 72 f " {
		t.Errorf("repeated import = %s", got)
	}
	// Another file of the same activities is found by the IDs of the legs.
	b.hash = "own again"
	if again = b.process(StrategyEnrichMissing, twoActivities(71, 72)); again.ParentID != created.ParentID {
		t.Error("the changed file created a second recording")
	}
}

// An earlier import linked the whole recording to one of the activities.
func TestLegsTakeTheirIDFromTheRecording(t *testing.T) {
	for strategy, want := range map[ConflictStrategy]string{
		StrategySkip:          "- f -, 71 f -, 72 f -",
		StrategyEnrichMissing: "- f -, 71 f Synthetic ride, 72 t Synthetic run",
	} {
		b := brick{newIVEnv(t), "earlier"}
		earlier := b.process(StrategySkip, ImportMetadata{StravaActivityID: 72})
		if got := b.state(earlier.ParentID); got != "72 f -, - f -, - f -" {
			t.Fatalf("earlier import = %s", got)
		}
		b.process(strategy, twoActivities(71, 72), describeLegs)
		if got := b.state(earlier.ParentID); got != want {
			t.Errorf("%s = %s, want %s", strategy, got, want)
		}
	}
}

// An earlier import finished only the first leg.
func TestInterruptedRecordingLinksFinishedLegs(t *testing.T) {
	b := brick{newIVEnv(t), "interrupted"}
	first := b.process(StrategySkip, ImportMetadata{StravaActivityID: 71})
	b.exec(`UPDATE activities SET import_pending_hash = file_hash WHERE user_id = $1 AND (id = $2 OR id = $3)`, b.user, first.ParentID, first.Children[1].ActivityID)
	resumed := b.process(StrategySkip, twoActivities(71, 72), describeLegs, func(legs []*model.ActivityData) { legs[0].Title = "Ride" })
	if got := b.state(first.ParentID); !resumed.Completed || got != "- f -, 71 f Synthetic ride, 72 t Synthetic run" {
		t.Errorf("recording = %s, %+v", got, resumed)
	}
	leg, err := b.db.GetActivity(b.ctx, first.Children[0].ActivityID)
	if err != nil || leg.Title == nil || *leg.Title != "Ride" {
		t.Errorf("linked leg = %+v, %v", leg, err)
	}
}

func TestRecordingGetsItsIDBackFromTheLegs(t *testing.T) {
	b := brick{newIVEnv(t), "whole"}
	first := b.process(StrategySkip, ImportMetadata{StravaActivityID: 71})
	meta := twoActivities(71, 72)
	meta.StravaActivityID = 70
	b.process(StrategySkip, meta)
	if got := b.state(first.ParentID); got != "70 f -, 71 f -, 72 f -" {
		t.Errorf("recording = %s", got)
	}
}

// Whoever deletes the recording but keeps its legs has two activities of their
// own. Another import must not leave a recording without legs next to them.
func TestRecordingWithoutItsLegsIsNotCreated(t *testing.T) {
	b := brick{newIVEnv(t), "kept legs"}
	first := b.process(StrategySkip, ImportMetadata{GarminActivityID: 81})
	if err := b.db.DeleteActivity(b.ctx, b.user, first.ParentID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		legs := []*model.ActivityData{{SportType: "cycling", StartedAt: ivStart}, {SportType: "running", StartedAt: ivStart.Add(time.Hour)}}
		if _, err := b.svc.ProcessMultisport(b.ctx, b.user, legs, nil, b.hash, "fit", "brick.fit", ImportMetadata{GarminActivityID: 81}); !errors.Is(err, ErrLegsKept) {
			t.Fatalf("import = %v, want %v", err, ErrLegsKept)
		}
		var count, unfinished int
		if err := b.db.Pool.QueryRow(b.ctx, `SELECT count(*), count(import_pending_hash) FROM activities WHERE user_id = $1`, b.user).Scan(&count, &unfinished); err != nil || count != 2 || unfinished != 0 {
			t.Errorf("%d activities, %d unfinished, %v; want the 2 legs", count, unfinished, err)
		}
	}
}

func TestLegOfAnotherActivityIsNotLinked(t *testing.T) {
	for name, holder := range map[string]func(e *ivEnv) string{
		"single activity": func(e *ivEnv) string {
			id, _ := e.importNew(&model.ActivityData{FileHash: "single", FileFormat: "fit", SportType: "running", StartedAt: ivStart.Add(24 * time.Hour), ElapsedTimeS: 60}, StrategySkip)
			return id
		},
		"part of a group the user made": func(e *ivEnv) string {
			var ids []string
			for i, hash := range []string{"first", "second"} {
				id, _ := e.importNew(&model.ActivityData{FileHash: hash, FileFormat: "fit", SportType: "running",
					StartedAt: ivStart.Add(time.Duration(24+i) * time.Hour), ElapsedTimeS: 60}, StrategySkip)
				ids = append(ids, id)
			}
			group := uuid.NewString()
			e.exec(`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'multisport', $3)`, group, e.user, ivStart.Add(24*time.Hour))
			e.exec(`UPDATE activities SET parent_id = $1 WHERE id = ANY($2)`, group, ids)
			return ids[0]
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := brick{newIVEnv(t), "shared"}
			held := holder(b.ivEnv)
			b.exec(`UPDATE activities SET strava_activity_id = 72 WHERE id = $1`, held)
			created := b.process(StrategySkip, twoActivities(71, 72))
			if got := b.state(created.ParentID); got != "- f -, 71 f -, - f -" || !created.ParentCreated {
				t.Errorf("recording = %s, %+v", got, created)
			}
			if created.IDTaken || created.Children[0].IDTaken || !created.Children[1].IDTaken {
				t.Errorf("taken = %v, %v, %v", created.IDTaken, created.Children[0].IDTaken, created.Children[1].IDTaken)
			}
			if id, err := b.db.GetActivityIDByStravaID(b.ctx, b.user, 72); err != nil || id != held {
				t.Errorf("ID is held by %q, %v", id, err)
			}
		})
	}
}

func TestMultisportRecordingDetection(t *testing.T) {
	// Two 600 m legs with a bike change in between. The second recorder
	// samples the exact same positions, exposing one-way identity matches.
	ride := func(from, to int, electric bool) *model.ActivityData {
		start := ivStart.Add(time.Duration(from) * time.Second)
		data := &model.ActivityData{
			FileFormat: "fit", SportType: "cycling", SubType: "mountain", IsElectric: electric,
			StartedAt: start, EndedAt: ivStart.Add(time.Duration(to) * time.Second),
			ElapsedTimeS: to - from, MovingTimeS: to - from, DistanceM: float64(to-from) * 5, HasGPS: true,
		}
		for i := from; i <= to; i++ {
			p := metresToLatLng(float64(i)*5, 0)
			data.Streams = append(data.Streams, model.StreamPoint{
				Time: ivStart.Add(time.Duration(i) * time.Second), Lat: &p.Lat, Lng: &p.Lng, SpeedMS: new(5.0),
			})
		}
		return data
	}
	for _, order := range []string{"full first", "multisport first"} {
		t.Run(order, func(t *testing.T) {
			e := newIVEnv(t)
			e.setSwitch(false)
			importFull := func() string {
				full := ride(0, 250, false)
				full.FileHash = "full-trip"
				id, status := e.importNew(full, StrategySkip)
				if status != "created" {
					t.Fatalf("full recording import = %s", status)
				}
				return id
			}
			importMulti := func() *MultisportResult {
				legs := []*model.ActivityData{ride(0, 120, false), ride(130, 250, true)}
				result, err := e.svc.ProcessMultisport(e.ctx, e.user, legs, nil, "multi-trip", "fit", "trip.fit", ImportMetadata{GarminActivityID: 12345, ConflictStrategy: StrategySkip})
				if err != nil || len(result.Children) != 2 {
					t.Fatalf("multisport import = %+v, %v", result, err)
				}
				return result
			}
			var fullID string
			if order == "full first" {
				fullID = importFull()
			}
			multi := importMulti()
			if order == "multisport first" {
				fullID = importFull()
			}
			parentID := multi.ParentID
			again := importMulti()
			if !multi.ParentCreated || again.ParentCreated || again.ParentID != parentID {
				t.Fatal("reimport must reuse the parent")
			}
			legs, err := e.db.GetChildActivities(e.ctx, parentID)
			if err != nil || len(legs) != 2 || legs[0].IsElectric || !legs[1].IsElectric {
				t.Fatalf("got %d legs, want two with their electric flags preserved: %v", len(legs), err)
			}
			for i, leg := range legs {
				if leg.ID != multi.Children[i].ActivityID || leg.ID != again.Children[i].ActivityID || leg.ID == fullID {
					t.Fatalf("leg %d was deduplicated against another recording", i)
				}
			}
			if id, err := e.db.GetActivityIDByGarminID(e.ctx, e.user, 12345); err != nil || id != parentID {
				t.Fatalf("platform ID should identify the parent, got %q, %v", id, err)
			}
			// A GPX export of a single leg is an exact duplicate. Even
			// replace must not turn a leg or its parent into the export.
			for i, start := range []int{0, 130} {
				export := ride(start, start+120, false)
				export.FileHash, export.FileFormat = "separate-export", "gpx"
				got, err := e.svc.ProcessActivity(e.ctx, e.user, export, nil, ImportMetadata{ConflictStrategy: StrategyReplaceAll})
				if err != nil || got.ActivityID != legs[i].ID || got.Status != "skipped" || got.ShouldPostProcess() || e.fileHash(legs[i].ID) != *legs[i].FileHash {
					t.Fatalf("standalone leg %d = %+v, %v", i, got, err)
				}
			}
			partial := ride(150, 210, false)
			partial.FileHash = "part-trip"
			partialID, status := e.importNew(partial, StrategySkip)
			if status != "created" {
				t.Fatalf("partial recording import = %s", status)
			}
			pass, err := e.db.LoadFusionPass(e.ctx, e.user, Tier2CompareVersion)
			if err != nil || !slices.ContainsFunc(pass.Pairs, func(p database.FusionPair) bool {
				return p.ActivityIDA == min(parentID, fullID) && p.ActivityIDB == max(parentID, fullID)
			}) {
				t.Fatalf("missing pair in the candidate search: %v, %v", pass.Pairs, err)
			}
			var pairs []model.PairData
			for _, ref := range []string{parentID, fullID, legs[0].ID, legs[1].ID} {
				matches, err := CheckTier2(e.ctx, e.db, e.user, ref, 75, 30)
				if err != nil {
					t.Fatal(err)
				}
				foundFull, foundPartial := false, false
				for _, m := range matches {
					if ref != fullID && (m.ActivityIDB == parentID || m.ActivityIDB == legs[0].ID || m.ActivityIDB == legs[1].ID) {
						t.Fatalf("recording matched itself: %+v", m)
					}
					switch ref {
					case parentID:
						pairs = append(pairs, model.PairData{ActivityIDA: ref, ActivityIDB: m.ActivityIDB, OverlapPercent: m.OverlapPercent})
						foundPartial = foundPartial || m.ActivityIDB == partialID && m.OverlapPercent < 75
						foundFull = foundFull || m.ActivityIDB == fullID && m.OverlapPercent >= 95
					case fullID:
						foundFull = foundFull || m.ActivityIDB == parentID && m.OverlapPercent >= 95
					}
				}
				if (ref == parentID && (!foundFull || !foundPartial)) || (ref == fullID && !foundFull) {
					t.Fatalf("missing full or partial match for %s: %+v", ref, matches)
				}
			}
			groups := fusion.BuildCliques(pairs, 75)
			if len(groups) != 1 || len(groups[0]) != 2 || !slices.Contains(groups[0], parentID) || !slices.Contains(groups[0], fullID) {
				t.Fatalf("only full recordings should form a group, got %v", groups)
			}
		})
	}
}

// Gear belongs to the part of the recording it was used on, never to the
// recording as well.
func TestMultisportAssignsGearToItsPart(t *testing.T) {
	e := newIVEnv(t)
	bike, err := e.db.CreateGear(e.ctx, e.user, &model.GearCreate{Name: "Synthetic bike", Type: "bike"})
	if err != nil {
		t.Fatal(err)
	}
	legs := []*model.ActivityData{
		{FileFormat: "fit", SportType: "running", StartedAt: ivStart, EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60, DistanceM: 200},
		{FileFormat: "fit", SportType: "cycling", StartedAt: ivStart.Add(time.Minute), EndedAt: ivStart.Add(2 * time.Minute), ElapsedTimeS: 60, DistanceM: 500},
	}
	if rest, open := AssignRecordedGear(legs, []model.Gear{*bike}, true, false); open || len(rest) > 0 {
		t.Fatal("gear left open")
	}
	result, err := e.svc.ProcessMultisport(e.ctx, e.user, legs, nil, "gear", "fit", "legs.fit", ImportMetadata{ConflictStrategy: StrategySkip})
	if err != nil {
		t.Fatal(err)
	}
	var activity string
	var count int
	if err := e.db.Pool.QueryRow(e.ctx, `SELECT count(*),min(activity_id::text) FROM activity_gear_assignments WHERE user_id=$1`, e.user).Scan(&count, &activity); err != nil {
		t.Fatal(err)
	}
	if count != 1 || activity != result.Children[1].ActivityID {
		t.Fatalf("%d assignments, first on %s", count, activity)
	}
	stored, err := e.db.GetGear(e.ctx, bike.ID)
	if err != nil || stored.TotalDistanceM != 500 {
		t.Fatalf("usage counted %v, %v", stored.TotalDistanceM, err)
	}
}

func TestTier1LegacyLegComparesWallTime(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	end := ivStart.Add(7*time.Hour + 40*time.Second)
	leg := &model.ActivityData{FileFormat: "gpx", SportType: "cycling", StartedAt: ivStart, EndedAt: end, ElapsedTimeS: 40, HasGPS: true}
	for i := 0; i <= 40; i++ {
		at := ivStart.Add(time.Duration(i) * time.Second)
		if i > 20 {
			at = at.Add(7 * time.Hour)
		}
		p := metresToLatLng(float64(i)*5, 0)
		leg.Streams = append(leg.Streams, model.StreamPoint{Time: at, Lat: &p.Lat, Lng: &p.Lng})
	}
	run := &model.ActivityData{FileFormat: "fit", SportType: "running", StartedAt: end, EndedAt: end.Add(time.Hour), ElapsedTimeS: 3600}
	multi, err := e.svc.ProcessMultisport(e.ctx, e.user, []*model.ActivityData{leg, run}, nil, "legacy-window", "fit", "legs.fit", ImportMetadata{ConflictStrategy: StrategySkip})
	if err != nil || len(multi.Children) != 2 {
		t.Fatalf("import: %+v, %v", multi, err)
	}
	export := *leg
	export.FileHash = "standalone"
	export.ElapsedTimeS = int(end.Sub(ivStart).Seconds())
	match, err := CheckTier1(e.ctx, e.db, e.user, nil, &export, 0, 0, 0)
	if err != nil || match == nil || match.Confidence != "gps_identity" || match.ExistingActivityID != multi.Children[0].ActivityID {
		t.Fatalf("leg match: %+v, %v", match, err)
	}
	// A complete export has identical GPS when the second discipline is indoors.
	export.EndedAt = run.EndedAt
	export.ElapsedTimeS += run.ElapsedTimeS
	if match, err := CheckTier1(e.ctx, e.db, e.user, nil, &export, 0, 0, 0); err != nil || match != nil {
		t.Fatalf("entire recording matched a leg: %+v, %v", match, err)
	}
}

func TestProcessMultisportDefersStoreOriginalAndAppliesParentGear(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	storeDir := t.TempDir()
	ufs := shadowfs.NewUnifiedShadowFS(e.db.Pool, shadowfs.NewLocalBackend(storeDir), nil, "local", storeDir, shadowfs.NewSchemaRenderer(), nil, 50<<20, "", "", "")
	e.svc.ShadowFS = ufs

	gear, err := e.db.CreateGear(e.ctx, e.user, &model.GearCreate{Name: "Triathlon Bike", Type: "bike"})
	if err != nil {
		t.Fatalf("CreateGear: %v", err)
	}

	var storeCalls int
	storeOriginal := func(ctx context.Context, owner, previous string) (shadowfs.FileRecord, error) {
		storeCalls++
		return e.original("test")(ctx, owner, previous)
	}
	makeLegs := func() []*model.ActivityData {
		return []*model.ActivityData{
			{FileFormat: "fit", SportType: "cycling", StartedAt: ivStart, EndedAt: ivStart.Add(2 * time.Minute), ElapsedTimeS: 120, MovingTimeS: 120, DistanceM: 1000},
			{FileFormat: "fit", SportType: "running", StartedAt: ivStart.Add(3 * time.Minute), EndedAt: ivStart.Add(5 * time.Minute), ElapsedTimeS: 120, MovingTimeS: 120, DistanceM: 500},
		}
	}

	first, err := e.svc.ProcessMultisport(e.ctx, e.user, makeLegs(), nil, finishHash("test"), "fit", "multi.fit", ImportMetadata{
		GarminActivityID: 777001,
		SourcePlatform:   "garmin",
		ConflictStrategy: StrategyEnrichMissing,
		ImportGearIDs:    []string{gear.ID},
		SaveOriginal:     storeOriginal,
	})
	if err != nil {
		t.Fatalf("first ProcessMultisport: %v", err)
	}
	if !first.ParentCreated || storeCalls != 1 {
		t.Fatalf("first import ParentCreated=%v storeCalls=%d, want true and 1", first.ParentCreated, storeCalls)
	}

	parent, err := e.db.GetActivity(e.ctx, first.ParentID)
	if err != nil {
		t.Fatalf("GetActivity parent: %v", err)
	}
	if parent.FileID == nil || *parent.FileID == "" {
		t.Fatal("parent FileID is nil after StoreOriginal")
	}
	if parent.GearID == nil || *parent.GearID != gear.ID {
		t.Fatalf("parent GearID = %v, want %q", parent.GearID, gear.ID)
	}

	// Duplicate re-imports (skip and enrich_missing) must NOT call StoreOriginal again.
	for _, strategy := range []ConflictStrategy{StrategySkip, StrategyEnrichMissing} {
		dup, err := e.svc.ProcessMultisport(e.ctx, e.user, makeLegs(), nil, finishHash("test"), "fit", "multi.fit", ImportMetadata{
			GarminActivityID: 777001,
			SourcePlatform:   "garmin",
			ConflictStrategy: strategy,
			ImportGearIDs:    []string{gear.ID},
			SaveOriginal:     storeOriginal,
		})
		if err != nil {
			t.Fatalf("duplicate ProcessMultisport(%s): %v", strategy, err)
		}
		if dup.ParentCreated || dup.ParentID != first.ParentID || !dup.RecordingStored || dup.RecordingReplaced {
			t.Fatalf("duplicate (%s) = %+v, want existing parent %s", strategy, dup, first.ParentID)
		}
		if storeCalls != 1 {
			t.Fatalf("storeCalls after duplicate (%s) = %d, want 1", strategy, storeCalls)
		}
	}
	for _, update := range []string{"status='archived'", "status='active', file_hash='mismatch'"} {
		e.exec("UPDATE user_files SET "+update+" WHERE id=$1", *parent.FileID)
		res, err := e.svc.ProcessMultisport(e.ctx, e.user, makeLegs(), nil, finishHash("test"), "fit", "multi.fit", ImportMetadata{ConflictStrategy: StrategySkip})
		if err != nil || res.RecordingStored || res.RecordingReplaced {
			t.Fatalf("invalid original: %+v %v", res, err)
		}
	}
}

func TestRepeatedMultisportImportFillsOnlyMissingGear(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	var gear []string
	for _, name := range []string{"First bike", "Second bike"} {
		item, err := e.db.CreateGear(e.ctx, e.user, &model.GearCreate{Name: name, Type: "bike"})
		if err != nil {
			t.Fatal(err)
		}
		gear = append(gear, item.ID)
	}
	run := func(hash string, meta ImportMetadata, legGear ...string) *MultisportResult {
		t.Helper()
		legs := []*model.ActivityData{
			{FileFormat: "fit", SportType: "cycling", StartedAt: ivStart, EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60},
			{FileFormat: "fit", SportType: "running", StartedAt: ivStart.Add(time.Minute), EndedAt: ivStart.Add(2 * time.Minute), ElapsedTimeS: 60},
		}
		for i, id := range legGear {
			legs[i].ImportGearIDs = []string{id}
		}
		meta.SourcePlatform = "garmin"
		if meta.ConflictStrategy == "" {
			meta.ConflictStrategy = StrategyEnrichMissing
		}
		result, err := e.svc.ProcessMultisport(e.ctx, e.user, legs, nil, hash, "fit", "multi.fit", meta)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	assigned := func(activityID string) (ids []string) {
		t.Helper()
		if err := e.db.Pool.QueryRow(e.ctx, `SELECT COALESCE(array_agg(gear_id::text ORDER BY gear_id), '{}') FROM activity_gear_assignments WHERE activity_id = $1`, activityID).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		return ids
	}

	const garminID = 880001
	recording := run("repeated", ImportMetadata{GarminActivityID: garminID, ImportGearIDs: gear[:1]})
	run("repeated", ImportMetadata{ImportGearIDs: gear[1:]})
	if got := assigned(recording.ParentID); !slices.Equal(got, gear[:1]) {
		t.Errorf("gear of the recording = %v, want it unchanged", got)
	}
	for _, id := range gear {
		run("repeated", ImportMetadata{}, id)
		run("other file", ImportMetadata{GarminActivityID: garminID, ConflictStrategy: StrategyReplaceAll}, id)
		if got := assigned(recording.Children[0].ActivityID); len(got) != 0 {
			t.Errorf("gear of a leg = %v, want none beside the recording's", got)
		}
	}

	// Another file of the same recording fills in the missing gear of a leg,
	// and the recording does not repeat gear a leg already has.
	if _, err := e.db.Pool.Exec(e.ctx, `DELETE FROM activity_gear_assignments WHERE activity_id = $1`, recording.ParentID); err != nil {
		t.Fatal(err)
	}
	run("third file", ImportMetadata{GarminActivityID: garminID}, gear[1])
	if got := assigned(recording.Children[0].ActivityID); !slices.Equal(got, gear[1:]) {
		t.Errorf("gear of a leg = %v, want %v", got, gear[1:])
	}
	for _, id := range gear {
		run("third file", ImportMetadata{GarminActivityID: garminID, ImportGearIDs: []string{id}})
		if got := assigned(recording.ParentID); len(got) != 0 {
			t.Errorf("gear of the recording = %v, want none beside the leg's", got)
		}
	}

	// A recording stored as one activity takes the gear of its legs.
	single := &model.ActivityData{FileFormat: "fit", FileHash: "single", SportType: "cycling", StartedAt: ivStart.Add(48 * time.Hour), ElapsedTimeS: 120}
	stored, err := e.db.InsertActivity(e.ctx, e.user, single)
	if err != nil {
		t.Fatal(err)
	}
	if result := run("single", ImportMetadata{}, gear[0], gear[1]); result.ParentID != stored.ID || result.Status != "enriched" {
		t.Fatalf("result = %+v, want the stored activity enriched", result)
	}
	want := slices.Sorted(slices.Values(gear))
	if got := assigned(stored.ID); !slices.Equal(got, want) {
		t.Errorf("gear = %v, want %v", got, want)
	}
}

func TestRepeatedMultisportImportAddsMissingSportDetails(t *testing.T) {
	e := newIVEnv(t)
	run := func(ride, walk model.ActivityData) *MultisportResult {
		t.Helper()
		legs := []*model.ActivityData{&ride, &walk}
		for i, leg := range legs {
			leg.FileFormat, leg.ElapsedTimeS = "fit", 60
			leg.StartedAt = ivStart.Add(time.Duration(i) * time.Minute)
			leg.EndedAt = leg.StartedAt.Add(time.Minute)
		}
		result, err := e.svc.ProcessMultisport(e.ctx, e.user, legs, nil, "leg details", "fit", "multi.fit",
			ImportMetadata{SourcePlatform: "garmin", ConflictStrategy: StrategyEnrichMissing, PreserveExistingSport: true})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	recording := run(model.ActivityData{SportType: "cycling"}, model.ActivityData{SportType: "running", SubType: "trail"})
	run(model.ActivityData{SportType: "cycling", SubType: "mountain", IsElectric: true}, model.ActivityData{SportType: "running", SubType: "track"})
	for i, want := range []string{"cycling mountain true", "running trail false"} {
		got, err := e.db.GetActivity(e.ctx, recording.Children[i].ActivityID)
		if err != nil {
			t.Fatal(err)
		}
		if have := fmt.Sprintf("%s %s %t", got.SportType, *got.SubType, got.IsElectric); have != want {
			t.Errorf("leg %d = %s, want %s", i+1, have, want)
		}
	}
}

func TestMovingTimeFollowsKeptSport(t *testing.T) {
	e := newIVEnv(t)
	stored, err := e.db.InsertActivity(e.ctx, e.user, &model.ActivityData{
		FileFormat: "gpx", FileHash: "kept-sport", SportType: "hiking", StartedAt: ivStart, ElapsedTimeS: ivDurationS,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Slow walking counts as moving on a hike, but not on a ride.
	points := make([]model.StreamPoint, 0, 361)
	for i := range 361 {
		points = append(points, model.StreamPoint{
			Time: ivStart.Add(time.Duration(i*10) * time.Second), Lat: new(ivLat0 + 3*float64(i)/geo.MetersPerDegreeLat), Lng: new(ivLng0),
		})
	}
	data := &model.ActivityData{FileFormat: "gpx", FileHash: "kept-sport", SportType: "cycling", StartedAt: ivStart, ElapsedTimeS: ivDurationS, HasGPS: true, Streams: points}
	hiking := activityutil.StreamMovingTime(points, "hiking", "", ivDurationS)
	if hiking == activityutil.StreamMovingTime(points, "cycling", "", ivDurationS) {
		t.Fatal("the points do not tell the sports apart")
	}
	check := func(how string) {
		t.Helper()
		got, err := e.db.GetActivity(e.ctx, stored.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.SportType != "hiking" || got.MovingTimeS == nil || *got.MovingTimeS != hiking {
			t.Errorf("%s: sport %s with moving time %v, want hiking with %d", how, got.SportType, got.MovingTimeS, hiking)
		}
	}
	enriched := *data
	if _, err := EnrichActivity(e.ctx, e.db, stored.ID, &enriched); err != nil {
		t.Fatal(err)
	}
	check("enriched")
	if _, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, ImportMetadata{SourcePlatform: "garmin", ConflictStrategy: StrategyReplaceAll, PreserveExistingSport: true}); err != nil {
		t.Fatal(err)
	}
	check("replaced")
}
