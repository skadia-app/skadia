package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"math"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The CI process step builds cmd/api normally and supplies its absolute path.
// This exercises main, migrations, startup and SIGTERM, not an httptest router.
// Fixtures are deliberately seeded, not restored: restore queue behavior is a
// separate contract and is not proved by this restart check.
func TestAccountReadsSurviveAPIProcessRestart(t *testing.T) {
	binary := os.Getenv("SKADIA_TEST_API_BINARY")
	if binary == "" {
		t.Skip("requires the separately built cmd/api; run the API restart CI step")
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("SKADIA_TEST_API_BINARY must be an absolute path")
	}
	if info, err := os.Stat(binary); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		t.Fatal("SKADIA_TEST_API_BINARY must name an executable regular file")
	}
	dsn := testdb.RequireSafeDSN(t)
	db := &database.DB{Pool: testdb.Open(t)}
	accounts := seedAccountRestartFixtures(t, db)
	before := accountRestartDatabaseState(t, db)
	root := t.TempDir()
	env := accountRestartEnvironment(t, root, dsn)
	addr := accountRestartAddress(t)
	for attempt := range 2 {
		t.Logf("API process cycle %d: start, sign in, verify, SIGTERM and wait", attempt+1)
		process, baseURL := startAccountRestartAPI(t, binary, root, addr, env)
		client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{}}
		for i, account := range accounts {
			var session struct {
				Token string `json:"token"`
			}
			body := accountRestartRequest(t, client, baseURL, http.MethodPost, "/api/v1/auth/login", "",
				map[string]string{"email": account.email, "password": bestEffortsFixturePassword}, http.StatusOK)
			if json.Unmarshal(body, &session) != nil || session.Token == "" {
				t.Fatal("normal HTTP login did not return a session")
			}
			assertAccountRestartReads(t, client, baseURL, session.Token, account, accounts[1-i].activity)
			assertAccountRestartLiftWorkoutReads(t, client, baseURL, session.Token, account, accounts[1-i])
			assertAccountRestartHealthReads(t, client, baseURL, session.Token, account, accounts[1-i])
		}
		client.CloseIdleConnections()
		process.stop(t)
		if got := accountRestartDatabaseState(t, db); got != before {
			t.Fatal("API startup/shutdown changed the account read roles, grants, policies or view definition")
		}
	}
}

type accountRestartFixture struct {
	user, email, activity string
	workout, workoutName  string
	liftDuration          int
	liftEnabled           bool
	elapsed, zoneIndex    int
	zoneHigh, minPo2      float64
	heightCM, weightG     int
	restingHR             int
}

