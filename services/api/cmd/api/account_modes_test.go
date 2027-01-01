package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// modeDay is when the test program started: one day for all servers, and the
// databases they start from are younger.
var modeDay = time.Now().UTC()

const (
	modeChildEnv = "SKADIA_TEST_ACCOUNT_MODE_CHILD"
	// modePassword is the password of the first administrator; the plan
	// signs in with it.
	modePassword = "Synthetic-Passw0rd-1234!"
)

// TestAccountModes runs every area of the plan against three servers, each a
// child process with task workers on a database of its own: two with the
// account switch off and one in the strict mode. Every answer, the rows of
// the account after every step that writes and the content of every table at
// the end have to be the same. The two servers without the switch show that
// the masks hide exactly what differs between two runs of the same program.
// One area alone: -run 'TestAccountModes/^gear$'.
func TestAccountModes(t *testing.T) {
	if mode := os.Getenv(modeChildEnv); mode != "" {
		replaceModeServices()
		serveAccountChild(t, map[string]dbaccount.Mode{"off": dbaccount.Off, "strict": dbaccount.Strict}[mode])
		return
	}
	testdb.RequireSafeDSN(t)
	routes := readModeRoutes(t)
	parts, plan, problems := readModePlan(t, routes)
	rest, more := parseModeRest(readModeFile(t, modeOpenPath))
	masks, last := parseModeMasks(readModeFile(t, modeMaskPath))
	known := modeKnownKeys(routes)
	if problems = slices.Concat(problems, more, last, modeCoverage(plan, rest, known)); len(problems) > 0 {
		t.Fatal(strings.Join(problems, "\n"))
	}
	used, ran := map[string]bool{}, 0
	for _, part := range parts {
		t.Run(part.area, func(t *testing.T) {
			off, strict := compareModes(t, part.steps, masks, known)
			for _, run := range []*modeRun{off, strict} {
				maps.Copy(used, run.form.used)
			}
			ran++
			if ran == 1 {
				checkModeChecks(t, part.steps, off, strict)
			}
		})
	}
	if ran == len(parts) && !t.Failed() {
		for name, mask := range masks {
			// A field that chance leaves out has the kind "any".
			if !used[name] && mask.kind != "any" {
				t.Errorf("%s: no row and no answer has %s, remove the mask", modeMaskPath, name)
			}
		}
	}
}

