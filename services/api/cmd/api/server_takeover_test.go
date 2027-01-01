package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

const takeoverSetupEnv = "SKADIA_TEST_TAKEOVER_SETUP"

// Two servers share an installation while it changes from the login of its
// owner to logins of the server, and back. One of them fails without notice
// and the other one takes over: the two do not have to use the same login,
// and one can run the program of the previous version.
func TestServerTakeover(t *testing.T) {
	if os.Getenv(takeoverSetupEnv) == "1" {
		if code := runSetupCLI(nil); code != 0 {
			t.Fatal("setup exit code", code)
		}
		return
	}
	testdb.RequireSafeDSN(t)
	t.Run("previous program", func(t *testing.T) {
		t.Parallel()
		newTakeover(t).change(buildPreviousProgram(t))
	})
	t.Run("same program", func(t *testing.T) {
		t.Parallel()
		s := newTakeover(t)
		s.change(s.program)
	})
	t.Run("load and stop", func(t *testing.T) {
		t.Parallel()
		newTakeover(t).loadAndStop()
	})
}

// buildPreviousProgram builds the state this one is based on. The server
// comes from its test binary, which allows files outside of the directories
// of an installation and otherwise starts what the program starts.
func buildPreviousProgram(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	run := func(dir, name string, args ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), name, args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	head, err := run(root, "git", "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("the previous program needs the git history: %s", head)
	}
	// A checkout of a pull request or of main has its base as the first parent.
	base, err := run(root, "git", "merge-base", "HEAD", "origin/main")
	if err != nil || base == head {
		if base, err = run(root, "git", "rev-parse", "--verify", "HEAD^1"); err != nil {
			t.Fatalf("the previous program is not in the git history, check out at least two commits: %s", base)
		}
	}
	dir := t.TempDir()
	source, program := filepath.Join(dir, "source.tar"), filepath.Join(dir, "previous.test")
	for _, step := range [][]string{
		{root, "git", "archive", "--output=" + source, base, "services/api"},
		{dir, "tar", "-xf", source},
		{filepath.Join(dir, "services", "api"), "go", "test", "-c", "-o", program, "./cmd/api"},
	} {
		if out, err := run(step[0], step[1], step[2:]...); err != nil {
			t.Fatalf("build the previous program %s: %v\n%s", base, err, out)
		}
	}
	return program
}

// takeover is one installation and what the servers on it have in common.
type takeover struct {
	t                  *testing.T
	program, root, dsn string
	env                []string
	// own are the settings of a server with logins of its own.
	own             []string
	maps            string
	owner           *pgxpool.Pool
	client          *http.Client
	password, token string

	writers sync.WaitGroup
	mu      sync.Mutex
	// written has every gear name and recording start that was sent, with
	// whether a server confirmed it.
	written  map[string]bool
	problems []string
	// busy counts the writes that a server refused because another change to
	// the equipment was in progress.
	busy int
	day  atomic.Int64
}

type takeoverServer struct {
	process            *accountRestartProcess
	base, worker, name string
	own                bool
	// failed is set before the server stops answering.
	failed    atomic.Bool
	confirmed atomic.Int32
	endLoad   context.CancelFunc
}

func newTakeover(t *testing.T) *takeover {
	t.Helper()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := filepath.Abs("../../../../config/badrouter")
	if err != nil {
		t.Fatal(err)
	}
	s := &takeover{t: t, program: program, root: t.TempDir(), dsn: testdb.EmptyDSN(t), password: uuid.NewString(), written: map[string]bool{},
		client: &http.Client{Timeout: time.Minute, Transport: &http.Transport{MaxIdleConnsPerHost: 100}}}
	t.Cleanup(s.client.CloseIdleConnections)
	s.maps = serverLoginURL(t, s.dsn, dbrole.MapWork)
	// The previous program accepts these logins only with SKADIA_TEST_DATABASE_LOGINS.
	s.own = []string{"SKADIA_ACCOUNT_MODE=strict", "SKADIA_TEST_DATABASE_LOGINS=1", "API_DATABASE_URL=" + serverLoginURL(t, s.dsn, dbrole.API), "MAPWORK_DATABASE_URL=" + s.maps}
	s.env = append(accountRestartEnvironment(t, s.root, s.dsn), "BADROUTER_PROFILE_DIR="+profiles, settingChildEnv+"=1",
		"SKADIA_ACCOUNT_MODE=off", "SKADIA_TASK_WORKER=all",
		"BOOTSTRAP_ADMIN_USER=test_first", "BOOTSTRAP_ADMIN_EMAIL=first@example.invalid", "BOOTSTRAP_ADMIN_PASSWORD="+s.password)
	if s.owner, err = pgxpool.New(t.Context(), s.dsn); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.owner.Close)
	return s
}