func seedAccountRestartFixtures(t *testing.T, db *database.DB) []accountRestartFixture {
	t.Helper()
	hash, err := argon2id.CreateHash(bestEffortsFixturePassword, auth.GetArgon2Params())
	if err != nil {
		t.Fatal("could not hash synthetic login password")
	}
	start := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	accounts := make([]accountRestartFixture, 0, 2)
	for i, maxHR := range []int{200, 160} {
		id := uuid.NewString()
		name := "test_restart_" + id[:8]
		account := accountRestartFixture{user: id, email: name + "@example.test", elapsed: 1000 - 100*i,
			zoneIndex: 1 + i, zoneHigh: []float64{140, 128}[i], minPo2: 0.7 + float64(i)*0.2}
		if _, err := db.Pool.Exec(t.Context(), `INSERT INTO users
			(id,username,email,password_hash,registration_source,email_verified,is_active,max_hr_bpm)
			VALUES ($1,$2,$3,$4,'test',true,true,$5)`, id, name, account.email, hash, maxHR); err != nil {
			t.Fatal("could not seed synthetic account")
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := db.Pool.Exec(ctx, "DELETE FROM activities WHERE user_id=$1", id); err != nil {
				t.Error("could not remove synthetic activities")
			}
			if _, err := db.Pool.Exec(ctx, "DELETE FROM users WHERE id=$1", id); err != nil {
				t.Error("could not remove synthetic account")
			}
		})
		account.activity = seedBestEffortActivity(t, db, id, start, account.elapsed, false)
		if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `UPDATE activities SET ended_at=$2,is_indoor=true WHERE id=$1`,
				account.activity, start.Add(time.Minute)); err != nil {
				return err
			}
			return database.InitNewActivityStreamTimeRangeTx(t.Context(), tx, account.activity)
		}); err != nil {
			t.Fatal("could not initialize synthetic stream range")
		}
		if err := db.InsertStreams(t.Context(), account.activity, []model.StreamPoint{
			{Time: start.Add(10 * time.Second), HeartRate: new(int16(120)), Po2: new(account.minPo2), DepthM: new(18.0)},
			{Time: start.Add(15 * time.Second), HeartRate: new(int16(120)), Po2: new(account.minPo2 + 0.7), DepthM: new(7.0)},
		}); err != nil {
			t.Fatal("could not seed synthetic measurement samples")
		}
		diveRows := &model.ActivityData{
			DiveSettings: &model.DiveSettings{GfLow: 35, GfHigh: 75, WaterType: "salt", WaterDensity: 1025},
			DiveGases:    []model.DiveGas{{GasIndex: 0, OxygenPct: 21, Status: "enabled", Mode: "open_circuit"}},
		}
		if _, err := db.ReplaceRecordingRows(t.Context(), id, account.activity, diveRows, diveRows, database.RecordingRows{Dive: true}); err != nil {
			t.Fatal("could not seed synthetic dive data")
		}
		if _, err := db.Pool.Exec(t.Context(), `INSERT INTO best_effort_exclusions(user_id,activity_id,category)
			VALUES($1,$2,'dist_10km')`, id, account.activity); err != nil {
			t.Fatal("could not seed synthetic exclusion")
		}
		seedAccountRestartLiftWorkout(t, db, &account, start, i)
		seedAccountRestartHealth(t, db, &account, start, i)
		accounts = append(accounts, account)
	}
	return accounts
}

func seedAccountRestartLiftWorkout(t *testing.T, db *database.DB, account *accountRestartFixture, start time.Time, index int) {
	t.Helper()
	account.workout = uuid.NewString()
	account.workoutName = "Synthetic restart " + account.user
	account.liftDuration = 30 + 10*index
	account.liftEnabled = index == 0
	// Reuse the restart accounts and activities instead of creating another
	// login fixture. The sign-in tests' workout seed is a function-local closure.
	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `INSERT INTO user_enrichment_settings
			(user_id,enable_lift_detection,enable_lift_detection_osm,enable_lift_detection_heuristic)
			VALUES($1,$2,true,true) ON CONFLICT(user_id) DO UPDATE SET
			enable_lift_detection=EXCLUDED.enable_lift_detection,
			enable_lift_detection_osm=EXCLUDED.enable_lift_detection_osm,
			enable_lift_detection_heuristic=EXCLUDED.enable_lift_detection_heuristic`,
			account.user, account.liftEnabled); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `INSERT INTO activity_lift_candidates
			(activity_id,started_at,ended_at,duration_s,ascent_m,confidence,source)
			VALUES($1,$2,$3,$4,120,'high','heuristic')`,
			account.activity, start, start.Add(time.Duration(account.liftDuration)*time.Second), account.liftDuration); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `INSERT INTO workouts(id,user_id,name,created_at)
			VALUES($1,$2,$3,$4)`, account.workout, account.user, account.workoutName, start); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `INSERT INTO workout_steps
			(workout_id,message_index,step_name,duration_type,duration_value)
			VALUES($1,0,$2,1,$3)`, account.workout, account.workoutName, account.elapsed); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `UPDATE activities SET workout_id=$2 WHERE id=$1`,
			account.activity, account.workout)
		return err
	}); err != nil {
		t.Fatal("could not seed synthetic lift and workout data")
	}
}

