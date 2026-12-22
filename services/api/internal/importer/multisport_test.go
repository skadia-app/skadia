package importer

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/fusion"
	"github.com/skadia-app/skadia/services/api/internal/model"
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
		return e.svc.ProcessMultisport(e.ctx, e.user, legs, nil, hash, "", "fit", "profiles.fit", ImportMetadata{ConflictStrategy: strategy, StravaActivityID: id})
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
	if _, err := run("first", StrategyReplaceAll, 11223); err == nil || !strings.Contains(err.Error(), "different recordings") {
		t.Fatalf("expected conflicting recording identifiers to fail, got %v", err)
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
				result, err := e.svc.ProcessMultisport(e.ctx, e.user, legs, nil, "multi-trip", "", "fit", "trip.fit", ImportMetadata{GarminActivityID: 12345, ConflictStrategy: StrategySkip})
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
			ids, err := e.db.GetFusionQueueActivities(e.ctx, e.user, 0)
			if err != nil || !slices.Contains(ids, parentID) || !slices.Contains(ids, fullID) {
				t.Fatalf("missing recording in queue: %v, %v", ids, err)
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
	multi, err := e.svc.ProcessMultisport(e.ctx, e.user, []*model.ActivityData{leg, run}, nil, "legacy-window", "", "fit", "legs.fit", ImportMetadata{ConflictStrategy: StrategySkip})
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
