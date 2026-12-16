package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

type pipelineFiles struct {
	shadowfs.ShadowFS
	metaWrites int
}

func (fs *pipelineFiles) PutCompanion(ctx context.Context, userID, fileID, suffix string, data []byte) error {
	if suffix == ".meta" {
		fs.metaWrites++
	}
	return fs.ShadowFS.PutCompanion(ctx, userID, fileID, suffix, data)
}

func pipelineGear(t *testing.T, db *database.DB, user, name string, defaultBike bool) string {
	t.Helper()
	predicates := "[]"
	if defaultBike {
		predicates = `[{"sport_type":"cycling"}]`
	}
	var id string
	if err := db.Pool.QueryRow(t.Context(), `INSERT INTO gear(user_id,name,type,scope,applicable_sport_predicates)
		VALUES($1,$2,'bike','bike',$3::jsonb) RETURNING id`, user, name, predicates).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func checkPipelineGear(t *testing.T, db *database.DB, user, id, gear, source string, notifications int) {
	t.Helper()
	var valid bool
	err := db.Pool.QueryRow(t.Context(), `SELECT aga.gear_id=$3 AND aga.source=$4 AND g.total_activities=1 AND
		cardinality(a.rule_pending_gear_ids)=0 AND NOT ('processing'=ANY(a.rule_unavailable_sources))
		AND (SELECT count(*) FROM notifications WHERE user_id=$1 AND category='rule')=$5
		FROM activities a JOIN activity_gear_assignments aga ON aga.activity_id=a.id JOIN gear g ON g.id=aga.gear_id
		WHERE a.user_id=$1 AND a.id=$2 AND aga.role_key='primary'`, user, id, gear, source, notifications).Scan(&valid)
	if err != nil || !valid {
		t.Fatalf("assignment, usage, delivery or import state incorrect: %v", err)
	}
}

func TestCreateManualActivityRules(t *testing.T) {
	for _, variant := range []string{"default", "explicit", "override", "unchanged", "later failure"} {
		t.Run(variant, func(t *testing.T) {
			ctx := t.Context()
			h, db, owner, _ := systemSyncHandlerEnv(t)
			dir := t.TempDir()
			files := &pipelineFiles{ShadowFS: shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, 0, "", "", "")}
			h.ShadowFS = files
			initial := pipelineGear(t, db, owner, "Initial", true)
			replacement := pipelineGear(t, db, owner, "Replacement", false)
			want, source := initial, "rule"
			req := CreateManualActivityRequest{SportType: "cycling", StartedAt: "2026-03-10T10:00:00Z", ElapsedTimeS: 1800, DistanceM: 5000}
			actions := `[{"action":"notify","params":{"template":"Created"}}`
			if variant != "default" {
				target := replacement
				switch variant {
				case "explicit":
					req.GearID, source = initial, "user"
				case "unchanged":
					target = initial
				default:
					want = replacement
				}
				actions += `,{"action":"set_gear","params":{"gear_id":"` + target + `"}}`
			}
			if variant == "later failure" {
				actions += `,{"action":"set_visibility","params":{"visibility":"public"}}`
				fn := "fail_manual_visibility_" + uuid.NewString()[:8]
				if _, err := db.Pool.Exec(ctx, `
					CREATE FUNCTION `+fn+`() RETURNS trigger LANGUAGE plpgsql AS $$
					BEGIN RAISE EXCEPTION 'visibility rejected'; END $$;
					CREATE TRIGGER `+fn+` BEFORE UPDATE ON activities FOR EACH ROW
					WHEN (NEW.user_id='`+owner+`'::uuid AND NEW.visibility='public') EXECUTE FUNCTION `+fn+`();`); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if _, err := db.Pool.Exec(context.Background(), `DROP TRIGGER `+fn+` ON activities; DROP FUNCTION `+fn+`();`); err != nil {
						t.Error(err)
					}
				}()
			}
			ruleSafetyRule(t, db.Pool, owner, true, nil, actions+"]")
			body, _ := json.Marshal(req)
			rr := httptest.NewRecorder()
			h.CreateManualActivity(rr, ruleSafetyRequest(http.MethodPost, "/api/v1/activities/manual", owner, "", string(body)))
			var result struct{ ID string }
			if rr.Code != 201 || json.Unmarshal(rr.Body.Bytes(), &result) != nil {
				t.Fatal(rr.Body)
			}
			checkPipelineGear(t, db, owner, result.ID, want, source, 1)
			var fileID string
			if err := db.Pool.QueryRow(ctx, `SELECT file_id FROM activities WHERE user_id=$1 AND id=$2 AND
				NOT EXISTS (SELECT FROM gear WHERE user_id=$1 AND id<>$3 AND total_activities<>0)`, owner, result.ID, want).Scan(&fileID); err != nil {
				t.Fatalf("previous gear still counted or missing file: %v", err)
			}
			data, err := files.GetCompanion(ctx, owner, fileID, ".meta")
			var meta sidecar.MetaFile
			if err != nil || json.Unmarshal(data, &meta) != nil || meta.GearID != want || files.metaWrites != 1 {
				t.Fatalf("meta writes=%d gear=%q err=%v", files.metaWrites, meta.GearID, err)
			}
		})
	}
}