func assertAccountRestartLiftWorkoutReads(t *testing.T, client *http.Client, baseURL, token string, account, foreign accountRestartFixture) {
	t.Helper()
	get := func(path string, status int) []byte {
		return accountRestartRequest(t, client, baseURL, http.MethodGet, path, token, nil, status)
	}
	prefix := "/api/v1/activities/" + account.activity
	var canonical []byte
	for _, suffix := range []string{"/lifts/candidates", "/lift-candidates"} {
		body := get(prefix+suffix, http.StatusOK)
		var rows []database.LiftCandidate
		if json.Unmarshal(body, &rows) != nil || len(rows) != 1 ||
			rows[0].ActivityID != account.activity || rows[0].DurationS != account.liftDuration || rows[0].Source != "heuristic" {
			t.Fatal("own lift candidate changed or includes another account")
		}
		if canonical != nil && !bytes.Equal(canonical, body) {
			t.Fatal("lift candidate aliases differ after process restart")
		}
		canonical = body
	}
	var config struct {
		Master    bool `json:"master_enabled"`
		Effective struct {
			OSM       bool `json:"osm"`
			Heuristic bool `json:"heuristic"`
		} `json:"effective"`
	}
	if json.Unmarshal(get(prefix+"/lifts/detection-config", http.StatusOK), &config) != nil ||
		config.Master != account.liftEnabled || config.Effective.Heuristic != account.liftEnabled || config.Effective.OSM {
		t.Fatal("lift configuration changed or includes another account")
	}
	for _, id := range []string{foreign.activity, uuid.NewString()} {
		for _, suffix := range []string{"/lifts/candidates", "/lift-candidates", "/lifts/detection-config"} {
			get("/api/v1/activities/"+id+suffix, http.StatusNotFound)
		}
	}
	var list struct {
		Workouts []model.WorkoutRecord `json:"workouts"`
	}
	if json.Unmarshal(get("/api/v1/workouts", http.StatusOK), &list) != nil || len(list.Workouts) != 1 {
		t.Fatal("workout list changed or includes another account")
	}
	workout := list.Workouts[0]
	if workout.ID != account.workout || workout.Name == nil || *workout.Name != account.workoutName ||
		workout.SourceHash != "" || workout.ActivityCount == nil || *workout.ActivityCount != 1 {
		t.Fatal("own workout list values changed")
	}
	var detail struct {
		Workout    model.WorkoutRecord        `json:"workout"`
		Steps      []model.WorkoutStepRecord  `json:"steps"`
		Activities []model.WorkoutActivityRef `json:"activities"`
	}
	if json.Unmarshal(get("/api/v1/workouts/"+account.workout, http.StatusOK), &detail) != nil ||
		detail.Workout.ID != account.workout || detail.Workout.Name == nil || *detail.Workout.Name != account.workoutName ||
		detail.Workout.SourceHash != "" || len(detail.Steps) != 1 || len(detail.Activities) != 1 ||
		detail.Activities[0].ID != account.activity {
		t.Fatal("own workout detail changed or includes another account")
	}
	step := detail.Steps[0]
	if step.MessageIndex != 0 || step.StepName == nil || *step.StepName != account.workoutName ||
		step.DurationType == nil || *step.DurationType != 1 || step.DurationValue == nil || int(*step.DurationValue) != account.elapsed {
		t.Fatal("own workout step values changed")
	}
	for _, id := range []string{foreign.workout, uuid.NewString()} {
		get("/api/v1/workouts/"+id, http.StatusNotFound)
	}
}

func accountRestartRequest(t *testing.T, client *http.Client, baseURL, method, path, token string, payload any, status int) []byte {
	t.Helper()
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			t.Fatal("could not encode synthetic request")
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), method, baseURL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal("could not create loopback request")
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal("loopback API request failed")
	}
	defer res.Body.Close()
	body, err = io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil || res.StatusCode != status {
		t.Fatalf("API response status=%d, want %d (read error=%t)", res.StatusCode, status, err != nil)
	}
	return body
}