// compareModes runs one area and returns a server without the switch and the
// strict one.
func compareModes(t *testing.T, plan []modeStep, masks modeMasks, known map[string]string) (off, strict *modeRun) {
	runs := make([]*modeRun, 3)
	t.Run("servers", func(t *testing.T) {
		for i, label := range []string{"off", "off again", "strict"} {
			t.Run(label, func(t *testing.T) {
				t.Parallel()
				runs[i] = runModePlan(t, label, strings.Fields(label)[0], plan, masks)
			})
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	off, strict = runs[0], runs[2]
	t.Logf("%d steps that cover %d routes, job kinds and tasks; %d rows in %d tables; servers ready after %s, plan run in %s, of that %s waiting for the server to finish and %s reading rows",
		len(plan), len(modeCounted(plan)), modeRowCount(off.raw), len(off.raw), off.ready.Round(time.Second), off.took.Round(time.Second),
		off.waited.Round(time.Second), off.read.Round(time.Second))
	report := func(what string, problems []string) {
		t.Helper()
		if len(problems) > 0 {
			t.Errorf("%s:\n%s", what, strings.Join(problems, "\n"))
		}
	}
	for _, task := range off.tasks {
		if known["task "+task] == "" {
			t.Errorf("modeKnownKeys lacks the scheduled task %s", task)
		}
	}
	for _, run := range runs {
		report("server "+run.label, run.check(plan, run != strict))
	}
	report("two servers without the switch differ: correct the masks or the plan", off.differences(plan, runs[1]))
	report("the strict server differs from the one without the switch", off.differences(plan, strict))
	if t.Failed() {
		t.FailNow()
	}
	return off, strict
}

// checkModeChecks shows on the runs of one area that the checks notice a
// fault.
func checkModeChecks(t *testing.T, plan []modeStep, off, strict *modeRun) {
	t.Run("a run that broke off is refused", func(t *testing.T) {
		broken := *off
		broken.steps, broken.stopped = off.steps[:len(off.steps)/2], false
		if len(broken.check(plan, true)) < 2 {
			t.Error("a server that neither ran every step nor stopped passes")
		}
	})
	t.Run("a server in the other mode is refused", func(t *testing.T) {
		if len(off.check(plan, false)) == 0 || len(strict.check(plan, true)) == 0 {
			t.Error("a server passes for one in the other mode")
		}
	})
	t.Run("a role that gets another answer is refused", func(t *testing.T) {
		seen := 0
		for i, step := range plan {
			for k, role := range step.roles {
				other := *off
				other.steps = slices.Clone(off.steps)
				other.steps[i].roles = slices.Clone(off.steps[i].roles)
				other.steps[i].roles[k].has = !role.shown
				if len(other.check(plan, true)) == 0 {
					t.Errorf("%s: %s may see another object unnoticed", step.at, role.who)
				}
				other.steps[i].roles[k].answer += "x"
				if len(off.differences(plan, &other)) == 0 {
					t.Errorf("%s: another answer to %s goes unnoticed", step.at, role.who)
				}
				seen++
			}
		}
		if seen == 0 {
			t.Error("no step is repeated in another role")
		}
	})
	t.Run("a changed value behind a mask shows", func(t *testing.T) {
		for _, change := range []struct{ what, table, field, value string }{
			{"a time outside the run", "tags", "created_at", `"2001-02-03T04:05:06+00:00"`},
			{"another name", "tags", "name", `"Changed tag"`},
			{"a session of fifty years", "refresh_tokens", "expires_at", strconv.Quote(time.Now().AddDate(50, 0, 0).Format(time.RFC3339))},
		} {
			changed := maps.Clone(off.raw)
			var row map[string]json.RawMessage
			if rows := off.raw[change.table]; len(rows) == 0 || json.Unmarshal([]byte(rows[0]), &row) != nil || row[change.field] == nil {
				t.Fatalf("no row of %s with %s to change", change.table, change.field)
			}
			row[change.field] = json.RawMessage(change.value)
			text, _ := json.Marshal(row)
			changed[change.table] = append([]string{string(text)}, off.raw[change.table][1:]...)
			other := *off
			other.content = off.form.rows(changed)
			if len(off.differences(plan, &other)) == 0 {
				t.Errorf("%s goes unnoticed", change.what)
			}
		}
	})
}

// modeRun is what one server did with the plan.
type modeRun struct {
	label   string
	form    *modeForm
	steps   []modeAnswer
	missed  map[string]string   // the runs of job and task steps, unless one completed
	tasks   []string            // scheduled tasks the server registered
	raw     map[string][]string // rows of every table after the server stopped
	content map[string][]string // their form
	reports string              // database identity reports of the server
	roles   []string            // database roles that wrote tags
	stopped bool
	// How long the server took to start and the plan to run, and how much of
	// that went into waiting for the server to finish and into reading rows.
	ready, took, waited, read time.Duration
}

// modeAnswer is the outcome of one step: the answers to the other account
// and to the sender in their form, and the rows of the owner afterwards.
type modeAnswer struct {
	foreign               int
	answer, foreignAnswer string
	has, foreignHas       bool
	foreignChanged        bool
	touched               []string // rows that a read step before it changed
	lacked                bool     // the answer does not contain lacks=
	changed               bool
	roles                 []modeRoleAnswer
	rows                  map[string][]string
}

type modeRoleAnswer struct {
	status int
	answer string
	has    bool
}

// modeInstallation are the owners of the jobs that belong to no account.
var modeInstallation = []string{tasks.SystemUserID, uuid.Nil.String()}

type modeServer struct {
	t             *testing.T
	run           *modeRun
	base, metrics string
	db            *pgxpool.Pool
	mail          *modeMail
	saved         map[string][]byte
	tables        []testdb.AccountTable
	installation  []testdb.AccountTable // what belongs to no account
	tokens        map[string]string
	cookies       map[string][]*http.Cookie
	client        *http.Client            // for the metrics
	clients       map[string]*http.Client // by sender
	// The rows by owner as last read, as long as no request went out since
	// that may change them: the next step starts from them. looked says that
	// requests went out that must not.
	printed map[string]map[string][]string
	looked  bool
	// The rows from before the last step that writes.
	before map[string][]string
}

func runModePlan(t *testing.T, label, mode string, plan []modeStep, masks modeMasks) *modeRun {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := filepath.Abs("../../../../config/badrouter")
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	dsn, root, metrics := modeDatabases[label].DSN(t), t.TempDir(), accountRestartAddress(t)
	// A database session holds up to 100 MB once it has seen most tables. Three
	// servers that keep all their idle ones are too much for a test database.
	server, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := server.Query()
	query.Set("pool_max_conn_idle_time", "2s")
	query.Set("pool_health_check_period", "1s")
	server.RawQuery = query.Encode()
	env := append(accountRestartEnvironment(t, root, server.String()), "BADROUTER_PROFILE_DIR="+profiles, modeChildEnv+"="+mode,
		"BOOTSTRAP_ADMIN_USER=test_first", "BOOTSTRAP_ADMIN_EMAIL=first@example.invalid", "BOOTSTRAP_ADMIN_PASSWORD="+modePassword,
		"SKADIA_TASK_WORKER=all", "LIBRARY_SYNC_ENABLED=true", metricsAddrEnv+"="+metrics, "SKADIA_DEPLOYMENT_PROFILE=full",
		"HOTFOLDER_PATH="+filepath.Join(root, "hotfolder"))
	mail := &modeMail{tokens: map[string]string{}}
	env = append(env, modeServices(t, mail)...)
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	// To plan the query over every table takes longer than to run it.
	config.ConnConfig.RuntimeParams["plan_cache_mode"] = "force_generic_plan"
	config.MaxConns = 1
	db, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	writeModeFiles(t, root, db)
	lifetime := time.Hour
	if deadline, ok := t.Deadline(); ok {
		lifetime = time.Until(deadline) - 30*time.Second
	}
	process, base := startAPIChild(t, lifetime, exe, root, accountRestartAddress(t), env, "-test.run=^TestAccountModes$")
	run := &modeRun{label: label, missed: map[string]string{}, ready: time.Since(began),
		form: newModeForm(masks, modeDay)}
	for name, value := range map[string]string{"base": base, "root": root, "day": modeDay.Format(time.DateOnly), "from": modeDay.AddDate(0, 0, -14).Format(time.DateOnly)} {
		run.form.capture(name, value)
	}
	s := &modeServer{t: t, run: run, base: base, metrics: "http://" + metrics + "/metrics", db: db, mail: mail, saved: map[string][]byte{}, tokens: map[string]string{}, printed: map[string]map[string][]string{}, cookies: map[string][]*http.Cookie{},
		client: &http.Client{Timeout: time.Minute}, clients: map[string]*http.Client{},
		tables:       slices.Concat(testdb.AccountTables(t, db, ""), testdb.WholeTables(t, db, "shared")),
		installation: testdb.WholeTables(t, db, "catalog", "system")}
	if len(s.tables) < 150 {
		t.Fatalf("only %d tables in the register", len(s.tables))
	}
	if _, err := db.Exec(t.Context(), modeWitness); err != nil {
		t.Fatal(err)
	}
	s.idle()
	for _, step := range plan {
		run.steps = append(run.steps, s.step(step))
	}
	s.idle()
	run.steps[len(plan)-1].touched = append(run.steps[len(plan)-1].touched, s.touched()...)
	for _, step := range plan {
		if kind, name, _ := strings.Cut(step.key, " "); kind != "route" && step.key != "" {
			column := map[string]string{"job": "job_type", "task": "task_key"}[kind]
			accounts, trigger := []string{run.form.values[step.who]}, ""
			if step.who == "system" {
				accounts = modeInstallation
			}
			if step.byHand() {
				trigger = tasks.TriggerManual // the others start when they like
			}
			// A frequent task leaves the end of its run in the schedule only,
			// and three kinds of jobs have tables of their own.
			missed := ""
			if err := db.QueryRow(t.Context(), `SELECT CASE WHEN bool_or(status='completed' AND coalesce(error,'')='' AND $3 IN ('', triggered_by) AND user_id=ANY($1))
                THEN '' ELSE coalesce(string_agg(concat_ws(' ', status, triggered_by, error, user_id), '; '), 'none') END FROM (
                SELECT user_id::text, status, error, triggered_by FROM background_jobs WHERE `+column+`=$2
                UNION ALL SELECT ($1::text[])[1], last_status, last_error, $3 FROM task_schedules WHERE last_job_id IS NULL AND 'task_key'=$4 AND task_key=$2
                UNION ALL SELECT user_id::text, status, NULL, $3 FROM garmin_import_jobs WHERE $2='garmin_import'
                UNION ALL SELECT user_id::text, status, NULL, $3 FROM strava_import_jobs WHERE $2='strava_import'
                UNION ALL SELECT actor_user_id::text, status, NULL, $3 FROM segment_recalculation_runs WHERE $2='segment_recalculation') runs`,
				accounts, name, trigger, column).Scan(&missed); err != nil {
				t.Fatal(err)
			}
			run.missed[step.key] = missed
		}
	}
	var listed []struct{ Key string }
	if status, raw := s.send("admin", http.MethodGet, "/api/v1/admin/tasks", ""); status != http.StatusOK || json.Unmarshal([]byte(raw), &listed) != nil || len(listed) == 0 {
		t.Fatalf("the server does not list its scheduled tasks: status %d", status)
	}
	for _, task := range listed {
		run.tasks = append(run.tasks, task.Key)
	}
	if err := db.QueryRow(t.Context(), `SELECT array_agg(DISTINCT role ORDER BY role) FROM mode_witness.seen`).Scan(&run.roles); err != nil {
		t.Fatal(err)
	}
	run.took = time.Since(began) - run.ready
	process.stop(t)
	run.stopped = true
	reports, err := os.ReadFile(filepath.Join(root, "identity-reports"))
	if err != nil {
		t.Fatal(err)
	}
	run.reports = string(reports)
	run.raw = modeWithoutOwnRuns(t, modeQueueRuns(t, modeCountedRequests(t, s.everyTable())))
	run.raw["files"] = modeFiles(t, root)
	run.content = run.form.rows(run.raw)
	return run
}

// modeFiles returns the paths of the files a server left behind. The watcher of
// the library writes its state for the first time a minute after the start, and
// whether a plan takes that long is chance.
func modeFiles(t *testing.T, root string) (paths []string) {
	t.Helper()
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && path != filepath.Join(root, "library_base_path", "_cache", "watcher_state.json") {
			paths = append(paths, strings.TrimPrefix(path, root))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return paths
}

// modeWitness notes the role of every statement that writes tags. It shows
// in which mode a server really runs: only with the switch does a request
// take a role. The setting keeps its value inside the definer function.
const modeWitness = `CREATE SCHEMA mode_witness;
    CREATE TABLE mode_witness.seen (role text NOT NULL);
    CREATE FUNCTION mode_witness.note() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS
        $$BEGIN INSERT INTO mode_witness.seen VALUES (current_setting('role')); RETURN NULL; END$$;
    CREATE TRIGGER mode_witness AFTER INSERT OR UPDATE OR DELETE ON public.tags FOR EACH STATEMENT EXECUTE FUNCTION mode_witness.note()`

// modeNoOwnRuns puts off what the scheduler would start unasked: a task that
// runs at start begins at a random moment of the first two minutes, and one
// with a short interval in the middle of the plan.
const modeNoOwnRuns = `UPDATE task_schedules SET next_run_at = now() + interval '1 day'
    WHERE next_run_at < now() + interval '1 hour' AND coalesce(next_trigger, 'start') = 'start'`

// modeWithoutOwnRuns takes out of the rows of a server what its
// scheduler did unasked for the installation. A maintenance task that runs
// at start begins at a random moment of the first two minutes, and one with
// a time of day when the clock says so: whether such a run fell into the
// plan is chance, and so is whether the stop of the server cut it off. Left
// out are the job rows of these runs that completed without an error or were
// cut off and, in the built-in schedules, the fields that a run changes. A
// run that failed and the runs of an account stay and show.
func modeWithoutOwnRuns(t *testing.T, tables map[string][]string) map[string][]string {
	t.Helper()
	text := func(raw json.RawMessage) string {
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	}
	change := func(table string, keep func(row map[string]json.RawMessage) bool) {
		var kept []string
		for _, raw := range tables[table] {
			var row map[string]json.RawMessage
			if err := json.Unmarshal([]byte(raw), &row); err != nil {
				t.Fatalf("a row of %s: %v", table, err)
			}
			if keep(row) {
				out, _ := json.Marshal(row)
				kept = append(kept, string(out))
			}
		}
		if tables[table] = kept; kept == nil {
			delete(tables, table)
		}
	}
	change("background_jobs", func(row map[string]json.RawMessage) bool {
		own := text(row["user_id"]) == tasks.SystemUserID && slices.Contains([]string{tasks.TriggerStart, tasks.TriggerSchedule}, text(row["triggered_by"]))
		outcome := [2]string{text(row["status"]), text(row["error"])}
		return !own || outcome != [2]string{"completed", ""} && outcome != [2]string{"failed", tasks.ErrCauseShutdown.Error()}
	})
	change("task_schedules", func(row map[string]json.RawMessage) bool {
		if text(row["builtin_key"]) != "" {
			for _, field := range []string{"next_run_at", "next_trigger", "last_run_at", "last_status", "last_error", "last_job_id"} {
				if _, ok := row[field]; !ok {
					t.Fatalf("task_schedules has no field %s", field)
				}
				row[field] = json.RawMessage(`"<own run>"`)
			}
		}
		return true
	})
	return tables
}

// step sends one step of the plan. A step that names an object goes out as
// another account first.
func (s *modeServer) step(step modeStep) (r modeAnswer) {
	if step.byHand() {
		r.touched = s.touched()
		s.before = s.rows(step)
		key := strings.TrimPrefix(step.key, "task ")
		var schedule string
		if err := s.db.QueryRow(s.t.Context(), `SELECT id::text FROM task_schedules WHERE $1 IN (builtin_key, task_key) ORDER BY builtin_key LIMIT 1`, key).Scan(&schedule); err != nil {
			s.t.Fatalf("%s: the schedule of %s: %v", step.at, key, err)
		}
		if status, _ := s.send("admin", http.MethodPost, "/api/v1/admin/task-schedules/"+schedule+"/run-now", ""); status != http.StatusAccepted {
			s.t.Fatalf("%s: status %d for starting %s by hand", step.at, status, key)
		}
		clear(s.printed)
	}
	if step.file != "" {
		r.touched = s.touched()
		s.load(step)
		return r
	}
	if step.kind == "mail" {
		s.idle()
		token := s.mail.token(step.who)
		if token == "" {
			s.t.Fatalf("%s: no mail with a link", step.at)
		}
		s.run.form.capture(step.capture[0][0], token)
		return r
	}
	if step.method == "" {
		s.idle()
		after := s.rows(step)
		r.changed = step.table != "" && !slices.ContainsFunc(strings.Split(step.table, ","), func(table string) bool { return slices.Equal(s.before[table], after[table]) })
		return r
	}
	form := func(raw string) string { return s.run.form.answer(step.route, raw) }
	contains := func(raw, text string) bool {
		var line bytes.Buffer
		if json.Compact(&line, []byte(raw)) == nil {
			raw = line.String()
		}
		return strings.Contains(raw, s.filled(text))
	}
	has := func(raw string) bool { return step.has != "" && contains(raw, step.has) }
	// What a request to read changes shows at the next step of another kind,
	// against the rows from before the first one.
	look := step.kind == "read" && !step.print
	if !look {
		r.touched = s.touched()
	}
	var before map[string][]string
	if (step.owner == modeEach || step.owner == modeEveryone || s.run.form.values[step.owner] != "") && (look || step.names || step.print) {
		before = s.rows(step)
	}
	if step.names {
		other := map[string]string{"a": "b", "link": "guest"}[step.who]
		if other == "" {
			other = "a"
		}
		var raw string
		r.foreign, raw = s.send(other, step.method, step.path, step.body)
		// A refusal repeats the path that was asked for.
		r.foreignHas = r.foreign/100 == 2 && has(raw)
		r.foreignAnswer = form(raw)
	}
	for _, role := range step.roles {
		status, raw := s.send(role.who, step.method, step.path, step.body)
		r.roles = append(r.roles, modeRoleAnswer{status, form(raw), status/100 == 2 && has(raw)})
	}
	if (step.names || step.changes && len(step.roles) > 0) && !look {
		clear(s.printed)
		after := s.rows(step)
		r.foreignChanged, before = !reflect.DeepEqual(before, after), after
	}
	if look {
		s.looked = true
	} else {
		clear(s.printed)
	}
	status, raw := s.send(step.who, step.method, step.path, step.body)
	if want := (modeStatus{step.status, step.strict}).in(s.run.label != "strict"); status != want {
		// The steps after it build on this one.
		also := ""
		if step.names {
			also = fmt.Sprintf("; another account gets status %d, want %d", r.foreign, step.foreign.in(s.run.label != "strict"))
		}
		s.t.Fatalf("%s: %s %s: status %d, want %d: %.300s%s", step.at, step.method, step.path, status, want, form(raw), also)
	}
	doc := any(nil)
	if json.Unmarshal([]byte(raw), &doc) != nil {
		// The first line of another answer ends with the target of a redirect.
		line, _, _ := strings.Cut(raw, "\n")
		doc = map[string]any{"location": line[strings.LastIndex(line, " ")+1:]}
	}
	if doc != nil {
		if token, _ := modeValue(doc, "token").(string); token != "" {
			s.tokens[step.who] = token
		}
		for _, capture := range step.capture {
			if capture[1] == "*" {
				_, file, _ := strings.Cut(raw, "\n") // after the line with its type
				if json.Valid([]byte(raw)) {
					file = raw
				}
				s.saved[capture[0]] = []byte(file)
				continue
			}
			field, parameter, _ := strings.Cut(capture[1], "?")
			value, _ := modeValue(doc, field).(string)
			if number, ok := modeValue(doc, field).(float64); ok {
				value = strconv.FormatFloat(number, 'f', -1, 64)
			} else if parameter != "" {
				link, _ := url.Parse(value)
				value = link.Query().Get(parameter)
			}
			if value == "" {
				s.t.Fatalf("%s: the answer has no %s", step.at, capture[1])
			}
			s.run.form.capture(capture[0], value)
		}
	}
	r.has, r.lacked = has(raw), step.lacks == "" || !contains(raw, step.lacks)
	r.answer = form(raw)
	if step.print {
		after := s.rows(step)
		s.before, r.changed = before, !reflect.DeepEqual(before, after)
		r.rows = modeQueueRuns(s.t, maps.Clone(after))
	}
	return r
}

// load runs the SQL of a step as the owner of the database and captures the
// names and values that its last statement returns.
func (s *modeServer) load(step modeStep) {
	s.idle()
	clear(s.printed)
	conn, err := s.db.Acquire(s.t.Context())
	if err != nil {
		s.t.Fatal(err)
	}
	defer conn.Release()
	results, err := conn.Conn().PgConn().Exec(s.t.Context(), s.filled(readModeFile(s.t, step.file))).ReadAll()
	if err != nil {
		s.t.Fatalf("%s: %s: %v", step.at, step.file, err)
	}
	for _, row := range results[len(results)-1].Rows {
		s.run.form.capture(string(row[0]), string(row[1]))
	}
}

// rows returns the rows of the owner of the step in their form, once the
// server is idle. What a step captures changes the form, not the rows.
func (s *modeServer) rows(step modeStep) map[string][]string {
	s.t.Helper()
	of := func(owner string) map[string][]string {
		if owner != modeEveryone && s.run.form.values[owner] == "" {
			s.t.Fatalf("%s: no step before it captured the id of %s", step.at, owner)
		}
		if s.printed[owner] == nil {
			s.printed[owner] = s.read(owner)
		}
		return s.form(s.printed[owner])
	}
	if step.owner != modeEach {
		return of(step.owner)
	}
	all := map[string][]string{}
	for _, owner := range modePeople {
		for table, rows := range of(owner) {
			all[owner+":"+table] = rows
		}
	}
	return all
}

// read returns the rows of an account. The administrator stands for the
// installation as well: its settings, its map data and its own jobs.
func (s *modeServer) read(owner string) map[string][]string {
	s.idle()
	defer func(began time.Time) { s.run.read += time.Since(began) }(time.Now())
	if owner == modeEveryone {
		tables := modeWithoutOwnRuns(s.t, modeCountedRequests(s.t, s.everyTable()))
		delete(tables, "server_settings") // what the running server
		delete(tables, "task_workers")    // tells about itself
		return tables
	}
	tables, accounts := s.tables, []string{s.run.form.values[owner]}
	if owner == "admin" {
		tables, accounts = slices.Concat(tables, s.installation), slices.Concat(accounts, modeInstallation, []string{""})
	}
	return modeWithoutOwnRuns(s.t, modeCountedRequests(s.t, testdb.AccountRows(s.t, s.db, tables, accounts...)))
}

// modeCountedRequests turns each counter of requests into one row for every
// request, with the length of its window in place of the window. A counter
// belongs to a minute of the clock, so that the same two requests are one row
// or two.
func modeCountedRequests(t *testing.T, tables map[string][]string) map[string][]string {
	t.Helper()
	var requests []string
	for _, raw := range tables["agent_rate_limits"] {
		var row map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &row); err != nil {
			t.Fatalf("a row of agent_rate_limits: %v", err)
		}
		count, err := strconv.Atoi(string(row["count"]))
		if err != nil {
			t.Fatalf("the count of agent_rate_limits: %v", err)
		}
		var begin, end time.Time
		if err := errors.Join(json.Unmarshal(row["window_start"], &begin), json.Unmarshal(row["expires_at"], &end)); err != nil {
			t.Fatalf("the window of agent_rate_limits: %v", err)
		}
		row["count"], row["window_start"] = json.RawMessage("1"), json.RawMessage(`"<window>"`)
		row["expires_at"], _ = json.Marshal(end.Sub(begin).String())
		out, _ := json.Marshal(row)
		requests = append(requests, slices.Repeat([]string{string(out)}, count)...)
	}
	if requests != nil {
		tables["agent_rate_limits"] = requests
	}
	return tables
}

// modeQueueKinds are the jobs that work through a queue of the account.
var modeQueueKinds = []string{database.JobTypeCountingRefresh, database.JobTypeRecordingGroupSports, database.JobTypeSegmentEffortZones,
	database.JobTypeSportChanges, database.JobTypeStreamRecompute, database.JobTypeValueTransition}

// modeQueueRuns takes out the completed jobs of modeQueueKinds. Whether an
// entry of a queue finds a job that still runs or needs another one is
// chance, so only two servers are compared without them. What is left in the
// queue, what the jobs wrote and a job that failed stay and show.
func modeQueueRuns(t *testing.T, tables map[string][]string) map[string][]string {
	t.Helper()
	for table := range tables {
		// The rows of modeEach have the account ahead of the table.
		if table == "background_jobs" || strings.HasSuffix(table, ":background_jobs") {
			tables[table] = slices.DeleteFunc(slices.Clone(tables[table]), func(raw string) bool { return modeQueueRun(t, raw) })
		}
	}
	return tables
}

func modeQueueRun(t *testing.T, raw string) bool {
	t.Helper()
	var row struct {
		Kind   string  `json:"job_type"`
		Status string  `json:"status"`
		Error  *string `json:"error"`
	}
	if err := json.Unmarshal([]byte(raw), &row); err != nil {
		t.Fatalf("a row of background_jobs: %v", err)
	}
	return slices.Contains(modeQueueKinds, row.Kind) && row.Status == "completed" && row.Error == nil
}

// form gives the ids of the jobs that modeQueueRuns takes out no number:
// their count is chance and would move the numbers of all ids after them.
func (s *modeServer) form(rows map[string][]string) map[string][]string {
	defer func(began time.Time) { s.run.read += time.Since(began) }(time.Now())
	out := s.run.form.rows(modeQueueRuns(s.t, maps.Clone(rows)))
	for _, raw := range rows["background_jobs"] {
		if modeQueueRun(s.t, raw) {
			out["background_jobs"] = append(out["background_jobs"], s.run.form.row("background_jobs", raw))
		}
	}
	slices.Sort(out["background_jobs"])
	return out
}

// touched names the rows that the read steps since the last look changed.
func (s *modeServer) touched() (differences []string) {
	for owner, before := range s.printed {
		if s.looked {
			s.printed[owner] = s.read(owner)
			if !reflect.DeepEqual(before, s.printed[owner]) {
				differences = append(differences, modeRowDifferences(s.form(before), s.form(s.printed[owner]), map[string]bool{})...)
			}
		}
	}
	s.looked = false
	return differences
}

// modeValue follows a path of keys and list positions, separated by dots.
func modeValue(doc any, path string) any {
	for part := range strings.SplitSeq(path, ".") {
		switch v := doc.(type) {
		case map[string]any:
			doc = v[part]
		case []any:
			if i, err := strconv.Atoi(part); err == nil && i < len(v) {
				doc = v[i]
			} else {
				return nil
			}
		default:
			return nil
		}
	}
	return doc
}

func (s *modeServer) filled(text string) string {
	return modeReference.ReplaceAllStringFunc(text, func(ref string) string {
		value, ok := s.run.form.values[strings.Trim(ref, "$")]
		if !ok {
			s.t.Fatalf("no step captured %s", ref)
		}
		return value
	})
}

// send returns the status and the answer. A body "@saved <name>" is an answer
// that an earlier step kept, and another one with "@" is an upload of a
// synthetic file, see modeUpload.
func (s *modeServer) send(who, method, path, body string) (int, string) {
	content, payload := "application/json", []byte(s.filled(body))
	if name, ok := strings.CutPrefix(body, "@saved "); ok {
		payload = s.saved[name]
	} else if strings.HasPrefix(body, "@") {
		content, payload = modeUpload(s.t, string(payload[1:]), s.saved)
	}
	req, err := http.NewRequestWithContext(s.t.Context(), method, s.base+s.filled(path), bytes.NewReader(payload))
	if err != nil {
		s.t.Fatal(err)
	}
	if len(payload) > 0 {
		req.Header.Set("Content-Type", content)
	}
	req.Header.Set("Origin", s.base)
	switch who {
	case "guest", "visitor":
	case "link", "revoked":
		req.Header.Set("X-Skadia-Link-Token", s.filled("$"+who+"$"))
	case "key", "adminkey":
		req.Header.Set("X-API-Key", s.filled("$"+who+"$"))
	case "service":
		req.Header.Set("X-ML-Callback-Secret", modeServiceToken)
	default:
		if s.tokens[who] != "" {
			req.Header.Set("Authorization", "Bearer "+s.tokens[who])
		}
	}
	for _, cookie := range s.cookies[who] {
		if strings.HasPrefix(req.URL.Path, cookie.Path) {
			req.AddCookie(cookie)
		}
	}
	res, err := s.from(who).Do(req)
	if err != nil {
		s.t.Fatalf("%s %s: no answer: %v", method, path, err)
	}
	defer res.Body.Close()
	if path != "/api/v1/auth/login" { // the plan signs in with the token
		for _, cookie := range res.Cookies() {
			s.cookies[who] = append(slices.DeleteFunc(s.cookies[who], func(old *http.Cookie) bool { return old.Name == cookie.Name }), cookie)
		}
	}
	if who == "key" && res.StatusCode == http.StatusTooManyRequests {
		// A key has sixty requests and two more with every second.
		time.Sleep(time.Second)
		return s.send(who, method, path, body)
	}
	kind := res.Header.Get("Content-Type")
	if strings.HasPrefix(kind, "text/event-stream") && method == http.MethodGet {
		for lines := bufio.NewScanner(res.Body); lines.Scan(); {
			if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				return res.StatusCode, data
			}
		}
		s.t.Fatalf("%s %s: the stream ended without an event", method, path)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		s.t.Fatalf("%s %s: the answer broke off", method, path)
	}
	if json.Valid(raw) || len(raw) == 0 && res.Header.Get("Location") == "" {
		return res.StatusCode, string(raw)
	}
	return res.StatusCode, kind + " " + res.Header.Get("Location") + "\n" + string(raw)
}

// from returns the client of a sender. Each has an address of its own, because
// the server limits the requests around the sign-in by address.
func (s *modeServer) from(who string) *http.Client {
	if s.clients[who] == nil {
		dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 1, byte(len(s.clients)+1))}}
		s.clients[who] = &http.Client{Timeout: time.Minute, Transport: &http.Transport{DialContext: dialer.DialContext},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		s.t.Cleanup(s.clients[who].CloseIdleConnections)
	}
	return s.clients[who]
}

