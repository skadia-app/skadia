package importer

import (
	"encoding/json"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// gearEnv imports recorded gear for one account, before or after the switch to
// the workshop.
type gearEnv struct {
	*ivEnv
	switched bool
	names    map[string]string
}

func inBothGearStates(t *testing.T, test func(e gearEnv)) {
	for _, switched := range []bool{false, true} {
		t.Run(fmt.Sprintf("switched=%v", switched), func(t *testing.T) {
			e := gearEnv{ivEnv: newIVEnv(t), switched: switched, names: map[string]string{}}
			if switched {
				e.commit(database.WorkshopChange{Kind: "takeover", At: time.Now().UTC(), Target: database.WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)})
			}
			test(e)
		})
	}
}

func (e gearEnv) commit(changes ...database.WorkshopChange) {
	e.t.Helper()
	revision := "0"
	if view, err := e.db.WorkshopView(e.ctx, e.user, database.WorkshopQuery{}); err == nil {
		revision = view.Revision
	}
	r := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: revision, Changes: changes}
	preview, err := e.db.PreviewWorkshop(e.ctx, e.user, r)
	if err != nil {
		e.t.Fatal(err)
	}
	r.Digest = preview.Digest
	if _, err := e.db.CommitWorkshop(e.ctx, e.user, r); err != nil {
		e.t.Fatalf("%v: %+v", err, preview.Issues)
	}
}

func (e gearEnv) gear(name, gearType string) string {
	e.t.Helper()
	id, _, err := e.db.ImportGarminGear(e.ctx, e.user, []string{uuid.NewString()}, &model.GearCreate{Name: name, Type: gearType}, false, true)
	if err != nil {
		e.t.Fatal(err)
	}
	e.names[id] = name
	return id
}

func (e gearEnv) ride(start time.Time, gear ...string) *model.ActivityData {
	return &model.ActivityData{FileHash: "ride-" + start.Format(time.RFC3339), FileFormat: "fit", SportType: "cycling",
		StartedAt: start, EndedAt: start.Add(time.Minute), ElapsedTimeS: 60, DistanceM: 500, ImportGearIDs: gear}
}

func (e gearEnv) importAgain(data *model.ActivityData, strategy ConflictStrategy) string {
	e.t.Helper()
	res, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, ImportMetadata{SourcePlatform: "garmin", ConflictStrategy: strategy})
	if err != nil {
		e.t.Fatal(err)
	}
	return res.ActivityID
}