func assertAccountRestartReads(t *testing.T, client *http.Client, baseURL, token string, account accountRestartFixture, foreign string) {
	t.Helper()
	get := func(path string, status int) []byte {
		return accountRestartRequest(t, client, baseURL, http.MethodGet, path, token, nil, status)
	}
	prefix := "/api/v1/activities/" + account.activity
	var dive handler.DiveInfo
	if json.Unmarshal(get(prefix+"/dive", http.StatusOK), &dive) != nil || dive.Settings == nil ||
		dive.Settings.ActivityID != account.activity || dive.Settings.GfLow != 35 || len(dive.Gases) != 1 ||
		dive.Gases[0].ActivityID != account.activity || dive.Gases[0].OxygenPct != 21 || dive.Po2Stats == nil ||
		math.Abs(dive.Po2Stats.MinPo2-account.minPo2) > 1e-6 || math.Abs(dive.Po2Stats.MaxPo2-account.minPo2-0.7) > 1e-6 {
		t.Fatal("own stored dive data changed or was mixed with another account")
	}
	var zones model.ZoneDistributionResponse
	if json.Unmarshal(get(prefix+"/zone-distribution", http.StatusOK), &zones) != nil || zones.HasFitZones || len(zones.PowerZones) != 0 {
		t.Fatal("unexpected stored zone response")
	}
	activityDiveZonesAssertZone(t, zones.HRZones, "hr", account.zoneIndex, account.zoneHigh, 6)
	var detail struct {
		BestEfforts []database.BestEffortRanked `json:"best_efforts"`
	}
	if json.Unmarshal(get(prefix+"/best-efforts", http.StatusOK), &detail) != nil {
		t.Fatal("invalid best effort detail")
	}
	checkEffort := func(rows []database.BestEffortRanked) {
		t.Helper()
		if len(rows) != 1 || rows[0].UserID != account.user || rows[0].ActivityID != account.activity || rows[0].Category != "dist_5km" ||
			rows[0].Rank != 1 || rows[0].ElapsedTimeS == nil || *rows[0].ElapsedTimeS != account.elapsed {
			t.Fatal("own best effort values changed or include another account")
		}
	}
	checkEffort(detail.BestEfforts)
	var records []database.BestEffortRanked
	if json.Unmarshal(get("/api/v1/personal-records?sport_group=running", http.StatusOK), &records) != nil {
		t.Fatal("invalid personal records response")
	}
	checkEffort(records)
	var exclusions []database.BestEffortExclusion
	if json.Unmarshal(get("/api/v1/best-effort-exclusions", http.StatusOK), &exclusions) != nil || len(exclusions) != 1 ||
		exclusions[0].ActivityID != account.activity || exclusions[0].Category != "dist_10km" {
		t.Fatal("own exclusions changed or include another account")
	}
	for _, id := range []string{foreign, uuid.NewString()} {
		path := "/api/v1/activities/" + id
		for _, endpoint := range []string{"/dive", "/zone-distribution"} {
			get(path+endpoint, http.StatusNotFound)
		}
		if string(bytes.TrimSpace(get(path+"/best-efforts", http.StatusOK))) != `{"best_efforts":[],"near_misses":[]}` {
			t.Fatal("foreign or absent best efforts must retain their empty response contract")
		}
	}
}

func accountRestartEnvironment(t *testing.T, root, dsn string) []string {
	t.Helper()
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal("could not create synthetic signing key")
	}
	// Never inherit host configuration, credentials, proxy variables or paths.
	env := []string{"DATABASE_URL=" + dsn, "JWT_SECRET=" + hex.EncodeToString(secret), "DEV_AUTH=false",
		"SKADIA_DEPLOYMENT_PROFILE=core", "SKADIA_STORAGE_MODE=local", "STORAGE_BACKEND=local", "GDPR_ARTIFACT_BACKEND=local",
		"SKADIA_TASK_WORKER=none", "HOTFOLDER_MODE=disabled", "LIBRARY_SYNC_ENABLED=false",
		"WORKSHOP_AUTO_TAKEOVER=false",
		"NATS_URL=nats://127.0.0.1:1", "ML_SERVICE_URL=http://127.0.0.1:1", "MARTIN_URL=http://127.0.0.1:1",
		"OFFLINE_MAP_UPSTREAM_URL=http://127.0.0.1:1", "SKADIA_GEOSEARCH_ONLINE_URL=https://127.0.0.1:1",
		"HOME=" + root, "TZ=UTC", "GOMAXPROCS=2", "GOMEMLIMIT=2GiB", "LOG_LEVEL=error"}
	for _, key := range []string{"TMPDIR", "LIBRARY_BASE_PATH", "EXPORTS_BASE_PATH", "IMPORTS_BASE_PATH", "SHADOW_FS_BASE_PATH",
		"OSM_DATA_DIR", "DEM_DATA_DIR", "BROUTER_SEGMENTS_DIR", "BROUTER_PROFILES_DIR", "TILES_DIR", "OFFLINE_MAP_DIR"} {
		dir := filepath.Join(root, strings.ToLower(key))
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal("could not create isolated API directory")
		}
		env = append(env, key+"="+dir)
	}
	return append(env, "ROUTING_GRAPH_PATH="+filepath.Join(root, "routing", "graph.bin"))
}