// modeWaiting names what still waits or runs in the queues of the server. The
// import of an account only lists five kinds of work, which nothing runs, and
// a rows step may leave work to a worker named synthetic.
const modeWaiting = `SELECT coalesce(string_agg(format('%s %s', n, queue), ', '), '') FROM (
          SELECT concat_ws(' ', 'background_jobs', job_type, task_key, status) queue, count(*) n FROM background_jobs WHERE status IN ('pending','queued','running','importing')
          AND NOT (status='queued' AND job_type IN ('best_efforts_recalc','data_import_enrichment','heatmap_rebuild','pmc_recalc','segment_matching'))
          AND 'synthetic' NOT IN (coalesce(locked_by, ''), coalesce(worker_id, '')) GROUP BY 1
UNION ALL SELECT 'task_schedules', count(*) FROM task_schedules WHERE next_trigger='manual' OR rerun_requested
UNION ALL SELECT 'activity_derived_recompute_queue', count(*) FROM activity_derived_recompute_queue
UNION ALL SELECT 'activity_value_transitions', count(*) FROM activity_value_transitions WHERE failed_code IS NULL
UNION ALL SELECT 'activity_sport_changes', count(*) FROM activity_sport_changes c JOIN activities a ON a.id=c.activity_id JOIN users u ON u.id=a.user_id WHERE c.retry_at <= now() AND u.deleted_at IS NULL
UNION ALL SELECT 'counting_changes', count(*) FROM counting_changes
UNION ALL SELECT 'counting_companion_changes', count(*) FROM counting_companion_changes
UNION ALL SELECT 'privacy_track_refreshes', count(*) FROM privacy_track_refreshes
UNION ALL SELECT 'recording_group_members', count(*) FROM recording_group_members m JOIN recording_groups g ON g.id=m.group_id JOIN users u ON u.id=g.user_id WHERE m.sport_sync='new' AND u.deleted_at IS NULL
UNION ALL SELECT 'segment_effort_zone_checks', count(*) FROM segment_effort_zone_checks
UNION ALL SELECT 'segment_recalculation_runs', count(*) FROM segment_recalculation_runs WHERE status IN ('queued','running')
UNION ALL SELECT 'garmin_import_jobs', count(*) FROM garmin_import_jobs WHERE status IN ('pending','running')
UNION ALL SELECT 'strava_import_jobs', count(*) FROM strava_import_jobs WHERE status IN ('pending','running')
UNION ALL SELECT 'email_outbox', count(*) FROM email_outbox WHERE status='running' OR status='pending' AND next_attempt_at <= now() AND expires_at > now()
) q WHERE n > 0`