// change takes an installation that a server of the program set up with the
// login of the owner to logins of the server and back. Three servers fail.
// The program also runs with logins of the server, so it has to know them.
func (s *takeover) change(program string) {
	before := s.start(program)
	s.token = s.signIn(before, "first@example.invalid")
	s.load(before)
	s.setUpDuringLoad()
	own := s.start(s.program, append(s.own, "DATABASE_URL=")...)
	s.load(own)
	s.fail(before, own)
	second := s.start(program, append(s.own, "DATABASE_URL=")...)
	s.load(second)
	s.fail(own, second)
	after := s.start(program)
	s.load(after)
	s.fail(second, after)
	after.endLoad()
	s.checkWritten()
	after.process.stop(s.t)
	s.checkReports()
}

func (s *takeover) start(program string, logins ...string) *takeoverServer {
	s.t.Helper()
	server := &takeoverServer{own: len(logins) > 0, endLoad: func() {}}
	server.process, server.base = startAPIChild(s.t, 15*time.Minute, program, s.root, accountRestartAddress(s.t),
		slices.Concat(s.env, logins), "-test.run=^TestAccountModeSetting$")
	if err := s.owner.QueryRow(s.t.Context(), "SELECT worker_id FROM task_workers ORDER BY started_at DESC LIMIT 1").Scan(&server.worker); err != nil {
		s.t.Fatal(err)
	}
	server.name = database.WorkerApplicationName(server.worker)
	return server
}

func (s *takeover) signIn(server *takeoverServer, email string) string {
	s.t.Helper()
	var session struct{ Token string }
	body := accountRestartRequest(s.t, s.client, server.base, http.MethodPost, "/api/v1/auth/login", "",
		map[string]string{"email": email, "password": s.password}, http.StatusOK)
	if json.Unmarshal(body, &session) != nil || session.Token == "" {
		s.t.Fatal("no session after the sign-in")
	}
	return session.Token
}

// startSetup runs "api setup" with the logins of the server.
func (s *takeover) startSetup() *exec.Cmd {
	s.t.Helper()
	cmd := exec.CommandContext(s.t.Context(), s.program, "-test.run=^TestServerTakeover$")
	cmd.Dir = s.root
	cmd.Env = slices.Concat(s.env, s.own, []string{takeoverSetupEnv + "=1", "LIBRARY_BASE_PATH=", "EXPORTS_BASE_PATH=", "IMPORTS_BASE_PATH="})
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	return cmd
}

// setUpDuringLoad interrupts a setup while it hands over the map tables and
// then runs two at once. Meanwhile a server answers requests as before.
func (s *takeover) setUpDuringLoad() {
	ctx := s.t.Context()
	var table string
	if err := s.owner.QueryRow(ctx, "SELECT max(rel) FROM skadia_rules.map_data WHERE starts_with(rel,'osm_') AND rel NOT IN ('osm_country_boundary_sources','osm_import_regions')").Scan(&table); err != nil {
		s.t.Fatal(err)
	}
	reader, err := s.owner.Begin(ctx)
	if err != nil {
		s.t.Fatal(err)
	}
	defer reader.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	if _, err := reader.Exec(ctx, "LOCK TABLE "+pgx.Identifier{table}.Sanitize()+" IN ACCESS SHARE MODE"); err != nil {
		s.t.Fatal(err)
	}
	owned := func() (n int, last bool) {
		if err := s.owner.QueryRow(ctx, `SELECT count(*), coalesce(bool_or(c.oid=to_regclass($2)), false) FROM pg_class c
			WHERE c.relkind IN ('r','p') AND c.relowner=to_regrole($1)`, dbrole.ForDatabase(dbrole.MapWork, s.owner.Config().ConnConfig.Database), table).Scan(&n, &last); err != nil {
			s.t.Fatal(err)
		}
		return n, last
	}
	interrupted := s.startSetup()
	s.await("the setup reaches the table that is in use", 3*time.Minute, func() string {
		var waiting bool
		if err := s.owner.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_locks WHERE relation=to_regclass($1) AND NOT granted AND mode='AccessExclusiveLock')", table).Scan(&waiting); err != nil {
			s.t.Fatal(err)
		}
		if n, _ := owned(); n == 0 || !waiting {
			return fmt.Sprintf("%d tables handed over, waiting=%t", n, waiting)
		}
		return ""
	})
	_ = interrupted.Process.Kill()
	_ = interrupted.Wait()
	if n, last := owned(); n == 0 || last {
		s.t.Fatalf("the setup was not interrupted half-way: %d tables handed over, the last one=%t", n, last)
	}
	if err := reader.Rollback(ctx); err != nil {
		s.t.Fatal(err)
	}
	for _, setup := range []*exec.Cmd{s.startSetup(), s.startSetup()} {
		if err := setup.Wait(); err != nil {
			s.t.Error("one of two setups at the same time:", err)
		}
	}
	var missing int
	if err := s.owner.QueryRow(ctx, `SELECT (SELECT count(*) FROM skadia_rules.map_handover) + (SELECT count(*) FROM skadia_rules.login_issues)
		+ (SELECT count(*) FROM skadia_rules.login_gaps)`).Scan(&missing); err != nil || missing != 0 {
		s.t.Fatalf("%d open points after the setup, %v", missing, err)
	}
}