const accountRestartOutputLimit = 32 << 10

// Keep only a bounded tail of child output. Raw lines and attributes never
// leave this buffer; diagnostics expose only recognized, static stage codes.
type accountRestartOutput struct {
	mu   sync.Mutex
	data [accountRestartOutputLimit]byte
	size int
}

func (o *accountRestartOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := len(p)
	if n >= len(o.data) {
		copy(o.data[:], p[n-len(o.data):])
		o.size = len(o.data)
		return n, nil
	}
	if overflow := o.size + n - len(o.data); overflow > 0 {
		copy(o.data[:], o.data[overflow:o.size])
		o.size -= overflow
	}
	o.size += copy(o.data[o.size:], p)
	return n, nil
}

// Call only after Wait has completed, so stdout and stderr have been drained.
func (o *accountRestartOutput) failureStage() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	stage := "unknown"
	for line := range bytes.SplitSeq(o.data[:o.size], []byte{'\n'}) {
		var record struct {
			Message string `json:"msg"`
		}
		if json.Unmarshal(line, &record) != nil {
			continue
		}
		switch record.Message {
		case "failed to load config", "invalid LLM_ALLOWED_ENDPOINTS configuration",
			"invalid WEBHOOK_ALLOWED_ENDPOINTS — server cannot start":
			stage = "config"
		case "failed to connect to database", "failed to connect to readonly database":
			stage = "database-connect"
		case "bootstrap admin configuration is invalid — server cannot start; fix BOOTSTRAP_ADMIN_* in .env or remove it to create the first admin in the browser":
			stage = "bootstrap"
		case "failed to run migrations":
			stage = "migrations"
		case "invalid task worker configuration", "failed to create the task engine",
			"failed to register the task worker", "failed to start the task engine":
			stage = "task-engine"
		case "failed to reconcile dev auth user", "failed to synchronize readonly database role",
			"failed to canonicalize parent_type values":
			stage = "database-prepare"
		case "gdpr artifact store configuration failed", "gdpr artifact store validation failed":
			stage = "storage"
		case "invalid offline map store configuration":
			stage = "offline-store"
		case "the database is in maintenance mode", "failed to check maintenance mode", "maintenance wiring failed":
			stage = "maintenance"
		case "server failed":
			stage = "server"
		case "internal metrics server failed":
			stage = "metrics"
		case "server forced to shutdown":
			stage = "shutdown"
		}
	}
	return stage
}

