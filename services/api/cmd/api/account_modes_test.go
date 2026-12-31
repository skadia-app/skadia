package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

const (
	modeChildEnv = "SKADIA_TEST_ACCOUNT_MODE_CHILD"
	// modePassword is the password of the first administrator; the plan
	// signs in with it.
	modePassword = "Synthetic-Passw0rd-1234!"
)

// TestAccountModes runs the plan against three servers, each a child process
// with task workers on a database of its own: two with the account switch
// off and one in the strict mode. Every answer, the rows of the account
// after every step that writes and the content of every table at the end
// have to be the same. The two servers without the switch show that the
// masks hide exactly what differs between two runs of the same program.
func TestAccountModes(t *testing.T) {
	if mode := os.Getenv(modeChildEnv); mode != "" {
		serveAccountChild(t, map[string]dbaccount.Mode{"off": dbaccount.Off, "strict": dbaccount.Strict}[mode])
		return
	}
	testdb.RequireSafeDSN(t)
	routes := readModeRoutes(t)
	plan, problems := parseModePlan(readModeFile(t, modePlanPath), routes)
	rest, more := parseModeRest(readModeFile(t, modeOpenPath))
	masks, last := parseModeMasks(readModeFile(t, modeMaskPath))
	if problems = slices.Concat(problems, more, last); len(problems) > 0 {
		t.Fatal(strings.Join(problems, "\n"))
	}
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
	off, again, strict := runs[0], runs[1], runs[2]
	known := modeKnownKeys(routes)
	report := func(what string, problems []string) {
		t.Helper()
		if len(problems) > 0 {
			t.Errorf("%s:\n%s", what, strings.Join(problems, "\n"))
		}
	}
	report("the plan does not cover the server", modeCoverage(plan, rest, known))
	for _, task := range off.tasks {
		if known["task "+task] == "" {
			t.Errorf("modeKnownKeys lacks the scheduled task %s", task)
		}
	}
	for _, run := range runs {
		report("server "+run.label, run.check(plan, run != strict))
	}
	report("two servers without the switch differ: correct the masks or the plan", off.differences(plan, again))
	report("the strict server differs from the one without the switch", off.differences(plan, strict))
	if t.Failed() {
		return
	}
	t.Logf("%d steps that cover %d routes, job kinds and tasks; %d rows in %d tables; servers ready after %s, plan run in %s, of that %s waiting for the server to finish and %s reading rows",
		len(plan), len(modeCounted(plan)), modeRowCount(off.raw), len(off.raw), off.ready.Round(time.Second), off.took.Round(time.Second),
		off.waited.Round(time.Second), off.read.Round(time.Second))

	// The checks themselves: each of these faults has to be noticed.
	t.Run("a removed step is missed", func(t *testing.T) {
		counted := modeCounted(plan)
		for i, step := range plan {
			if step.key != "" && counted[step.key] == 1 {
				if len(modeCoverage(slices.Delete(slices.Clone(plan), i, i+1), rest, known)) == 0 {
					t.Errorf("nothing misses the step of line %d", step.line)
				}
				return
			}
		}
		t.Error("no step covers its key alone")
	})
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
	done    map[string]bool     // job and task steps whose run completed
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
	changed               bool
	rows                  map[string][]string
}

