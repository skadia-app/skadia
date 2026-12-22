package importer

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Imports leave out gear the user took off the activity, whichever way it was
// removed and whether the import fills in missing gear or replaces the
// recording. Assigning the item again lifts the block.
func TestImportRespectsRemovedGear(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		strategy     ConflictStrategy
		want         []string
	}{
		{"removed from the list", "remove", StrategyEnrichMissing, []string{"shoes worn"}},
		{"cleared main gear", "clear", StrategyEnrichMissing, []string{"shoes worn"}},
		{"recording replaced", "clear", StrategyReplaceAll, []string{"shoes worn"}},
		{"replaced by another item", "swap", StrategyReplaceAll, []string{"other primary", "shoes worn"}},
		{"next bike moves up", "clear, two bikes", StrategyReplaceAll, []string{"other primary", "shoes worn"}},
		{"item deleted", "delete", StrategyReplaceAll, []string{"other primary"}},
		{"helmet does not follow shoes", "clear shoes, helmet", StrategyReplaceAll, []string{"helmet worn"}},
		{"other shoes move up", "clear shoes, trail", StrategyReplaceAll, []string{"trail primary"}},
		{"assigned again", "restore", StrategyEnrichMissing, []string{"bike primary"}},
		{"assigned again as main gear, then cleared by a rule", "restore main", StrategyEnrichMissing, []string{"bike primary", "shoes worn"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newIVEnv(t)
			names := map[string]string{"bike": uuid.NewString(), "other": uuid.NewString(), "shoes": uuid.NewString(),
				"helmet": uuid.NewString(), "trail": uuid.NewString()}
			e.exec(`INSERT INTO gear(id,user_id,name,type,scope) VALUES
				($1,$4,'bike','bike','bike'), ($2,$4,'other','bike','bike'), ($3,$4,'shoes','shoes','shoes'),
				($5,$4,'helmet','helmet','other'), ($6,$4,'trail','shoes.running.trail','shoes')`,
				names["bike"], names["other"], names["shoes"], e.user, names["helmet"], names["trail"])
			data := &model.ActivityData{FileHash: "removed-gear", FileFormat: "fit", SportType: "cycling",
				StartedAt: ivStart, EndedAt: ivStart.Add(time.Minute), ElapsedTimeS: 60, ImportGearIDs: []string{names["bike"]}}
			_, next, onlyShoes := strings.Cut(tc.change, "clear shoes, ")
			if onlyShoes {
				data.ImportGearIDs = []string{names["shoes"]}
			}
			id, _ := e.importNew(data, StrategySkip)

			setMain := func(gearID string) {
				t.Helper()
				raw, _ := json.Marshal(gearID)
				if _, err := e.db.UpdateActivity(e.ctx, id, e.user, &model.ActivityUpdate{GearID: raw}); err != nil {
					t.Fatal(err)
				}
			}
			remove := func() {
				t.Helper()
				rows, err := e.db.ListActivityGearAssignments(e.ctx, e.user, id)
				if err != nil || len(rows) != 1 {
					t.Fatalf("assignments before removal: %+v %v", rows, err)
				}
				if err := e.db.RemoveActivityGearAssignment(e.ctx, e.user, id, rows[0].ID); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.change {
			case "remove":
				remove()
			case "clear", "clear, two bikes", "clear shoes, helmet", "clear shoes, trail":
				setMain("")
			case "swap":
				setMain(names["other"])
			case "delete":
				setMain(names["other"])
				e.exec(`DELETE FROM gear WHERE id=$1`, names["bike"])
			case "restore":
				remove()
				if _, err := e.db.AddActivityGearAssignment(e.ctx, e.user, id, names["bike"], ""); err != nil {
					t.Fatal(err)
				}
			case "restore main":
				setMain("")
				setMain(names["bike"])
				e.exec(`DELETE FROM activity_gear_assignments WHERE activity_id=$1`, id)
			}

			data.ImportGearIDs = []string{names["bike"], names["shoes"]}
			if tc.change == "clear, two bikes" {
				data.ImportGearIDs = []string{names["bike"], names["other"], names["shoes"]}
			}
			if onlyShoes {
				data.ImportGearIDs = []string{names["shoes"], names[next]}
			}
			res, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, ImportMetadata{SourcePlatform: "garmin", ConflictStrategy: tc.strategy})
			if err != nil {
				t.Fatal(err)
			}
			if res.ShouldPostProcess() {
				if err := e.svc.PostProcess(e.ctx, e.user, id, data, "", "fit", "example.fit", res.Origin()); err != nil {
					t.Fatal(err)
				}
			}
			rows, err := e.db.ListActivityGearAssignments(e.ctx, e.user, id)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, row := range rows {
				got = append(got, row.GearName+" "+row.RoleKey)
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("gear %v, want %v", got, tc.want)
			}

			if tc.change == "delete" || tc.change == "swap" {
				wantRemovals := 1
				if tc.change == "delete" {
					wantRemovals = 0
				}
				var removals int
				if err := e.db.Pool.QueryRow(e.ctx, `SELECT count(*) FROM activity_gear_removals
					WHERE activity_id=$1 AND gear_id=$2`, id, names["bike"]).Scan(&removals); err != nil {
					t.Fatal(err)
				}
				if removals != wantRemovals {
					t.Errorf("removal markers = %d, want %d", removals, wantRemovals)
				}
			}
			if tc.change == "delete" {
				// The deleted item no longer resolves. One remaining imported item
				// must not add secondary gear beside the protected manual primary.
				var unused bool
				if err := e.db.Pool.QueryRow(e.ctx, `SELECT coalesce(total_activities,0)=0
					AND coalesce(total_time_s,0)=0 AND coalesce(total_moving_time_s,0)=0
					AND coalesce(total_distance_m,0)=0 AND coalesce(total_elevation_gain_m,0)=0
					AND coalesce(total_elevation_loss_m,0)=0 FROM gear WHERE id=$1 AND user_id=$2`,
					names["shoes"], e.user).Scan(&unused); err != nil {
					t.Fatal(err)
				}
				if !unused {
					t.Error("unassigned shoes gained usage after deleting the imported primary item")
				}
			}
		})
	}
}