// load writes to the server until it fails or endLoad. While the server is
// in order it confirms a write or says that another change to the equipment
// is in progress, which can be one of the other server.
func (s *takeover) load(server *takeoverServer) {
	ctx, cancel := context.WithCancel(s.t.Context())
	server.endLoad = cancel
	write := func(key, path, content string, payload []byte) {
		s.mu.Lock()
		s.written[key] = false
		s.mu.Unlock()
		status, answer, err := s.send(ctx, http.MethodPost, server.base+path, s.token, content, payload)
		s.mu.Lock()
		defer s.mu.Unlock()
		if status == http.StatusCreated {
			s.written[key] = true
			server.confirmed.Add(1)
		} else if status == http.StatusConflict && bytes.Contains(answer, []byte("workshop_busy")) {
			s.busy++
		} else if ctx.Err() == nil && !server.failed.Load() {
			s.problems = append(s.problems, fmt.Sprintf("%s: status %d, %v: %.300s", path, status, err, answer))
		}
	}
	repeat := func(pause time.Duration, step func()) {
		s.writers.Go(func() {
			for ctx.Err() == nil && !server.failed.Load() {
				step()
				select {
				case <-ctx.Done():
				case <-time.After(pause):
				}
			}
		})
	}
	for range 2 {
		repeat(50*time.Millisecond, func() {
			name := "Synthetic bike " + uuid.NewString()
			write(name, "/api/v1/gear", "application/json", fmt.Appendf(nil, `{"name":%q,"type":"bike"}`, name))
		})
	}
	repeat(time.Second, func() {
		start := time.Date(2020, 1, 1, 8, 0, 0, 0, time.UTC).AddDate(0, 0, int(s.day.Add(1)))
		content, payload := modeUpload(s.t, "gpx "+start.Format("2006-01-02T15:04")+" 60", nil)
		write(start.Format(time.RFC3339), "/api/v1/activities/upload", content, payload)
	})
	s.t.Cleanup(func() { cancel(); s.writers.Wait() })
}

func (s *takeover) send(ctx context.Context, method, address, token, content string, payload []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, err
	}
	if len(payload) > 0 {
		req.Header.Set("Content-Type", content)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := s.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, answer, err
}

// await waits until open returns nothing.
func (s *takeover) await(what string, limit time.Duration, open func() string) {
	s.t.Helper()
	for deadline := time.Now().Add(limit); ; time.Sleep(100 * time.Millisecond) {
		left := open()
		if left == "" {
			return
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("%s: not after %s: %s", what, limit, left)
		}
	}
}