type modeServer struct {
	t             *testing.T
	run           *modeRun
	base, metrics string
	db            *pgxpool.Pool
	tables        []testdb.AccountTable
	tokens        map[string]string
	client        *http.Client
	// The rows of one account as last read, as long as no request went out
	// since: the next step starts from them.
	printed map[string][]string
	printOf string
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
	dsn, root, metrics := testdb.EmptyDSN(t), t.TempDir(), accountRestartAddress(t)
	env := append(accountRestartEnvironment(t, root, dsn), "BADROUTER_PROFILE_DIR="+profiles, modeChildEnv+"="+mode,
		"BOOTSTRAP_ADMIN_USER=test_first", "BOOTSTRAP_ADMIN_EMAIL=first@example.invalid", "BOOTSTRAP_ADMIN_PASSWORD="+modePassword,
		"SKADIA_TASK_WORKER=all", "LIBRARY_SYNC_ENABLED=true", metricsAddrEnv+"="+metrics)
	lifetime := time.Hour
	if deadline, ok := t.Deadline(); ok {
		lifetime = time.Until(deadline) - 30*time.Second
	}
	process, base := startAPIChild(t, lifetime, exe, root, accountRestartAddress(t), env, "-test.run=^TestAccountModes$")
	db, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	run := &modeRun{label: label, done: map[string]bool{}, ready: time.Since(began),
		form: &modeForm{masks: masks, begun: began, values: map[string]string{}, names: map[string]string{}}}
	s := &modeServer{t: t, run: run, base: base, metrics: "http://" + metrics + "/metrics", db: db, tokens: map[string]string{},
		client: &http.Client{Timeout: time.Minute},
		tables: slices.Concat(testdb.AccountTables(t, db, ""), testdb.SharedTables(t, db))}
	if len(s.tables) < 150 {
		t.Fatalf("only %d tables in the register", len(s.tables))
	}
	if _, err := db.Exec(t.Context(), modeWitness); err != nil {
		t.Fatal(err)
	}
	for _, step := range plan {
		run.steps = append(run.steps, s.step(step))
	}
	s.idle()
	for _, step := range plan {
		if kind, name, _ := strings.Cut(step.key, " "); kind != "route" && step.key != "" {
			column := map[string]string{"job": "job_type", "task": "task_key"}[kind]
			account, trigger := run.form.values[step.who], ""
			if step.who == "system" {
				account = tasks.SystemUserID
			}
			if step.byHand() {
				trigger = tasks.TriggerManual // the others start when they like
			}
			var done bool
			if err := db.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM background_jobs WHERE user_id=$1 AND `+column+`=$2
                AND status='completed' AND coalesce(error,'')='' AND $3 IN ('', triggered_by))`, account, name, trigger).Scan(&done); err != nil {
				t.Fatal(err)
			}
			run.done[step.key] = done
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
	run.raw = modeWithoutOwnRuns(t, s.everyTable())
	run.content = run.form.rows(run.raw)
	return run
}

// modeWitness notes the role of every statement that writes tags. It shows
// in which mode a server really runs: only with the switch does a request
// take a role. The setting keeps its value inside the definer function.
const modeWitness = `CREATE SCHEMA mode_witness;
    CREATE TABLE mode_witness.seen (role text NOT NULL);
    CREATE FUNCTION mode_witness.note() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS
        $$BEGIN INSERT INTO mode_witness.seen VALUES (current_setting('role')); RETURN NULL; END$$;
    CREATE TRIGGER mode_witness AFTER INSERT OR UPDATE OR DELETE ON public.tags FOR EACH STATEMENT EXECUTE FUNCTION mode_witness.note()`

// modeWithoutOwnRuns takes out of the rows of a stopped server what its
// scheduler did unasked for the installation. A maintenance task that runs
// at start begins at a random moment of the first two minutes, and one with
// a time of day when the clock says so: whether such a run fell into the
// plan is chance. Left out are the job rows of these runs that completed
// without an error and, in the built-in schedules, the fields that a run
// changes. A run that failed and the runs of an account stay and show.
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
		tables[table] = kept
	}
	change("background_jobs", func(row map[string]json.RawMessage) bool {
		own := text(row["user_id"]) == tasks.SystemUserID && slices.Contains([]string{tasks.TriggerStart, tasks.TriggerSchedule}, text(row["triggered_by"]))
		return !own || text(row["status"]) != "completed" || text(row["error"]) != ""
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
		s.before = s.rows(step)
		key := strings.TrimPrefix(step.key, "task ")
		var schedule string
		if err := s.db.QueryRow(s.t.Context(), `SELECT id::text FROM task_schedules WHERE builtin_key=$1`, key).Scan(&schedule); err != nil {
			s.t.Fatalf("%s:%d: the built-in schedule of %s: %v", modePlanPath, step.line, key, err)
		}
		if status, _ := s.send("admin", http.MethodPost, "/api/v1/admin/task-schedules/"+schedule+"/run-now", ""); status != http.StatusAccepted {
			s.t.Fatalf("%s:%d: status %d for starting %s by hand", modePlanPath, step.line, status, key)
		}
	}
	if step.method == "" {
		r.changed = step.table != "" && !slices.Equal(s.before[step.table], s.rows(step)[step.table])
		return r
	}
	values := s.run.form.values
	var before map[string][]string
	if step.names || step.print {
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
		r.foreignHas = r.foreign/100 == 2 && step.has != "" && strings.Contains(raw, s.filled(step.has))
		r.foreignAnswer = s.run.form.answer(raw)
		after := s.rows(step)
		r.foreignChanged, before = !reflect.DeepEqual(before, after), after
	}
	status, raw := s.send(step.who, step.method, step.path, step.body)
	if status != step.status {
		// The steps after it build on this one.
		s.t.Fatalf("%s:%d: %s %s: status %d, want %d: %.300s", modePlanPath, step.line, step.method, step.path, status, step.status, s.run.form.answer(raw))
	}
	var doc any
	if json.Unmarshal([]byte(raw), &doc) == nil {
		if token, _ := modeValue(doc, "token").(string); token != "" {
			s.tokens[step.who] = token
		}
		for _, capture := range step.capture {
			if value, _ := modeValue(doc, capture[1]).(string); value != "" {
				values[capture[0]] = value
			} else {
				s.t.Fatalf("%s:%d: the answer has no %s", modePlanPath, step.line, capture[1])
			}
		}
	}
	r.has = step.has != "" && strings.Contains(raw, s.filled(step.has))
	r.answer = s.run.form.answer(raw)
	if step.print {
		s.before, r.rows = before, s.rows(step)
		r.changed = !reflect.DeepEqual(before, r.rows)
	}
	return r
}

// rows returns the rows of the owner of the step in their form, once the
// server is idle.
func (s *modeServer) rows(step modeStep) map[string][]string {
	s.t.Helper()
	account := s.run.form.values[step.owner]
	if account == "" {
		s.t.Fatalf("%s:%d: no step before it captured the id of %s", modePlanPath, step.line, step.owner)
	}
	if s.printed == nil || s.printOf != step.owner {
		s.idle()
		defer func(began time.Time) { s.run.read += time.Since(began) }(time.Now())
		s.printed, s.printOf = s.run.form.rows(testdb.AccountRows(s.t, s.db, s.tables, account)), step.owner
	}
	return s.printed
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

func (s *modeServer) send(who, method, path, body string) (int, string) {
	s.printed = nil
	content, payload := "application/json", []byte(s.filled(body))
	if body == "@gpx" {
		var form bytes.Buffer
		writer := multipart.NewWriter(&form)
		part, _ := writer.CreateFormFile("file", "synthetic-ride.gpx")
		_, _ = part.Write(modeTrack())
		_ = writer.Close()
		content, payload = writer.FormDataContentType(), form.Bytes()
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
	case "guest":
	case "link":
		req.Header.Set("X-Skadia-Link-Token", s.filled("$link$"))
	default:
		if s.tokens[who] != "" {
			req.Header.Set("Authorization", "Bearer "+s.tokens[who])
		}
	}
	res, err := s.client.Do(req)
	if err != nil {
		s.t.Fatalf("%s %s: no answer within a minute", method, path)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		s.t.Fatalf("%s %s: the answer broke off", method, path)
	}
	return res.StatusCode, string(raw)
}

// modeTrack is a synthetic recording of twenty minutes on a straight line.
func modeTrack() []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><gpx version="1.1" creator="synthetic" xmlns="http://www.topografix.com/GPX/1/1"><trk><name>Synthetic ride</name><type>cycling</type><trkseg>`)
	start := time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC)
	for i := range 240 {
		fmt.Fprintf(&b, `<trkpt lat="%.6f" lon="%.6f"><ele>%d</ele><time>%s</time></trkpt>`,
			1+float64(i)*0.0002, 1+float64(i)*0.0001, 500+i%40, start.Add(time.Duration(i)*5*time.Second).Format(time.RFC3339))
	}
	b.WriteString(`</trkseg></trk></gpx>`)
	return []byte(b.String())
}