// roles returns the role of each item in the table, by name.
func (e gearEnv) roles(table, activity string) map[string]string {
	e.t.Helper()
	rows, err := e.db.Pool.Query(e.ctx, `SELECT gear_id::text, coalesce(to_jsonb(r)->>'role_key','primary') FROM `+table+` r WHERE activity_id=$1`, activity)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]string{}
	var id, role string
	if _, err := pgx.ForEachRow(rows, []any{&id, &role}, func() error {
		out[e.names[id]] = role
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e gearEnv) want(step, activity string, assigned, proposed map[string]string) {
	e.t.Helper()
	if got := e.roles("activity_gear_assignments", activity); !maps.Equal(got, assigned) {
		e.t.Errorf("%s: assigned %v, want %v", step, got, assigned)
	}
	if got := e.roles("workshop_assignment_reviews", activity); !maps.Equal(got, proposed) {
		e.t.Errorf("%s: proposed %v, want %v", step, got, proposed)
	}
}

type gearRoles = map[string]string

// Shoes that are already on the activity are not offered as its main gear once
// the user has taken the bike off.
func TestRecordedGearAfterRemovedPrimary(t *testing.T) {
	inBothGearStates(t, func(e gearEnv) {
		data := e.ride(ivStart, e.gear("bike", "bike"), e.gear("shoes", "shoes"))
		id, _ := e.importNew(data, StrategySkip)
		e.want("first import", id, gearRoles{"bike": "primary", "shoes": "worn"}, gearRoles{})
		rows, err := e.db.ListActivityGearAssignments(e.ctx, e.user, id)
		if err != nil {
			e.t.Fatal(err)
		}
		if err := e.db.RemoveActivityGearAssignment(e.ctx, e.user, id, rows[0].ID); err != nil {
			e.t.Fatal(err)
		}
		for _, strategy := range []ConflictStrategy{StrategySkip, StrategyEnrichMissing} {
			e.importAgain(data, strategy)
			e.want("after removal, "+string(strategy), id, gearRoles{"shoes": "worn"}, gearRoles{})
		}
	})
}

// Confirming one recorded item leaves the others open with their own role.
func TestRecordedGearConfirmedOneByOne(t *testing.T) {
	inBothGearStates(t, func(e gearEnv) {
		if !e.switched {
			return // nothing is proposed before the switch
		}
		start := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
		bike, shoes, helmet := e.gear("bike", "bike"), e.gear("shoes", "shoes"), e.gear("helmet", "helmet")
		data := e.ride(start)
		id, _ := e.importNew(data, StrategySkip)
		data.ImportGearIDs = []string{shoes, bike, helmet}
		e.importAgain(data, StrategySkip)
		e.want("import", id, gearRoles{}, gearRoles{"bike": "primary", "shoes": "worn", "helmet": "worn"})

		order := int64(0)
		confirm := func(decision string, items ...string) {
			e.t.Helper()
			var changes []database.WorkshopChange
			for _, item := range items {
				target := database.WorkshopRef{Kind: "gear", ID: item}
				review, _ := json.Marshal(map[string]any{"review": map[string]string{"activityId": id, "decision": decision}})
				changes = append(changes,
					database.WorkshopChange{Kind: "status", At: start.Add(-time.Hour), Order: order, Target: target, Data: json.RawMessage(`{"state":"active"}`)},
					database.WorkshopChange{Kind: "assignmentReview", At: time.Now().UTC(), Order: order + 1, Target: target, Data: review})
				order += 2
			}
			e.commit(changes...)
		}
		confirm("approve", bike)
		e.want("bike confirmed", id, gearRoles{"bike": "primary"}, gearRoles{"shoes": "worn", "helmet": "worn"})
		view, err := e.db.WorkshopView(e.ctx, e.user, database.WorkshopQuery{Section: "proposals"})
		if err != nil || len(view.Proposals) != 2 {
			e.t.Fatalf("open proposals %+v, %v", view.Proposals, err)
		}
		confirm("approve", shoes)
		confirm("reject", helmet)
		e.want("all decided", id, gearRoles{"bike": "primary", "shoes": "worn"}, gearRoles{})
		e.importAgain(data, StrategySkip)
		e.want("next import", id, gearRoles{"bike": "primary", "shoes": "worn"}, gearRoles{})
		for _, item := range []string{bike, shoes} {
			if stored, err := e.db.GetGear(e.ctx, item); err != nil || stored.TotalDistanceM != 500 {
				e.t.Errorf("%s counts %v, %v", e.names[item], stored.TotalDistanceM, err)
			}
		}
	})
}

// Gear that was put away at the time is left out, and only a comparable item
// takes its place.
func TestRecordedGearPutAway(t *testing.T) {
	inBothGearStates(t, func(e gearEnv) {
		if !e.switched {
			return // there is no recorded status before the switch
		}
		bike, spare, shoes := e.gear("bike", "bike"), e.gear("spare", "bike"), e.gear("shoes", "shoes")
		e.commit(database.WorkshopChange{Kind: "status", At: time.Now().UTC(), Target: database.WorkshopRef{Kind: "gear", ID: bike}, Data: json.RawMessage(`{"state":"stored"}`)})
		id, _ := e.importNew(e.ride(ivStart, bike, shoes), StrategySkip)
		e.want("bike stored", id, gearRoles{"shoes": "worn"}, gearRoles{})
		id, _ = e.importNew(e.ride(ivStart.Add(24*time.Hour), bike, shoes, spare), StrategySkip)
		e.want("spare bike", id, gearRoles{"spare": "primary", "shoes": "worn"}, gearRoles{})
	})
}

// A recording and its legs share their gear: an item of the recording is not
// offered or linked again on a leg, and other gear there does not keep a leg
// from getting its own.
func TestRecordedGearOfLegs(t *testing.T) {
	inBothGearStates(t, func(e gearEnv) {
		bike, helmet := e.gear("bike", "bike"), e.gear("helmet", "helmet")
		run := func(strategy ConflictStrategy, whole []string, leg ...string) (*MultisportResult, *model.ActivityData) {
			e.t.Helper()
			legs := []*model.ActivityData{
				{FileFormat: "fit", SportType: "cycling", StartedAt: ivStart, EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60, DistanceM: 500, ImportGearIDs: leg},
				{FileFormat: "fit", SportType: "running", StartedAt: ivStart.Add(time.Minute), EndedAt: ivStart.Add(2 * time.Minute), ElapsedTimeS: 60, DistanceM: 200},
			}
			result, err := e.svc.ProcessMultisport(e.ctx, e.user, legs, nil, "legs", "", "fit", "legs.fit", ImportMetadata{SourcePlatform: "garmin", ConflictStrategy: strategy, ImportGearIDs: whole})
			if err != nil {
				e.t.Fatal(err)
			}
			return result, legs[0]
		}
		first, _ := run(StrategySkip, []string{helmet})
		recording, leg := first.ParentID, first.Children[0].ActivityID
		role := e.roles("activity_gear_assignments", recording)["helmet"]
		run(StrategyEnrichMissing, []string{helmet}, helmet)
		e.want("gear of the recording", leg, gearRoles{}, gearRoles{})
		run(StrategySkip, []string{helmet}, helmet)
		e.want("gear of the recording, skip", leg, gearRoles{}, gearRoles{})
		run(StrategyEnrichMissing, []string{helmet}, bike)
		e.want("gear of the leg", leg, gearRoles{"bike": "primary"}, gearRoles{})
		e.want("recording", recording, gearRoles{"helmet": role}, gearRoles{})
	})
}

// The gear chosen for a whole recording, or for a leg, stands for what an
// export names of the same kind. A ride never counts for two bikes. Unlike
// gear is added, and every leg can have its own shoes.
func TestRecordedGearNextToChosenGear(t *testing.T) {
	importLegs := func(e gearEnv, strategy ConflictStrategy, whole []string, leg ...string) (*MultisportResult, error) {
		legs := []*model.ActivityData{
			{FileFormat: "fit", SportType: "cycling", StartedAt: ivStart, EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60, DistanceM: 500, ImportGearIDs: leg},
			{FileFormat: "fit", SportType: "running", StartedAt: ivStart.Add(time.Minute), EndedAt: ivStart.Add(2 * time.Minute), ElapsedTimeS: 60, DistanceM: 200},
		}
		return e.svc.ProcessMultisport(e.ctx, e.user, legs, nil, "chosen", "", "fit", "legs.fit", ImportMetadata{SourcePlatform: "garmin", ConflictStrategy: strategy, ImportGearIDs: whole})
	}
	run := func(e gearEnv, strategy ConflictStrategy, whole []string, leg ...string) (recording, ride string) {
		e.t.Helper()
		result, err := importLegs(e, strategy, whole, leg...)
		if err != nil {
			e.t.Fatal(err)
		}
		return result.ParentID, result.Children[0].ActivityID
	}
	choose := func(e gearEnv, activity, gear string) {
		e.t.Helper()
		if _, err := e.db.SetActivityPrimaryGear(e.ctx, e.user, activity, gear); err != nil {
			e.t.Fatal(err)
		}
	}
	distances := func(e gearEnv, want map[string]float64) {
		e.t.Helper()
		for id, distance := range want {
			if stored, err := e.db.GetGear(e.ctx, id); err != nil || stored.TotalDistanceM != distance {
				e.t.Errorf("%s counts %v, want %v (%v)", e.names[id], stored.TotalDistanceM, distance, err)
			}
		}
	}
	t.Run("for the recording", func(t *testing.T) {
		inBothGearStates(t, func(e gearEnv) {
			bike, other := e.gear("bike", "bike"), e.gear("other", "bike.road")
			shoes, helmet := e.gear("shoes", "shoes"), e.gear("helmet", "helmet")
			recording, leg := run(e, StrategySkip, nil)
			choose(e, recording, other)
			run(e, StrategySkip, nil, bike)
			run(e, StrategyEnrichMissing, nil, bike)
			e.want("bike of the leg", leg, gearRoles{}, gearRoles{})
			run(e, StrategyEnrichMissing, nil, bike, shoes, helmet)
			e.want("shoes and helmet of the leg", leg, gearRoles{"shoes": "worn", "helmet": "worn"}, gearRoles{})
			e.want("recording", recording, gearRoles{"other": "primary"}, gearRoles{})
			distances(e, map[string]float64{other: 700, bike: 0, shoes: 500, helmet: 500})
		})
	})
	t.Run("for a leg", func(t *testing.T) {
		inBothGearStates(t, func(e gearEnv) {
			bike, other, helmet := e.gear("bike", "bike"), e.gear("other", "bike.road"), e.gear("helmet", "helmet")
			recording, leg := run(e, StrategySkip, nil)
			choose(e, leg, other)
			run(e, StrategySkip, []string{bike})
			e.want("bike of the recording", recording, gearRoles{}, gearRoles{})
			run(e, StrategyEnrichMissing, []string{bike, helmet})
			e.want("leg", leg, gearRoles{"other": "primary"}, gearRoles{})
			if got := e.roles("activity_gear_assignments", recording); got["bike"] != "" || got["helmet"] == "" {
				e.t.Errorf("gear of the recording %v", got)
			}
			distances(e, map[string]float64{other: 500, bike: 0, helmet: 700})
		})
	})
	t.Run("shoes per leg", func(t *testing.T) {
		inBothGearStates(t, func(e gearEnv) {
			shoes, spare := e.gear("shoes", "shoes"), e.gear("spare", "shoes")
			_, leg := run(e, StrategySkip, []string{shoes})
			run(e, StrategyEnrichMissing, []string{shoes}, spare)
			if got := e.roles("activity_gear_assignments", leg); got["spare"] == "" {
				e.t.Errorf("gear of the leg %v", got)
			}
		})
	})
	t.Run("of another kind", func(t *testing.T) {
		inBothGearStates(t, func(e gearEnv) {
			bike, skis := e.gear("bike", "bike"), e.gear("skis", "ski")
			recording, leg := run(e, StrategySkip, nil)
			choose(e, recording, bike)
			run(e, StrategyEnrichMissing, nil, skis)
			e.want("leg", leg, gearRoles{"skis": "primary"}, gearRoles{})
			e.want("recording", recording, gearRoles{"bike": "primary"}, gearRoles{})
			distances(e, map[string]float64{bike: 700, skis: 500})
		})
	})
	t.Run("bike and skis next to a bike", func(t *testing.T) {
		inBothGearStates(t, func(e gearEnv) {
			bike, other, skis := e.gear("bike", "bike"), e.gear("other", "bike.road"), e.gear("skis", "ski")
			recording, leg := run(e, StrategySkip, nil)
			choose(e, recording, other)
			run(e, StrategyEnrichMissing, nil, bike, skis)
			e.want("leg", leg, gearRoles{"skis": "additional"}, gearRoles{})
			e.want("recording", recording, gearRoles{"other": "primary"}, gearRoles{})
			distances(e, map[string]float64{other: 700, bike: 0, skis: 500})
		})
	})
	t.Run("shoes chosen for the recording", func(t *testing.T) {
		inBothGearStates(t, func(e gearEnv) {
			running, spare, cycling := e.gear("running", "shoes.running"), e.gear("spare", "shoes.running"), e.gear("cycling", "shoes.cycling")
			recording, leg := run(e, StrategySkip, nil)
			choose(e, recording, running)
			run(e, StrategyEnrichMissing, nil, spare)
			e.want("shoes of the same type", leg, gearRoles{}, gearRoles{})
			run(e, StrategyEnrichMissing, nil, cycling)
			e.want("shoes of another type", leg, gearRoles{"cycling": "primary"}, gearRoles{})
			distances(e, map[string]float64{running: 700, spare: 0, cycling: 500})
		})
	})
	t.Run("of another kind on a leg", func(t *testing.T) {
		inBothGearStates(t, func(e gearEnv) {
			bike, skis := e.gear("bike", "bike"), e.gear("skis", "ski")
			recording, leg := run(e, StrategySkip, nil)
			choose(e, leg, skis)
			run(e, StrategyEnrichMissing, []string{bike})
			e.want("recording", recording, gearRoles{"bike": "primary"}, gearRoles{})
			e.want("leg", leg, gearRoles{"skis": "primary"}, gearRoles{})
		})
	})
	t.Run("first import", func(t *testing.T) {
		inBothGearStates(t, func(e gearEnv) {
			bike, other := e.gear("bike", "bike"), e.gear("other", "bike.road")
			recording, leg := run(e, StrategySkip, []string{bike}, other)
			e.want("leg", leg, gearRoles{"other": "primary"}, gearRoles{})
			e.want("recording", recording, gearRoles{"bike": "primary"}, gearRoles{})
		})
	})
	// The user chooses a bike while an import with another one is running. The
	// import has to see it, whichever part of the recording it is for.
	for _, chosenFor := range []string{"leg", "recording"} {
		for _, strategy := range []ConflictStrategy{StrategySkip, StrategyEnrichMissing} {
			t.Run("while importing, for a "+chosenFor+", "+string(strategy), func(t *testing.T) {
				inBothGearStates(t, func(e gearEnv) {
					bike, other := e.gear("bike", "bike"), e.gear("other", "bike.road")
					recording, leg := run(e, StrategySkip, nil)
					chosen, named, whole, part := leg, recording, []string{bike}, []string(nil)
					if chosenFor == "recording" {
						chosen, named, whole, part = recording, leg, nil, []string{bike}
					}
					tx, err := e.db.Pool.Begin(e.ctx)
					if err != nil {
						e.t.Fatal(err)
					}
					defer tx.Rollback(e.ctx)
					if err := database.LockWorkshopAssignmentsTx(e.ctx, tx, e.user); err != nil {
						e.t.Fatal(err)
					}
					done := make(chan error, 1)
					go func() {
						_, err := importLegs(e, strategy, whole, part...)
						done <- err
					}()
					deadline := time.Now().Add(10 * time.Second)
					for waiting := false; !waiting; time.Sleep(10 * time.Millisecond) {
						if err := tx.QueryRow(e.ctx, `SELECT EXISTS (SELECT FROM pg_locks WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
							e.t.Fatal(err)
						}
						if time.Now().After(deadline) {
							e.t.Fatal("the import did not wait for the workshop lock")
						}
					}
					if _, err := tx.Exec(e.ctx, `INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES ($1,$2,$3,'primary','user')`, e.user, chosen, other); err != nil {
						e.t.Fatal(err)
					}
					if err := tx.Commit(e.ctx); err != nil {
						e.t.Fatal(err)
					}
					if err := <-done; err != nil {
						e.t.Fatal(err)
					}
					e.want("import", named, gearRoles{}, gearRoles{})
					e.want("choice", chosen, gearRoles{"other": "primary"}, gearRoles{})
				})
			})
		}
	}
}

// A separate export of a leg offers nothing that the recording already has.
func TestRecordedGearOfSeparateLeg(t *testing.T) {
	inBothGearStates(t, func(e gearEnv) {
		bike := e.gear("bike", "bike")
		legs := []*model.ActivityData{
			{FileFormat: "fit", SportType: "cycling", StartedAt: ivStart, EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60},
			{FileFormat: "fit", SportType: "running", StartedAt: ivStart.Add(time.Minute), EndedAt: ivStart.Add(2 * time.Minute), ElapsedTimeS: 60},
		}
		result, err := e.svc.ProcessMultisport(e.ctx, e.user, legs, nil, "separate", "", "fit", "legs.fit", ImportMetadata{SourcePlatform: "garmin", ConflictStrategy: StrategySkip, ImportGearIDs: []string{bike}})
		if err != nil {
			e.t.Fatal(err)
		}
		single := e.ride(ivStart, bike)
		single.FileHash = MultisportSessionHash("separate", 0)
		if id := e.importAgain(single, StrategyEnrichMissing); id != result.Children[0].ActivityID {
			e.t.Fatalf("the export was stored as %s", id)
		}
		e.want("leg", result.Children[0].ActivityID, gearRoles{}, gearRoles{})
	})
}