// fail stops a server like a machine that disappears: it does nothing more,
// and its sessions stay open. The other one has to end them, whatever login
// they have, to go on with the work that can go on and to end the rest.
// Until the server is killed at the end, it cannot notice that the test is
// gone: a test that is killed meanwhile can leave it behind.
func (s *takeover) fail(failing, survivor *takeoverServer) {
	s.t.Helper()
	ctx, began := s.t.Context(), time.Now()
	db := s.owner.Config().ConnConfig.Database
	owner, api := s.owner.Config().ConnConfig.User, dbrole.ForDatabase(dbrole.API, db)
	logins := []string{owner}
	if failing.own {
		logins = []string{api, dbrole.ForDatabase(dbrole.MapWork, db)}
	}
	// What the failing server and commands next to it leave behind. The rows
	// say what their session says about itself, as those of a server do.
	resumed := s.plant(failing.worker, "recalc_best_efforts_all", "")
	ended := []string{s.plant(failing.worker, "synthetic_job", ""), s.plant("", "synthetic_owner", owner)}
	if survivor.own {
		// A server with the login of the owner looks only after its own.
		ended = append(ended, s.plant("", "synthetic_server", api))
	}
	foreign := s.plant("", "photo_clip_embed", owner)

	failing.failed.Store(true)
	if err := failing.process.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		s.t.Fatal(err)
	}
	failing.endLoad()
	for _, login := range logins {
		if n := s.sessions(failing, login); n == 0 {
			s.t.Errorf("the failed server had no session as %s", strings.TrimSuffix(login, "_"+db))
		}
	}
	s.await("takeover", 100*time.Second, func() string {
		// The limits apply to the time in the database, so nobody waits for them.
		if _, err := s.owner.Exec(ctx, `UPDATE task_workers SET heartbeat_at=now()-interval '200 seconds'
			WHERE worker_id=$1 AND heartbeat_at>now()-interval '190 seconds'`, failing.worker); err != nil {
			s.t.Fatal(err)
		}
		var open string
		if err := s.owner.QueryRow(ctx, `SELECT concat_ws(', ', (SELECT nullif(count(*),0)||' sessions' FROM pg_stat_activity WHERE datname=current_database() AND application_name=$1),
			(SELECT string_agg(coalesce(task_key,job_type),' ') FROM background_jobs WHERE status='running' AND (worker_id=$2 OR id=ANY($3::uuid[]))))`,
			failing.name, failing.worker, append(ended, resumed)).Scan(&open); err != nil {
			s.t.Fatal(err)
		}
		return open
	})
	// A lock of the failed server kept some writes waiting until now.
	confirmed := survivor.confirmed.Load()
	s.await("writes after the takeover", 30*time.Second, func() string {
		return map[bool]string{false: "none confirmed"}[survivor.confirmed.Load() > confirmed+2]
	})
	var problems []string
	rows, err := s.owner.Query(ctx, `SELECT format('%s: %s %s, of the survivor=%s', job_type, status, error, worker_id IS NOT DISTINCT FROM $1) FROM background_jobs
		WHERE (CASE WHEN id=$2 THEN status='completed' AND worker_id=$1 AND coalesce(error,'')=''
			WHEN id=ANY($3::uuid[]) THEN status='failed' AND error=$4
			WHEN id=$5 THEN status='running' ELSE true END) IS NOT TRUE`, survivor.worker, resumed, ended, tasks.CodeInterrupted, foreign)
	if err == nil {
		problems, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil || len(problems) > 0 {
		s.t.Errorf("after the takeover: %q, %v", problems, err)
	}
	if n := s.sessions(survivor, cmp.Or(map[bool]string{true: api}[survivor.own], owner)); n == 0 {
		s.t.Error("the other server has no session any more")
	}
	// Its service ends this one itself.
	if _, err := s.owner.Exec(ctx, "UPDATE background_jobs SET status='completed' WHERE id=$1", foreign); err != nil {
		s.t.Fatal(err)
	}
	_ = failing.process.cmd.Process.Kill()
	<-failing.process.done
	s.t.Logf("takeover after %s", time.Since(began).Round(time.Second))
}

// plant adds a running job of the worker, or of a login without a worker
// whose last session is gone. All sessions of the test come from the same
// address, so that writer gets one that nobody uses.
func (s *takeover) plant(worker, kind, writer string) (id string) {
	s.t.Helper()
	config := s.owner.Config().ConnConfig.Copy()
	if worker != "" {
		config.RuntimeParams["skadia.worker_id"] = worker
	}
	conn, err := pgx.ConnectConfig(s.t.Context(), config)
	if err != nil {
		s.t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(s.t.Context())) //nolint:errcheck
	if err = conn.QueryRow(s.t.Context(), "INSERT INTO background_jobs(user_id,job_type,status) VALUES($1,$2,'running') RETURNING id::text",
		tasks.SystemUserID, kind).Scan(&id); err == nil && writer != "" {
		_, err = conn.Exec(s.t.Context(), "UPDATE background_jobs SET writer_role=$2, writer_addr='192.0.2.1' WHERE id=$1", id, writer)
	}
	if err != nil {
		s.t.Fatal(kind, err)
	}
	return id
}

