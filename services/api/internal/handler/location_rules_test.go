package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

type locationFiles struct {
	shadowfs.ShadowFS
	writes chan []byte
}

func (f locationFiles) PutCompanion(_ context.Context, _, _, _ string, data []byte) error {
	f.writes <- data
	return nil
}

func TestLocationRulesAfterBothSources(t *testing.T) {
	for _, path := range []string{"assign", "update", "sync", "weather failure"} {
		t.Run(path, func(t *testing.T) {
			ctx := t.Context()
			h, db, owner, _ := systemSyncHandlerEnv(t)
			probe := &locationWeatherProbe{}
			files := locationFiles{writes: make(chan []byte, 4)}
			h.ActivitySync = &activitysync.Reconciler{DB: db, ShadowFS: files}
			h.Stage1Deps = &enrichment.Stage1Deps{Weather: probe}
			gear := pipelineGear(t, db, owner, "Indoor", false)
			id, tag, file := uuid.NewString(), uuid.NewString(), uuid.NewString()
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`INSERT INTO user_files(id,user_id,file_type,file_name,content_type,storage_backend,storage_path,size_bytes,status)
				VALUES($1,$2,'activity','example.fit','application/octet-stream','local',$3,1,'active')`, file, owner, file+".fit")
			exec(`INSERT INTO activities(id,user_id,file_id,sport_type,started_at,ended_at,distance_m,has_gps,is_virtual,rule_unavailable_sources)
				VALUES($1,$2,$3,'cycling','2026-03-10 12:00Z','2026-03-10 12:10Z',5000,false,false,ARRAY['light','weather'])`, id, owner, file)
			exec(`INSERT INTO tags(id,user_id,name,lat,lng) VALUES($1,$2,'Studio',20,10)`, tag, owner)
			conditions := `[{"field":"time_of_day","op":"contains","value":["tag"]}`
			if path != "weather failure" {
				conditions += `,{"field":"weather_temp_min_c","op":"eq","value":12}`
			} else {
				probe.err = errors.New("weather unavailable")
			}
			actions := `[{"action":"notify","params":{"template":"No delivery"}},{"action":"set_gear","params":{"gear_id":"` + gear + `"}}]`
			exec(`INSERT INTO automation_rules(user_id,name,trigger_event,conditions,actions,apply_retroactively)
				VALUES($1,'Location','on_enrichment_complete',$2::jsonb,$3::jsonb,true)`, owner, conditions+"]", actions)
			// A later rule without retroactive consent must still be skipped.
			ruleSafetyRule(t, db.Pool, owner, true, nil, `[{"action":"set_visibility","params":{"visibility":"public"}}]`)
			if path != "assign" {
				exec(`INSERT INTO activity_tags(activity_id,tag_id) VALUES($1,$2)`, id, tag)
			}
			rr := httptest.NewRecorder()
			switch path {
			case "assign":
				rr = callAssign(t, h, owner, tag, []string{id, id})
			case "update":
				h.UpdateTag(rr, ruleSafetyRequest(http.MethodPut, "/tags/"+tag, owner, tag, `{"name":"Studio","lat":21,"lng":11}`))
			default:
				h.SyncTagLocation(rr, ruleSafetyRequest(http.MethodPost, "/tags/"+tag+"/sync-location", owner, tag, ""))
			}
			if rr.Code >= 300 {
				t.Fatalf("status %d: %s", rr.Code, rr.Body)
			}
			select {
			case data := <-files.writes:
				meta, err := sidecar.ReadMeta(data)
				if err != nil || meta.GearID != gear || ((path == "sync" || path == "weather failure") && meta.LocationLat == nil) {
					t.Fatalf("incomplete sidecar: %s, err=%v", data, err)
				}
			case <-time.After(25 * time.Second):
				t.Fatal("no final metadata")
			}
			release, err := db.AcquireActivityPostProcessLock(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			if len(files.writes) != 0 || probe.calls != 1 {
				t.Fatalf("extra writes=%d weather calls=%d", len(files.writes), probe.calls)
			}
			checkPipelineGear(t, db, owner, id, gear, "rule", 0)
			var valid bool
			if err := db.Pool.QueryRow(ctx, `SELECT NOT ('light'=ANY(rule_unavailable_sources))
				AND ('weather'=ANY(rule_unavailable_sources))=$3 AND sunrise_at IS NOT NULL AND timezone IS NOT NULL AND visibility<>'public'
				FROM activities WHERE id=$1 AND user_id=$2`, id, owner, path == "weather failure").Scan(&valid); err != nil || !valid {
				t.Fatalf("source publication: %v", err)
			}
		})
	}
}
