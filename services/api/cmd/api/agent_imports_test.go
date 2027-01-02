package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

type offlineImport struct{}

func (offlineImport) FetchReadings(context.Context, []enrichment.WeatherRequest) ([]model.WeatherReading, error) {
	return nil, nil
}
func (offlineImport) Reverse(context.Context, *database.DB, string, enrichment.Spot) (*enrichment.GeoResult, error) {
	return nil, nil
}

func (s *agentServer) installImportEngine() {
	catalog := tasks.NewCatalog()
	catalog.Register((&handler.Handler{}).AgentImportTaskDefinition())
	engine, err := tasks.New(s.fixture, tasks.Config{Catalog: catalog}, tasks.Hooks{})
	if err != nil {
		s.t.Fatal(err)
	}
	prev := tasks.Default()
	tasks.SetDefault(engine)
	s.t.Cleanup(func() { tasks.SetDefault(prev) })
}

func (s *agentServer) awaitImport(user string) {
	s.t.Helper()
	end := time.Now().Add(5 * time.Second)
	for s.count("SELECT count(*) FROM task_schedules WHERE user_id=$1 AND task_key='agent.import' AND next_run_at IS NOT NULL", user) == 0 {
		if time.Now().After(end) {
			s.t.Fatal("acceptance did not schedule an import")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestExternalRouteUploadFormats(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		areas := []string{"routes"}
		access := s.writer(s.user(false), areas, areas)
		token := s.uploadToken(access.Key)
		s.upload(s.router, token, strings.NewReader("<TrainingCenterDatabase/>"), 415)
		s.upload(s.router, token, strings.NewReader("<gpx/>"), 200)
	})
}

func TestExternalImports(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		s.installImportEngine()
		user := s.user(false)
		defer s.exec("DELETE FROM planned_routes WHERE user_id=$1", user.id)
		s.exec(`INSERT INTO tags(user_id,name,color,is_system,category,system_code) VALUES($1,'Synthetic system','#112233',true,'weather','synthetic-import')`, user.id)
		areas := []string{"activities", "routes", "tags"}
		first := s.writer(user, areas, areas)
		key := first.Key
		const gpx = `<gpx version="1.1" creator="test" xmlns="http://www.topografix.com/GPX/1/1"><trk><trkseg>
    <trkpt lat="1" lon="2"><time>2026-03-10T08:00:00Z</time></trkpt>
    <trkpt lat="1.01" lon="2"><time>2026-03-10T08:02:00Z</time></trkpt>
    <trkpt lat="1.02" lon="2"><time>2026-03-10T08:04:00Z</time></trkpt>
    </trkseg></trk></gpx>`
		file := s.upload(s.instance(true), s.uploadToken(key), strings.NewReader(gpx), 200)
		s.made(key, "create_tag", "sample:tag", `{"name":"Ferry"}`)
		args := strings.ReplaceAll(`{"source":"Archive","entries":[
       {"file_id":"FILE","external_id":"one","sport":"cycling","title":"Synthetic loop","tags":["Ferry","Ferry"]},
       {"file_id":"FILE","external_id":"one"},
       {"file_id":"FILE","external_id":"two","sport":"unknown","title":"Morning"},
       {"file_id":"FILE","external_id":"three","title":false},
       {"file_id":"FILE","external_id":"four","sport":"cycling","title":"Evening","tags":["Nonexistent"]},
       {"file_id":"FILE","external_id":"five","sport":"cycling","title":"Evening","tags":["Synthetic system"]}
    ]}`, "FILE", file)
		foreign := fmt.Sprintf(`{"source":"Archive","entries":[{"external_id":"other","file_id":"%s","sport":"cycling","title":"Synthetic"}]}`, file)
		// An access of the same or another account cannot use this file.
		for _, other := range []accessUser{user, s.user(false)} {
			second := s.writer(other, areas, areas)
			s.refused(second.Key, "import_routes", "foreign:routes", foreign, "unknown_file")
			s.refused(second.Key, "import_recordings", "foreign:recordings", foreign, "unknown_file")
		}
		tooMany := strings.Replace(foreign, `"title":"Synthetic"`, `"title":"Synthetic","tags":[`+strings.Repeat(`"Ferry",`, 20)+`"Ferry"]`, 1)
		s.refused(key, "import_routes", "many:tags", tooMany, "invalid_entry")
		for _, tc := range []struct{ tool, state string }{{"import_routes", "created"}, {"import_recordings", "waiting"}} {
			result := s.made(key, tc.tool, "submit:"+tc.tool, args)
			raw, _ := json.Marshal(result)
			for _, want := range []string{tc.state, "duplicate_external_id", "invalid_sport", "invalid_entry", "unknown_tag", "system_tag"} {
				if !strings.Contains(string(raw), want) {
					t.Fatalf("%s: missing %s in %s", tc.tool, want, raw)
				}
			}
			if strings.Contains(string(raw), "Synthetic") {
				t.Fatal("title returned")
			}
		}
		s.awaitImport(user.id)
		// Run the worker on its own pool with the same account checks. The
		// two servers listen for confirmations while the worker holds run,
		// post-processing and lift locks across queries.
		cfg := s.db.Pool.Config()
		cfg.MaxConns = 8
		pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		worker := &database.DB{Pool: pool, Accounts: s.db.Accounts}
		service := importer.NewService(worker, nil, nil)
		service.Stage1Deps = &enrichment.Stage1Deps{Weather: offlineImport{}, Geocoder: offlineImport{}}
		t.Cleanup(service.Close)
		h := &handler.Handler{DB: worker, ImportService: service}
		ctx := dbaccount.As(t.Context(), user.id)
		runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := h.AgentImportTaskDefinition().Run(runCtx, tasks.RunContext{UserID: user.id, Reporter: quietReporter{}}); err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"recording", "route"} {
			query := fmt.Sprintf(`{"kind":"%s","source":"archive","external_ids":["two","one"]}`, kind)
			text := s.use(key, "get_import_status", query).text()
			if !strings.Contains(text, `"unknown"`) || !strings.Contains(text, `"created"`) || strings.Contains(text, "Synthetic") || !strings.Contains(text, "target_id") {
				t.Fatalf("%s: %s", kind, text)
			}
			totals := s.use(key, "get_import_status", fmt.Sprintf(`{"kind":"%s","source":"Archive"}`, kind)).text()
			if !strings.Contains(totals, `"created":1`) || !strings.Contains(totals, `"entries":[]`) {
				t.Fatal(totals)
			}
		}
		if s.count("SELECT count(*) FROM route_tags rt JOIN planned_routes r ON r.id=rt.route_id WHERE r.user_id=$1", user.id) != 1 {
			t.Error("route without tag")
		}
		if s.count("SELECT count(*) FROM activities a JOIN activity_tags t ON t.activity_id=a.id WHERE a.user_id=$1 AND a.title='Synthetic loop'", user.id) != 1 {
			t.Error("recording without details")
		}
		replay := s.made(key, "import_routes", "submit:import_routes", args)
		s.exec("UPDATE agent_files SET expires_at=now() WHERE user_id=$1", user.id)
		if err := s.db.RemoveAgentFiles(ctx, user.id); err != nil {
			t.Fatal(err)
		}
		if s.count("SELECT count(*) FROM agent_files WHERE user_id=$1", user.id) != 0 {
			t.Fatal("file retained")
		}
		if !reflect.DeepEqual(replay, s.made(key, "import_routes", "submit:import_routes", args)) {
			t.Fatal("changed replay")
		}
		s.permit(user, first.Access.ID, []string{"activities"}, []string{"activities"})
		if r := s.use(key, "get_import_status", `{"kind":"route","source":"archive"}`); !r.Result.IsError {
			t.Fatal("route still readable")
		}
		if got := s.change(key, "import_recordings", "submit:import_recordings", args); got.Result != nil {
			t.Fatal("replayed after losing tag access")
		}
	})
}