// idle waits until the server has finished what the steps so far asked of
// it: nothing waits or runs in a queue, and no work goes on that outlived
// its request. Two looks in a row have to agree, because a job that ends may
// start the next one a moment later.
func (s *modeServer) idle() {
	s.t.Helper()
	defer func(began time.Time) { s.run.waited += time.Since(began) }(time.Now())
	if _, err := s.db.Exec(s.t.Context(), modeNoOwnRuns); err != nil {
		s.t.Fatal(err)
	}
	calm, left := 0, ""
	for deadline := time.Now().Add(2 * time.Minute); calm < 2; time.Sleep(25 * time.Millisecond) {
		if time.Now().After(deadline) {
			s.t.Fatalf("the server did not finish its work within two minutes: %s", left)
		}
		if err := s.db.QueryRow(s.t.Context(), modeWaiting).Scan(&left); err != nil {
			s.t.Fatal(err)
		}
		res, err := s.client.Get(s.metrics)
		if err != nil {
			s.t.Fatalf("the metrics of the server are out of reach: %v", err)
		}
		text, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
		_ = res.Body.Close()
		detached, ok := metricValue(string(text), detachedWorkMetric)
		if err != nil || !ok {
			s.t.Fatalf("the metrics of the server lack %s", detachedWorkMetric)
		}
		if left == "" && detached == 0 {
			calm++
		} else {
			calm, left = 0, fmt.Sprintf("%s; %g that outlived their request", left, detached)
		}
	}
}