// modeWaiting names what still waits or runs in the queues of the server.
const modeWaiting = `SELECT coalesce(string_agg(format('%s %s', n, queue), ', '), '') FROM (
          SELECT 'background_jobs' queue, count(*) n FROM background_jobs WHERE status IN ('pending','queued','running','importing')
UNION ALL SELECT 'task_schedules', count(*) FROM task_schedules WHERE next_trigger='manual' OR rerun_requested
UNION ALL SELECT 'activity_derived_recompute_queue', count(*) FROM activity_derived_recompute_queue
UNION ALL SELECT 'activity_value_transitions', count(*) FROM activity_value_transitions WHERE failed_code IS NULL
UNION ALL SELECT 'privacy_track_refreshes', count(*) FROM privacy_track_refreshes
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
			s.t.Fatal("the metrics of the server are out of reach")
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
		problems = append(problems, "database work without a valid identity or refused: "+r.reports)
	}
	if len(r.roles) == 0 || off != slices.Contains(r.roles, "none") || off && len(r.roles) > 1 {
		problems = append(problems, fmt.Sprintf("the server did not run in its mode: tags were written as %q", r.roles))
	}
	for i, got := range r.steps {
		step := plan[i]
		bad := func(format string, a ...any) {
			problems = append(problems, fmt.Sprintf("%s:%d: %s", modePlanPath, step.line, fmt.Sprintf(format, a...)))
		}
		switch {
		case step.method == "":
			if !r.done[step.key] {
				bad("no completed %s for %s", step.key, step.who)
			} else if step.table != "" && !got.changed {
				bad("the %s changed no row of %s", step.key, step.table)
			}
			continue
		case step.kind == "read" && !got.has:
			bad("the answer does not contain %s: %.300s", step.has, got.answer)
		case step.changes && off && !got.changed:
			bad("the step changed no row of %s; a step without effect is a read step with a reason", step.owner)
		case step.print && !step.changes && got.changed:
			bad("the step changed rows of %s, which only a write step may", step.owner)
		}
		if step.names && got.foreign != step.foreign {
			bad("another account gets status %d, want %d: %.300s", got.foreign, step.foreign, got.foreignAnswer)
		}
		if got.foreignHas {
			bad("the answer to another account contains %s: %.300s", step.has, got.foreignAnswer)
		}
		if got.foreignChanged {
			bad("the request of another account changed rows of %s", step.owner)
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
			problems = append(problems, fmt.Sprintf("%s:%d: %s", modePlanPath, plan[i].line, fmt.Sprintf(format, args...)))
		}
		if a.answer != b.answer {
			bad("answer: %s", modeFieldDifferences(a.answer, b.answer))
		}
		if a.foreign != b.foreign || a.foreignAnswer != b.foreignAnswer {
			bad("answer to another account %d | %d: %s", a.foreign, b.foreign, modeFieldDifferences(a.foreignAnswer, b.foreignAnswer))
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
