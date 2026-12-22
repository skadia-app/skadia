package importer

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestGarminBackfillEligibility(t *testing.T) {
	for _, scenario := range []string{"platform ID", "heart rate", "other platform", "marker failure", "usage failure", "concurrent add"} {
		t.Run(scenario, func(t *testing.T) {
			e := newIVEnv(t)
			a, b, c := uuid.NewString(), uuid.NewString(), uuid.NewString()
			e.exec(`INSERT INTO gear(id,user_id,name,type,scope) VALUES
				($1,$4,'Bike A','bike','bike'), ($2,$4,'Bike B','bike','bike'), ($3,$4,'Shoes','shoes','shoes')`, a, b, c, e.user)
			data := &model.ActivityData{FileHash: "backfill-test", FileFormat: "fit", SportType: "cycling", StartedAt: ivStart, EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60, ImportGearUnavailable: true}
			meta := ImportMetadata{SourcePlatform: "garmin", ConflictStrategy: StrategyEnrichMissing}
			var want string
			switch scenario {
			case "platform ID", "heart rate":
				data.ImportGearIDs, data.ImportGearUnavailable, want = []string{a}, false, a
			case "other platform":
				meta.SourcePlatform = "strava"
			}
			id, _ := e.importNew(data, StrategySkip)
			data.ImportGearIDs, data.ImportGearUnavailable = []string{b, c}, false
			switch scenario {
			case "platform ID":
				meta.GarminActivityID = 780001
			case "heart rate":
				data.AvgHeartRate = 123
			case "usage failure":
				e.exec(`ALTER TABLE gear ADD CONSTRAINT test_gear_usage_failure CHECK(id<>'` + b + `' OR total_activities=0) NOT VALID`)
				defer e.exec(`ALTER TABLE gear DROP CONSTRAINT test_gear_usage_failure`)
			case "marker failure":
				e.exec(`ALTER TABLE activities ADD CONSTRAINT test_gear_marker_failure CHECK(id<>'` + id + `' OR 'gear'=ANY(rule_unavailable_sources)) NOT VALID`)
				defer e.exec(`ALTER TABLE activities DROP CONSTRAINT test_gear_marker_failure`)
			}
			run := func() error {
				result, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, meta)
				if err == nil && want == a && result.Status != "enriched" {
					t.Errorf("expected metadata enrichment, got %s", result.Status)
				}
				return err
			}
			var err error
			if scenario == "concurrent add" {
				want = c
				tx, beginErr := e.db.Pool.Begin(e.ctx)
				if beginErr != nil {
					t.Fatal(beginErr)
				}
				defer tx.Rollback(e.ctx)
				if _, err := tx.Exec(e.ctx, `SELECT id FROM activities WHERE id=$1 FOR UPDATE`, id); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(e.ctx, `INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES ($1,$2,$3,'worn','user')`, e.user, id, c); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() { done <- run() }()
				deadline := time.Now().Add(5 * time.Second)
				for {
					var waiting bool
					if err := tx.QueryRow(e.ctx, `SELECT EXISTS (SELECT FROM pg_locks WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
						t.Fatal(err)
					}
					if waiting {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("backfill did not wait for activity lock")
					}
					time.Sleep(10 * time.Millisecond)
				}
				if err := tx.Commit(e.ctx); err != nil {
					t.Fatal(err)
				}
				err = <-done
			} else {
				err = run()
			}
			if (err != nil) != (scenario == "marker failure" || scenario == "usage failure") {
				t.Fatalf("unexpected result: %v", err)
			}
			if err != nil {
				var unavailable bool
				if err := e.db.Pool.QueryRow(e.ctx, `SELECT 'gear'=ANY(rule_unavailable_sources) FROM activities WHERE id=$1`, id).Scan(&unavailable); err != nil || !unavailable {
					t.Errorf("failed backfill cleared unavailable source: %v", err)
				}
			}
			rows, err := e.db.ListActivityGearAssignments(e.ctx, e.user, id)
			if err != nil || (want == "" && len(rows) != 0) || (want != "" && (len(rows) != 1 || rows[0].GearID != want)) {
				t.Fatalf("unexpected assignments: %+v %v", rows, err)
			}
			if want == a {
				checkSingleGearUsage(t, e, id, a)
			}
		})
	}
}

// Ignoring existing activities must leave their gear alone, even when the import
// still fills in the platform ID.
func TestGarminSkipLeavesGearAlone(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(map[bool]string{true: "rule gear", false: "no gear"}[existing], func(t *testing.T) {
			e := newIVEnv(t)
			ruleBike, bike, shoes := uuid.NewString(), uuid.NewString(), uuid.NewString()
			e.exec(`INSERT INTO gear(id,user_id,name,type,scope) VALUES
				($1,$4,'Rule bike','bike','bike'), ($2,$4,'Export bike','bike','bike'), ($3,$4,'Shoes','shoes','shoes')`, ruleBike, bike, shoes, e.user)
			data := &model.ActivityData{FileHash: "skip-gear", FileFormat: "fit", SportType: "cycling",
				StartedAt: ivStart, EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60}
			id, _ := e.importNew(data, StrategySkip)
			if existing {
				e.exec(`INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source) VALUES ($1,$2,$3,'primary','rule')`, e.user, id, ruleBike)
			}
			data.ImportGearIDs = []string{bike, shoes}
			res, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, ImportMetadata{SourcePlatform: "garmin", ConflictStrategy: StrategySkip, GarminActivityID: 780002})
			if err != nil || res.Status != "enriched" {
				t.Fatalf("result=%+v err=%v", res, err)
			}
			rows, err := e.db.ListActivityGearAssignments(e.ctx, e.user, id)
			if err != nil || existing && (len(rows) != 1 || rows[0].GearID != ruleBike) || !existing && len(rows) != 0 {
				t.Errorf("assignments changed: %+v %v", rows, err)
			}
		})
	}
}

// A replaced recording keeps the sport the user chose, and the imported gear
// is ranked for that sport.
func TestReplacedRecordingRanksGearForManualSport(t *testing.T) {
	for _, manual := range []bool{true, false} {
		t.Run(map[bool]string{true: "manual sport", false: "sport from the file"}[manual], func(t *testing.T) {
			e := newIVEnv(t)
			bike, shoes := uuid.NewString(), uuid.NewString()
			e.exec(`INSERT INTO gear(id,user_id,name,type,scope) VALUES
				($1,$3,'Test bike','bike','bike'), ($2,$3,'Test shoes','shoes.running','shoes')`, bike, shoes, e.user)
			data := &model.ActivityData{FileHash: "manual-sport-gear", FileFormat: "fit", SportType: "cycling",
				StartedAt: ivStart, EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60}
			id, _ := e.importNew(data, StrategySkip)
			want := map[string]string{bike: "primary", shoes: "worn"}
			if manual {
				e.exec(`UPDATE activities SET sport_type='running',sub_type=NULL,sport_type_is_manual=true WHERE id=$1`, id)
				want = map[string]string{bike: "additional", shoes: "primary"}
			}
			data.ImportGearIDs = []string{bike, shoes}
			meta := ImportMetadata{SourcePlatform: "garmin", ConflictStrategy: StrategyReplaceAll}
			res, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, meta)
			if err != nil || res.Status != "replaced" || !res.ShouldPostProcess() {
				t.Fatalf("replace = %+v, err=%v", res, err)
			}
			if err := e.svc.PostProcess(e.ctx, e.user, id, data, "", "fit", "recording.fit", res.Origin()); err != nil {
				t.Fatal(err)
			}
			rows, err := e.db.ListActivityGearAssignments(e.ctx, e.user, id)
			if err != nil || len(rows) != 2 || rows[0].RoleKey != want[rows[0].GearID] || rows[1].RoleKey != want[rows[1].GearID] {
				t.Fatalf("assignments = %+v, want %v: %v", rows, want, err)
			}
			checkSingleGearUsage(t, e, id, bike)
			checkSingleGearUsage(t, e, id, shoes)
		})
	}
}