// everyTable returns the rows of every table of the application: those of
// the public schema and those of the register elsewhere.
func (s *modeServer) everyTable() map[string][]string {
	rows, err := s.db.Query(s.t.Context(), `SELECT format('SELECT %L, to_jsonb(t)::text FROM %s t', c.oid::regclass, c.oid::regclass)
        FROM pg_class c WHERE (c.relnamespace='public'::regnamespace OR c.oid IN (SELECT to_regclass(rel) FROM skadia_rules.class)) AND c.relkind IN ('r','p') AND NOT c.relispartition
        AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid='pg_class'::regclass AND d.objid=c.oid AND d.deptype='e') ORDER BY 1`)
	if err != nil {
		s.t.Fatal(err)
	}
	selects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(selects) < 200 {
		s.t.Fatalf("%d tables: %v", len(selects), err)
	}
	found := map[string][]string{}
	rows, err = s.db.Query(s.t.Context(), strings.Join(selects, " UNION ALL "))
	if err != nil {
		s.t.Fatal(err)
	}
	var table, row string
	if _, err = pgx.ForEachRow(rows, []any{&table, &row}, func() error {
		found[table] = append(found[table], row)
		return nil
	}); err != nil {
		s.t.Fatal(err)
	}
	return found
}

// check lists where the run itself falls short of the plan. off says that
// the server ran without the switch: there every writing step has to change
// rows, and the comparison carries that over to the strict server.
func (r *modeRun) check(plan []modeStep, off bool) []string {
	var problems []string
	if len(r.steps) != len(plan) {
		problems = append(problems, fmt.Sprintf("the server ran %d of %d steps", len(r.steps), len(plan)))
	}
	if !r.stopped {
		problems = append(problems, "the server did not stop cleanly")
	}
	if r.reports != "" {
		problems = append(problems, "database work without a valid identity or refused, or a way out of this machine: "+r.reports)
	}
	if len(r.roles) == 0 || off != slices.Contains(r.roles, "none") || off && len(r.roles) > 1 {
		problems = append(problems, fmt.Sprintf("the server did not run in its mode: tags were written as %q", r.roles))
	}
	for i, got := range r.steps {
		step := plan[i]
		bad := func(format string, a ...any) {
			problems = append(problems, step.at+": "+fmt.Sprintf(format, a...))
		}
		for _, difference := range got.touched {
			bad("a read step between the last other step and this one changed rows: %s", difference)
		}
		switch {
		case step.file != "", step.kind == "mail":
			continue
		case step.method == "":
			if missed := r.missed[step.key]; missed != "" {
				bad("no completed %s for %s, but %s", step.key, step.who, missed)
			} else if step.table != "" && !got.changed {
				bad("the %s changed no row of %s", step.key, step.table)
			}
			continue
		case step.kind == "read" && !got.has:
			bad("the answer does not contain %s: %.300s", step.has, got.answer)
		case step.changes && off && !got.changed:
			bad("the step changed no row of %s; a step without effect is a read step with a reason", step.owner)
		case step.print && step.kind == "read" && got.changed:
			bad("the step changed rows of %s, which only a write step may", step.owner)
		}
		if !got.lacked {
			bad("the answer contains %s: %.300s", step.lacks, got.answer)
		}
		for i, role := range step.roles {
			if answer := got.roles[i]; answer.status != role.status.in(off) || answer.has != role.shown {
				bad("%s gets status %d and the object %t, want %d and %t: %.300s", role.who, answer.status, answer.has, role.status.in(off), role.shown, answer.answer)
			}
		}
		if step.names && got.foreign != step.foreign.in(off) {
			bad("another account gets status %d, want %d: %.300s", got.foreign, step.foreign.in(off), got.foreignAnswer)
		}
		if got.foreignHas != step.shared {
			bad("%s in the answer to another account is %t, want %t: %.300s", step.has, got.foreignHas, step.shared, got.foreignAnswer)
		}
		if got.foreignChanged {
			bad("the request of another sender changed rows of %s", step.owner)
		}
	}
	return problems
}