func TestAccountRestartOutputReportsOnlySafeStages(t *testing.T) {
	for _, tc := range []struct {
		name, line, want string
	}{
		{"config", `{"msg":"failed to load config","error":"postgres://synthetic-secret@example.test/db","jwt":"synthetic-secret"}`, "config"},
		{"database", `{"msg":"failed to connect to database","error":"synthetic-secret"}`, "database-connect"},
		{"metrics", `{"msg":"internal metrics server failed","error":"synthetic-secret"}`, "metrics"},
		{"unknown message", `{"msg":"synthetic-secret","error":"failed to run migrations"}`, "unknown"},
		{"message suffix", `{"msg":"failed to load config synthetic-secret"}`, "unknown"},
		{"invalid JSON", "synthetic-secret", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output accountRestartOutput
			if n, err := output.Write([]byte(tc.line)); n != len(tc.line) || err != nil {
				t.Fatal("could not capture synthetic child output")
			}
			if got := output.failureStage(); got != tc.want || strings.Contains(got, "synthetic-secret") {
				t.Fatalf("stage = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAccountRestartOutputIsBounded(t *testing.T) {
	var output accountRestartOutput
	for _, size := range []int{2 * accountRestartOutputLimit, accountRestartOutputLimit - 3, 7} {
		if n, err := output.Write(bytes.Repeat([]byte{'x'}, size)); n != size || err != nil {
			t.Fatal("bounded output writer must accept the entire write")
		}
	}
	line := []byte("\n" + `{"msg":"failed to run migrations","error":"synthetic-secret"}` + "\n")
	if n, err := output.Write(line); n != len(line) || err != nil {
		t.Fatal("could not capture final synthetic diagnostic")
	}
	if output.size != accountRestartOutputLimit {
		t.Fatalf("buffer size = %d, want %d", output.size, accountRestartOutputLimit)
	}
	if got := output.failureStage(); got != "migrations" {
		t.Fatalf("stage = %q, want migrations without raw output", got)
	}
}

type accountRestartProcess struct {
	cmd    *exec.Cmd
	done   chan struct{}
	err    error // published by closing done
	output *accountRestartOutput
}

// accountRestartAddresses holds what accountRestartAddress has given away.
var accountRestartAddresses sync.Map

// accountRestartAddress returns a loopback address for a server that starts
// later. Its port lies below those that the system hands out by itself, so
// that no other listener or connection gets it until then.
func accountRestartAddress(t *testing.T) string {
	t.Helper()
	for range 100 {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(20000+mathrand.IntN(12000)))
		if _, given := accountRestartAddresses.LoadOrStore(addr, true); given {
			continue
		}
		if listener, err := net.Listen("tcp", addr); err == nil {
			if err := listener.Close(); err != nil {
				t.Fatal("could not release loopback reservation")
			}
			return addr
		}
	}
	t.Fatal("could not reserve a loopback address")
	return ""
}

func startAccountRestartAPI(t *testing.T, binary, root, addr string, env []string, args ...string) (*accountRestartProcess, string) {
	t.Helper()
	return startAPIChild(t, 3*time.Minute, binary, root, addr, env, args...)
}

// startAPIChild starts the API and waits until it is ready. The process is
// stopped when the test ends and killed when it lives longer than lifetime.
func startAPIChild(t *testing.T, lifetime time.Duration, binary, root, addr string, env []string, args ...string) (*accountRestartProcess, string) {
	t.Helper()
	baseURL := "http://" + addr
	ctx, cancel := context.WithTimeout(t.Context(), lifetime)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = root
	cmd.Env = slices.Concat(env, []string{"LISTEN_ADDR=" + addr, "APP_URL=" + baseURL, "FRONTEND_URL=" + baseURL})
	// Startup failures may contain connection details. Do not copy child output
	// into public CI logs; assertions report only the failed stage/status.
	output := &accountRestartOutput{}
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		t.Fatal("could not start the built API process")
	}
	p := &accountRestartProcess{cmd: cmd, done: make(chan struct{}), output: output}
	go func() { p.err = cmd.Wait(); close(p.done) }()
	t.Cleanup(func() {
		select {
		case <-p.done:
			return
		default:
		}
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-p.done:
		case <-time.After(30 * time.Second):
			_ = cmd.Process.Kill() // only this test's child, never other sessions
			select {
			case <-p.done:
			case <-time.After(5 * time.Second):
				t.Error("API child did not exit after bounded cleanup")
			}
		}
	})
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	deadline := time.NewTimer(60 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-p.done:
			t.Fatalf("API exited before readiness (stage %s, exit %d)", p.output.failureStage(), cmd.ProcessState.ExitCode())
		case <-t.Context().Done():
			t.Fatal("API readiness cancelled")
		case <-deadline.C:
			t.Fatal("API did not become ready within 60 seconds")
		case <-tick.C:
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+"/readyz", nil)
			if err != nil {
				t.Fatal("could not create readiness request")
			}
			res, err := client.Do(req)
			if err == nil {
				_ = res.Body.Close()
				if res.StatusCode == http.StatusOK {
					return p, baseURL
				}
			}
		}
	}
}