func (s *takeover) sessions(server *takeoverServer, login string) (n int) {
	s.t.Helper()
	if err := s.owner.QueryRow(s.t.Context(), "SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND application_name=$1 AND usename=$2",
		server.name, login).Scan(&n); err != nil {
		s.t.Fatal(err)
	}
	return n
}

// checkWritten compares what the servers confirmed with what is stored.
func (s *takeover) checkWritten() {
	s.t.Helper()
	s.writers.Wait()
	rows, err := s.owner.Query(s.t.Context(), `SELECT name, count(*) FROM gear WHERE starts_with(name,'Synthetic bike ') GROUP BY 1
		UNION ALL SELECT to_char(started_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS"Z"'), count(*) FROM activities GROUP BY 1`)
	if err != nil {
		s.t.Fatal(err)
	}
	stored := map[string]int{}
	var key string
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&key, &n}, func() error { stored[key] = n; return nil }); err != nil {
		s.t.Fatal(err)
	}
	confirmed, uploads := 0, 0
	for _, key := range slices.Sorted(maps.Keys(s.written)) {
		if s.written[key] {
			confirmed++
			if !strings.HasPrefix(key, "Synthetic") {
				uploads++
			}
		}
		if n := stored[key]; n > 1 || n == 0 && s.written[key] {
			s.t.Errorf("%s: confirmed=%t, stored %d times", key, s.written[key], n)
		}
	}
	s.t.Logf("%d of %d writes confirmed, %d of them recordings; %d refused during another change", confirmed, len(s.written), uploads, s.busy)
	if uploads < 10 || confirmed < 100 {
		s.t.Error("too few writes to show anything")
	}
	if len(s.problems) > 0 {
		s.t.Errorf("a server in order refused %d writes, the first one: %s", len(s.problems), s.problems[0])
	}
}

func (s *takeover) checkReports() {
	s.t.Helper()
	if reports, err := os.ReadFile(filepath.Join(s.root, "identity-reports")); err != nil || len(reports) > 0 {
		s.t.Errorf("identity reports: %s, %v", reports, err)
	}
}

