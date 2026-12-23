package importer

import (
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Gear has no confirmed status at the start of a recording from before the
// switch. A repeated import then proposes every item with its role. The
// strategy to skip only proposes.
func TestImportedGearOfSwitchedAccount(t *testing.T) {
	for _, tc := range []struct {
		name       string
		strategy   ConflictStrategy
		start      time.Time
		proposed   bool
		assigned   map[string]string
		candidates map[string]string
	}{
		{"confirmed gear", StrategyEnrichMissing, ivStart, false, map[string]string{"bike": "primary", "shoes": "worn"}, map[string]string{}},
		{"unconfirmed gear", StrategyEnrichMissing, time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second), true, map[string]string{}, map[string]string{"bike": "primary", "shoes": "worn"}},
		{"skip", StrategySkip, ivStart, true, map[string]string{}, map[string]string{"bike": "primary", "shoes": "worn"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newIVEnv(t)
			data := &model.ActivityData{FileHash: "switched-account", FileFormat: "fit", SportType: "cycling",
				StartedAt: tc.start, EndedAt: tc.start.Add(time.Minute), ElapsedTimeS: 60}
			id, _ := e.importNew(data, StrategySkip)
			request := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: "0", Changes: []database.WorkshopChange{
				{Kind: "takeover", At: time.Now().UTC(), Target: database.WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
			}}
			preview, err := e.db.PreviewWorkshop(e.ctx, e.user, request)
			if err != nil {
				t.Fatal(err)
			}
			request.Digest = preview.Digest
			if _, err := e.db.CommitWorkshop(e.ctx, e.user, request); err != nil {
				t.Fatal(err)
			}
			names := map[string]string{}
			for name, gearType := range map[string]string{"bike": "bike", "shoes": "shoes"} {
				gearID, _, err := e.db.ImportGarminGear(e.ctx, e.user, []string{uuid.NewString()}, &model.GearCreate{Name: name, Type: gearType}, false, true)
				if err != nil {
					t.Fatal(err)
				}
				names[gearID] = name
				data.ImportGearIDs = append(data.ImportGearIDs, gearID)
			}
			for run, proposed := range []bool{tc.proposed, false} {
				data.ImportGearOutcome = model.GearOutcome{}
				res, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, ImportMetadata{SourcePlatform: "garmin", ConflictStrategy: tc.strategy})
				if err != nil || data.ImportGearOutcome.Proposed != proposed {
					t.Errorf("import %d: %+v, want proposed %v: %v", run, res, proposed, err)
				}
				rows, err := e.db.ListActivityGearAssignments(e.ctx, e.user, id)
				if err != nil {
					t.Fatal(err)
				}
				assigned := map[string]string{}
				for _, row := range rows {
					assigned[names[row.GearID]] = row.RoleKey
				}
				list, err := e.db.Pool.Query(e.ctx, `SELECT gear_id::text, role_key FROM workshop_assignment_reviews WHERE activity_id=$1`, id)
				if err != nil {
					t.Fatal(err)
				}
				candidates := map[string]string{}
				var gearID, role string
				if _, err := pgx.ForEachRow(list, []any{&gearID, &role}, func() error {
					candidates[names[gearID]] = role
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if !maps.Equal(assigned, tc.assigned) || !maps.Equal(candidates, tc.candidates) {
					t.Errorf("import %d: assigned %v, proposed %v", run, assigned, candidates)
				}
			}
		})
	}
}