// differences lists where another server answered or stored something else.
// A difference in rows that stays is named once.
func (r *modeRun) differences(plan []modeStep, other *modeRun) []string {
	var problems []string
	seen := map[string]bool{}
	for i := range min(len(r.steps), len(other.steps)) {
		a, b := r.steps[i], other.steps[i]
		bad := func(format string, args ...any) {
			problems = append(problems, plan[i].at+": "+fmt.Sprintf(format, args...))
		}
		if plan[i].status == plan[i].strict && a.answer != b.answer {
			bad("answer: %s", modeFieldDifferences(a.answer, b.answer))
		}
		// Where the statuses are meant to differ, check compares each of them.
		meant := plan[i].foreign.off != plan[i].foreign.strict && a.foreign != b.foreign
		if !meant && (a.foreign != b.foreign || a.foreignAnswer != b.foreignAnswer) {
			bad("answer to another account %d | %d: %s", a.foreign, b.foreign, modeFieldDifferences(a.foreignAnswer, b.foreignAnswer))
		}
		for k := range min(len(a.roles), len(b.roles)) {
			role := plan[i].roles[k]
			if role.status.off != role.status.strict && a.roles[k].status != b.roles[k].status {
				continue
			}
			if a.roles[k] != b.roles[k] {
				bad("answer to %s %d | %d: %s", role.who, a.roles[k].status, b.roles[k].status, modeFieldDifferences(a.roles[k].answer, b.roles[k].answer))
			}
		}
		for _, difference := range modeRowDifferences(a.rows, b.rows, seen) {
			bad("rows of %s afterwards: %s", plan[i].owner, difference)
		}
	}
	for _, difference := range modeRowDifferences(r.content, other.content, seen) {
		problems = append(problems, "at the end: "+difference)
	}
	return problems
}