// loadAndStop runs three servers at once, one of them with the login of the
// owner. Full pools stay within their limits, and a stop cancels what the
// server still runs with any login, and nothing of the others.
func (s *takeover) loadAndStop() {
	ctx := s.t.Context()
	if err := s.startSetup().Wait(); err != nil {
		s.t.Fatal("setup:", err)
	}
	stopping, other, old := s.start(s.program, s.own...), s.start(s.program, s.own...), s.start(s.program)
	s.token = s.signIn(old, "first@example.invalid")
	s.fillPool(stopping)

	// The last statement of a job does not end with the server that runs it.
	if _, err := s.owner.Exec(ctx, `CREATE SCHEMA takeover;
		CREATE FUNCTION takeover.hang() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS
			$$BEGIN PERFORM pg_sleep(600); RETURN NEW; END$$;
		CREATE TRIGGER takeover_hang BEFORE UPDATE ON background_jobs FOR EACH ROW
			WHEN (NEW.job_type='privacy_tracks' AND NEW.status<>'running') EXECUTE FUNCTION takeover.hang();
		INSERT INTO users(username,email,password_hash,registration_source,email_verified,is_active)
			SELECT 'test_'||n, n||'@example.invalid', password_hash, 'test', true, true FROM users, generate_series(1,3) n WHERE username='test_first'`); err != nil {
		s.t.Fatal(err)
	}
	hanging := func(server *takeoverServer) (n int) {
		if err := s.owner.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND application_name=$1 AND wait_event='PgSleep'", server.name).Scan(&n); err != nil {
			s.t.Fatal(err)
		}
		return n
	}
	cancelled := map[*takeoverServer]chan error{}
	for i, server := range []*takeoverServer{stopping, other, old} {
		accountRestartRequest(s.t, s.client, server.base, http.MethodPost, "/api/v1/privacy-zones", s.signIn(server, fmt.Sprintf("%d@example.invalid", i+1)),
			map[string]any{"name": "Synthetic zone", "lat": 1.04, "lng": 1.02, "radius_m": 200}, http.StatusCreated)
		want := 1
		if server.own {
			want = 2
			// The server gives its own statements for map data a limit.
			config, err := pgx.ParseConfig(s.maps)
			if err != nil {
				s.t.Fatal("parse the address of the login for map data")
			}
			config.RuntimeParams["application_name"] = server.name
			conn, err := pgx.ConnectConfig(ctx, config)
			if err != nil {
				s.t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := conn.Exec(ctx, "SELECT pg_sleep(600)")
				_ = conn.Close(context.WithoutCancel(ctx))
				done <- err
			}()
			cancelled[server] = done
		}
		s.await("hanging statements", 30*time.Second, func() string {
			if n := hanging(server); n != want {
				return fmt.Sprintf("%d of %d", n, want)
			}
			return ""
		})
	}
	stopping.process.stop(s.t)
	select {
	case err := <-cancelled[stopping]:
		if pg, ok := errors.AsType[*pgconn.PgError](err); !ok || pg.Code != "57014" {
			s.t.Errorf("the statement for map data ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		s.t.Error("the statement for map data still runs")
	}
	if a, b, c := hanging(stopping), hanging(other), hanging(old); a != 0 || b != 2 || c != 1 {
		s.t.Errorf("statements after the first stop: %d of the stopped server, %d and %d of the others", a, b, c)
	}
	s.fillPool(old) // only now, because idle connections of both would add up
	old.process.stop(s.t)
	if a, b := hanging(old), hanging(other); a != 0 || b != 2 {
		s.t.Errorf("statements after the second stop: %d of the stopped server, %d of the other one", a, b)
	}
	if _, err := s.owner.Exec(ctx, "SELECT pg_cancel_backend(pid) FROM pg_stat_activity WHERE datname=current_database() AND wait_event='PgSleep'"); err != nil {
		s.t.Error(err)
	}
	s.checkReports()
}

// fillPool sends more requests at once than the server has connections and
// lets them wait in the database until the server has sent a heartbeat.
func (s *takeover) fillPool(server *takeoverServer) {
	s.t.Helper()
	ctx, db := s.t.Context(), s.owner.Config().ConnConfig.Database
	blocker, err := s.owner.Begin(ctx)
	if err != nil {
		s.t.Fatal(err)
	}
	defer blocker.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	if _, err := blocker.Exec(ctx, "LOCK TABLE gear IN ACCESS EXCLUSIVE MODE"); err != nil {
		s.t.Fatal(err)
	}
	var requests sync.WaitGroup
	var refused atomic.Int32
	for range 60 {
		requests.Go(func() {
			if status, _, err := s.send(ctx, http.MethodGet, server.base+"/api/v1/gear", s.token, "", nil); err != nil || status != http.StatusOK {
				refused.Add(1)
			}
		})
	}
	// 40 connections for a server, with 8 of them for map data when it has a
	// login for that, and one of its own for the heartbeat.
	limits := map[string]int{s.owner.Config().ConnConfig.User: 41}
	main := s.owner.Config().ConnConfig.User
	if server.own {
		main = dbrole.ForDatabase(dbrole.API, db)
		limits = map[string]int{main: 33, dbrole.ForDatabase(dbrole.MapWork, db): 8}
	}
	most := map[string]int{}
	since := time.Now()
	s.await("a heartbeat with full pools", 45*time.Second, func() string {
		for login := range limits {
			most[login] = max(most[login], s.sessions(server, login))
		}
		if most[main] < limits[main] {
			since = time.Now()
			return fmt.Sprint(most[main], " sessions")
		}
		var alive bool
		if err := s.owner.QueryRow(ctx, "SELECT heartbeat_at>$2 FROM task_workers WHERE worker_id=$1", server.worker, since).Scan(&alive); err != nil {
			s.t.Fatal(err)
		}
		return map[bool]string{false: "no heartbeat"}[alive]
	})
	if err := blocker.Rollback(ctx); err != nil {
		s.t.Fatal(err)
	}
	requests.Wait()
	if n := refused.Load(); n > 0 {
		s.t.Errorf("%d requests got no answer", n)
	}
	for login, limit := range limits {
		s.t.Logf("%s: %d sessions, limit %d", strings.TrimSuffix(login, "_"+db), most[login], limit)
		if most[login] == 0 || most[login] > limit {
			s.t.Errorf("%d sessions of a login with a limit of %d", most[login], limit)
		}
	}
}