func (p *accountRestartProcess) stop(t *testing.T) {
	t.Helper()
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal("could not request normal API shutdown")
	}
	select {
	case <-p.done:
		if p.err != nil {
			t.Fatalf("API did not exit successfully after SIGTERM (stage %s, exit %d)", p.output.failureStage(), p.cmd.ProcessState.ExitCode())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("normal API shutdown exceeded 30 seconds")
	}
}

func accountRestartDatabaseState(t *testing.T, db *database.DB) string {
	t.Helper()
	if err := migrate.RequireCurrentSchema(t.Context(), db.Pool); err != nil {
		t.Fatal("synthetic database schema is not current and clean")
	}
	var valid bool
	if err := db.Pool.QueryRow(t.Context(), `SELECT
		NOT r.rolcanlogin AND NOT r.rolsuper AND NOT r.rolbypassrls
		AND has_table_privilege(r.oid,'public.skadia_activity_zone_profile','SELECT')
		AND NOT has_table_privilege(r.oid,'public.skadia_activity_zone_profile','INSERT,UPDATE,DELETE')
		AND NOT has_any_column_privilege(r.oid,'public.users','SELECT')
		AND has_table_privilege(r.oid,'public.best_efforts','SELECT')
		AND NOT has_table_privilege(r.oid,'public.best_efforts','INSERT,UPDATE,DELETE')
		AND has_table_privilege(r.oid,'public.best_effort_exclusions','SELECT')
		AND has_table_privilege(r.oid,'public.best_effort_exclusions','INSERT')
		AND has_table_privilege(r.oid,'public.best_effort_exclusions','DELETE')
		AND NOT has_table_privilege(r.oid,'public.best_effort_exclusions','UPDATE')
		AND (SELECT bool_and(relrowsecurity) FROM pg_class WHERE oid IN
			('public.best_efforts'::regclass,'public.best_effort_exclusions'::regclass))
		FROM pg_roles r WHERE rolname=public.skadia_db_role('skadia_request')`).Scan(&valid); err != nil || !valid {
		t.Fatal("account read grants or role attributes are invalid")
	}
	var snapshot string
	if err := db.Pool.QueryRow(t.Context(), `SELECT jsonb_build_object(
		'roles',(SELECT jsonb_agg(jsonb_build_array(rolname,rolsuper,rolinherit,rolcreaterole,rolcanlogin,rolbypassrls) ORDER BY rolname)
			FROM pg_roles WHERE rolname IN (public.skadia_db_role('skadia_request'),public.skadia_db_role('skadia_readonly'),public.skadia_db_role('skadia_stream'),public.skadia_db_role('skadia_push'))),
		'relations',(SELECT jsonb_agg(jsonb_build_array(relname,relowner,relacl,reloptions,relrowsecurity,relforcerowsecurity,
			CASE WHEN relkind='v' THEN pg_get_viewdef(oid,true) END) ORDER BY relname) FROM pg_class WHERE oid IN
			('public.users'::regclass,'public.best_efforts'::regclass,'public.best_effort_exclusions'::regclass,'public.skadia_activity_zone_profile'::regclass)),
		'policies',(SELECT jsonb_agg(jsonb_build_array(polrelid,polname,polcmd,polpermissive,polroles,pg_get_expr(polqual,polrelid),pg_get_expr(polwithcheck,polrelid)) ORDER BY polrelid,polname)
			FROM pg_policy WHERE polrelid IN ('public.best_efforts'::regclass,'public.best_effort_exclusions'::regclass)),
		'profile_columns',(SELECT jsonb_agg(jsonb_build_array(attname,attacl) ORDER BY attnum)
			FROM pg_attribute WHERE attrelid='public.users'::regclass AND attnum>0 AND NOT attisdropped)
		)::text`).Scan(&snapshot); err != nil {
		t.Fatal("could not snapshot synthetic account read permissions")
	}
	return snapshot + accountRestartHealthState(t, db)
}