// modeRowDifferences names every table whose rows differ, with the fields of
// the first row that only one side has. It leaves out what seen holds and
// adds the rest to it.
func modeRowDifferences(a, b map[string][]string, seen map[string]bool) []string {
	var differences []string
	add := func(table, fields string) {
		if !seen[table+" "+fields] {
			seen[table+" "+fields] = true
			differences = append(differences, fmt.Sprintf("%s has %d | %d rows: %s", table, len(a[table]), len(b[table]), fields))
		}
	}
	for _, table := range slices.Sorted(maps.Keys(a)) {
		if slices.Equal(a[table], b[table]) {
			continue
		}
		only := func(mine, theirs []string) string {
			for _, row := range mine {
				if !slices.Contains(theirs, row) {
					return row
				}
			}
			return ""
		}
		add(table, modeFieldDifferences(only(a[table], b[table]), only(b[table], a[table])))
	}
	for _, table := range slices.Sorted(maps.Keys(b)) {
		if _, ok := a[table]; !ok && len(b[table]) > 0 {
			add(table, "rows only there")
		}
	}
	return differences
}

// modeFieldDifferences names the fields in which two JSON texts differ, each
// with both values, or shows the start of the texts when they are no JSON.
func modeFieldDifferences(a, b string) string {
	var left, right any
	if json.Unmarshal([]byte(a), &left) != nil || json.Unmarshal([]byte(b), &right) != nil {
		return fmt.Sprintf("%.200s | %.200s", a, b)
	}
	var fields []string
	var walk func(path string, x, y any)
	walk = func(path string, x, y any) {
		xm, _ := x.(map[string]any)
		ym, _ := y.(map[string]any)
		xl, _ := x.([]any)
		yl, _ := y.([]any)
		switch {
		case xm != nil && ym != nil:
			for _, key := range slices.Sorted(maps.Keys(xm)) {
				walk(path+"."+key, xm[key], ym[key])
			}
			for _, key := range slices.Sorted(maps.Keys(ym)) {
				if _, ok := xm[key]; !ok {
					walk(path+"."+key, nil, ym[key])
				}
			}
		case xl != nil && len(xl) == len(yl):
			for i := range xl {
				walk(path+"."+strconv.Itoa(i), xl[i], yl[i])
			}
		case !reflect.DeepEqual(x, y):
			one, _ := json.Marshal(x)
			other, _ := json.Marshal(y)
			fields = append(fields, fmt.Sprintf("%s: %.80s | %.80s", strings.TrimPrefix(path, "."), one, other))
		}
	}
	walk("", left, right)
	return strings.Join(fields[:min(len(fields), 8)], "; ")
}

// modeCounted returns how many steps cover each key.
func modeCounted(plan []modeStep) map[string]int {
	counted := map[string]int{}
	for _, step := range plan {
		if step.key != "" {
			counted[step.key]++
		}
	}
	return counted
}

func modeRowCount(tables map[string][]string) (n int) {
	for _, rows := range tables {
		n += len(rows)
	}
	return n
}