func TestExternalConcurrentImports(t *testing.T) {
	withTools(t, func(t *testing.T, s *agentServer) {
		user := s.user(false)
		areas := []string{"activities"}
		var keys, files [2]string
		for i := range keys {
			keys[i] = s.writer(user, areas, areas).Key
			files[i] = s.upload(s.router, s.uploadToken(keys[i]), strings.NewReader("<gpx/>"), 200)
		}
		var answers [2]agentChange
		var wg sync.WaitGroup
		for i, router := range []http.Handler{s.router, s.instance(true)} {
			wg.Go(func() {
				args := fmt.Sprintf(`{"request_id":"import:race:%d","source":"Archive","entries":[{"external_id":"one","file_id":"%s"}]}`, i, files[i])
				answers[i] = readChange(s.send(t.Context(), router, keys[i], olderProtocol, "tools/call", "import_recordings", callMessage("import_recordings", args)))
			})
		}
		wg.Wait()
		for _, answer := range answers {
			if answer.Status != "executed" || !strings.Contains(answer.raw, "waiting") {
				t.Fatal(answer.raw)
			}
		}
		if n := s.count("SELECT count(*) FROM agent_import_origins WHERE user_id=$1", user.id); n != 1 {
			t.Fatalf("%d origins", n)
		}
	})
}
