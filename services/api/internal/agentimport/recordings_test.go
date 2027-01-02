package agentimport

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func (e *env) details() database.ImportDetails {
	return database.ImportDetails{Title: "To the island", Description: "With the ferry", Sport: "hiking", TagIDs: []string{e.tag}}
}

// described reads what the user sees of an activity.
func (e *env) described(id string) (s string) {
	e.t.Helper()
	e.read(`SELECT concat_ws(' | ', sport_type, title, description, (SELECT string_agg(t.name, ',') FROM activity_tags l JOIN tags t ON t.id = l.tag_id WHERE l.activity_id = a.id AND NOT t.is_system),
		CASE WHEN import_pending_hash IS NOT NULL THEN 'pending' END) FROM activities a WHERE id = $1`, &s, id)
	return s
}

// checked reads the totals of an activity and its legs and what the value check
// decided about them.
func (e *env) checked(id string) (s string) {
	e.t.Helper()
	e.read(`SELECT COALESCE(string_agg(concat_ws(' ', a.sport_type, d.metric, d.verdict, d.source, d.origin, d.file_value, d.applied_value, a.distance_m, a.elevation_gain_m, a.moving_time_s), E'\n' ORDER BY a.parent_id NULLS FIRST, a.started_at, d.metric), '')
		FROM activities a JOIN activity_value_decisions d ON d.activity_id = a.id WHERE a.id = $1 OR a.parent_id = $1`, &s, id)
	return s
}

func TestRecordingWithDetails(t *testing.T) {
	e := newEnv(t)
	file := ride(morning, "logbook")
	got := e.imported("1", file, e.details(), database.ImportCreated)
	if s := e.described(got.TargetID); s != "hiking | To the island | With the ferry | Ferry" {
		t.Errorf("activity = %s", s)
	}
	var recorded string
	e.read(`SELECT COALESCE(parsed_sport_type, '') FROM activities WHERE id = $1`, &recorded, got.TargetID)
	if recorded != "cycling" {
		t.Errorf("sport of the file = %q", recorded)
	}
	// A second pass, also by another program, changes nothing.
	e.newAccess()
	e.exec(`UPDATE activities SET title = 'My title', title_is_manual = true WHERE id = $1`, got.TargetID)
	for _, again := range [][]byte{file, ride(morning, "another export")} {
		if a := e.offer("1", again, e.details()); a.State != database.ImportCreated || a.TargetID != got.TargetID {
			t.Errorf("offered again: %+v", a)
		}
	}
	if result := e.run(); result != (RunResult{}) || e.activities() != 1 {
		t.Errorf("second pass: %+v, %d activities", result, e.activities())
	}
	if s := e.described(got.TargetID); s != "hiking | My title | With the ferry | Ferry" {
		t.Errorf("activity after the second pass = %s", s)
	}
	var history string
	e.read(`SELECT string_agg(concat_ws(' ', source_platform, status, filename, activity_id = $2), ',') FROM import_log WHERE user_id = $1`, &history, e.user, got.TargetID)
	if history != "agent completed  t" {
		t.Errorf("history = %q", history)
	}

	plain := e.imported("2", ride(morning.AddDate(0, 0, 1), "logbook"), database.ImportDetails{}, database.ImportCreated)
	if s := e.described(plain.TargetID); s != "cycling | Name in the file" {
		t.Errorf("activity without details = %s", s)
	}
}

func TestMultisportRecording(t *testing.T) {
	e := newEnv(t)
	got := e.imported("1", fitFile(t, morning, 1, typedef.SportCycling, typedef.SportRunning), e.details(), database.ImportCreated)
	if s := e.described(got.TargetID); s != "multisport | To the island | With the ferry | Ferry" {
		t.Errorf("recording = %s", s)
	}
	var legs string
	e.read(`SELECT string_agg(sport_type, ',' ORDER BY started_at) FROM activities WHERE parent_id = $1`, &legs, got.TargetID)
	if legs != "cycling,running" || len(got.Notes) != 1 || got.Notes[0] != NoteSportsOfFile {
		t.Errorf("legs = %s, notes = %v", legs, got.Notes)
	}
}

func TestTagGoneBeforeImport(t *testing.T) {
	e := newEnv(t)
	e.offer("1", ride(morning, "logbook"), e.details())
	if err := e.db.DeleteTag(e.ctx, e.tag, e.user); err != nil {
		t.Fatal(err)
	}
	e.run()
	got := e.status("1")
	if got.State != database.ImportCreated || len(got.Notes) != 1 || got.Notes[0] != NoteTagsGone {
		t.Errorf("entry = %+v", got)
	}
}

// The same ride is already there from elsewhere.
func TestRecordingExists(t *testing.T) {
	e := newEnv(t)
	gps, indoor := ride(morning, "watch"), fitFile(t, morning.AddDate(0, 0, 1), 1, typedef.SportCycling)
	brick := fitFile(t, morning.AddDate(0, 0, 2), 1, typedef.SportCycling, typedef.SportRunning)
	there := map[string]string{}
	for name, content := range map[string][]byte{"gps": gps, "indoor": indoor, "brick": brick} {
		there[name] = e.imported("watch "+name, content, database.ImportDetails{}, database.ImportCreated).TargetID
	}
	e.exec(`INSERT INTO activities (user_id, sport_type, source, started_at, ended_at) VALUES ($1, 'cycling', 'manual', $2, $3)`,
		e.user, morning.AddDate(0, 0, 3), morning.AddDate(0, 0, 3).Add(8*time.Minute))
	// An import of another source that is not complete.
	pending := ride(morning.AddDate(0, 0, 4), "watch")
	e.offer("watch pending", pending, database.ImportDetails{})
	e.exec(`UPDATE activities SET import_pending_hash = file_hash WHERE id = $1`, e.imported("watch pending", pending, database.ImportDetails{}, database.ImportCreated).TargetID)
	stored := func() (s string) {
		e.read(`SELECT jsonb_agg(to_jsonb(a) - 'updated_at' ORDER BY id)::text FROM activities a WHERE user_id = $1`, &s, e.user)
		return s
	}
	before := stored()
	for _, c := range []struct {
		name    string
		content []byte
		want    database.ImportState
		target  string
	}{
		{"same file", gps, database.ImportExists, there["gps"]},
		{"another file with GPS", ride(morning, "logbook"), database.ImportExists, there["gps"]},
		{"another file without GPS", fitFile(t, morning.AddDate(0, 0, 1), 2, typedef.SportCycling), database.ImportSimilar, there["indoor"]},
		{"same multisport file", brick, database.ImportExists, there["brick"]},
		{"another multisport file", fitFile(t, morning.AddDate(0, 0, 2), 2, typedef.SportCycling, typedef.SportRunning), database.ImportSimilar, there["brick"]},
		{"only one of the sports", fitFile(t, morning.AddDate(0, 0, 2), 3, typedef.SportCycling), database.ImportSimilar, there["brick"]},
		{"entered by hand", ride(morning.AddDate(0, 0, 3), "logbook"), database.ImportSimilar, ""},
		{"same file while it is imported", pending, database.ImportExists, ""},
	} {
		got := e.imported(c.name, c.content, e.details(), c.want)
		if c.target != "" && got.TargetID+got.SimilarID != c.target {
			t.Errorf("%s: %+v, want %s", c.name, got, c.target)
		}
	}
	if after := stored(); after != before {
		t.Errorf("activities changed from\n%s\nto\n%s", before, after)
	}
	// On request something similar is no obstacle, but the same recording is.
	wanted := database.ImportDetails{EvenIfSimilar: true}
	e.imported("another file without GPS", fitFile(t, morning.AddDate(0, 0, 1), 2, typedef.SportCycling), wanted, database.ImportCreated)
	e.imported("same file again", gps, wanted, database.ImportExists)
}

// A deleted activity does not come back, also not from a file that was written
// anew.
func TestRecordingStaysDeleted(t *testing.T) {
	for name, file := range map[string]func(version uint32) []byte{
		"GPS":        func(v uint32) []byte { return ride(morning, fmt.Sprint(v)) },
		"indoor":     func(v uint32) []byte { return fitFile(t, morning, v, typedef.SportCycling) },
		"multisport": func(v uint32) []byte { return fitFile(t, morning, v, typedef.SportCycling, typedef.SportRunning) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			created := e.imported("1", file(1), e.details(), database.ImportCreated)
			if err := e.db.DeleteActivity(e.ctx, e.user, created.TargetID); err != nil {
				t.Fatal(err)
			}
			kept := e.activities() // the parts of a multisport recording become independent
			e.newAccess()
			wanted := database.ImportDetails{EvenIfSimilar: true}
			e.imported("1", file(1), wanted, database.ImportDeleted)
			e.imported("1", file(2), wanted, database.ImportDeleted)
			e.imported("under another ID", file(1), wanted, database.ImportDeleted)
			e.imported("under a third ID", file(2), wanted, database.ImportDeleted)
			if n := e.activities(); n != kept {
				t.Errorf("%d activities, want %d", n, kept)
			}
		})
	}
	t.Run("only the similar one", func(t *testing.T) {
		e := newEnv(t)
		e.exec(`INSERT INTO activities (user_id, sport_type, source, started_at, ended_at) VALUES ($1, 'cycling', 'manual', $2, $3)`, e.user, morning, morning.Add(8*time.Minute))
		similar := e.imported("1", ride(morning, "logbook"), e.details(), database.ImportSimilar)
		if err := e.db.DeleteActivity(e.ctx, e.user, similar.SimilarID); err != nil {
			t.Fatal(err)
		}
		e.imported("1", ride(morning, "logbook"), e.details(), database.ImportCreated)
	})
}

func TestUnusableFiles(t *testing.T) {
	e := newEnv(t)
	settings := mesgdef.NewFileId(nil)
	settings.Type, settings.TimeCreated = typedef.FileWorkout, morning
	var long strings.Builder
	long.WriteString("<trk><trkseg>")
	for i := range MaxRecordingPoints + 1 {
		fmt.Fprintf(&long, `<trkpt lat="1" lon="2"><time>%s</time></trkpt>`, morning.Add(time.Duration(i)*time.Second).Format(time.RFC3339))
	}
	long.WriteString("</trkseg></trk>")
	const lap = `<Activity Sport="Biking"><Id>2026-05-01T08:00:00Z</Id><Lap StartTime="2026-05-01T08:00:00Z"><TotalTimeSeconds>60</TotalTimeSeconds></Lap></Activity>`
	for _, c := range []struct {
		want    string
		content []byte
	}{
		{FailureUnreadable, gpxFile("logbook", "<trk><trkseg>")},
		{FailureNoActivity, encodeFIT(t, []proto.Message{settings.ToMesg(nil)})},
		{FailureSeveral, gpxFile("logbook", rideTrack(morning, true)+rideTrack(morning.AddDate(0, 0, 1), true))},
		{FailureSeveral, []byte(`<TrainingCenterDatabase><Activities>` + strings.Repeat(lap, 2) + `</Activities></TrainingCenterDatabase>`)},
		{FailureNoTime, gpxFile("logbook", rideTrack(morning, false))},
		{FailureTooLarge, gpxFile("logbook", long.String())},
	} {
		e.offer(c.want+fmt.Sprint(len(c.content)), c.content, database.ImportDetails{})
	}
	e.offer("good", ride(morning, "logbook"), database.ImportDetails{})
	if result := e.run(); result.Tried != 7 || result.Broken {
		t.Errorf("run = %+v", result)
	}
	var failures string
	e.read(`SELECT string_agg(external_id || ' ' || end_detail, ',') FROM agent_import_origins WHERE user_id = $1 AND end_reason = 'failed' AND attempts = 1 AND external_id LIKE end_detail || '%'`, &failures, e.user)
	if n := strings.Count(failures, " "); n != 6 {
		t.Errorf("%d files failed for the right reason: %s", n, failures)
	}
	if got := e.status("good"); got.State != database.ImportCreated || e.activities() != 1 {
		t.Errorf("good file: %+v, %d activities", got, e.activities())
	}
	// The header of a FIT file is enough to recognize it.
	large := append([]byte("\x0e\x20\x00\x00\x00\x00\x00\x00.FIT"), make([]byte, MaxUnpackedFIT)...)
	if _, err := StoreFile(e.ctx, e.db, e.user, e.access, func(string, int) database.ImportRight { return nil }, large); !errors.Is(err, importdiag.ErrFileTooLarge) {
		t.Errorf("large FIT file: %v", err)
	}
	for _, content := range [][]byte{nil, []byte("text"), {0x1f, 0x8b, 1, 2}, []byte("<!-- <gpx> --><kml/>")} {
		if _, err := StoreFile(e.ctx, e.db, e.user, e.access, func(string, int) database.ImportRight { return nil }, content); !errors.Is(err, importutil.ErrUnsupportedFormat) {
			t.Errorf("%q was stored: %v", content, err)
		}
	}
}

func TestStorageLimit(t *testing.T) {
	e := newEnv(t)
	dir := t.TempDir()
	file := ride(morning, "logbook")
	store := func(limit int) {
		e.files = shadowfs.NewUnifiedShadowFS(e.db.Pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, int64(limit), "", "", "")
	}
	store(len(file) - 1)
	if got := e.imported("1", file, e.details(), database.ImportFailed); got.Detail != FailureStorageLimit || e.activities() != 0 {
		t.Errorf("without room: %+v, %d activities", got, e.activities())
	}
	var named int
	e.read(`SELECT count(*) FROM import_log WHERE user_id = $1 AND status = 'error' AND (metadata->>'started_at')::timestamptz = $2`, &named, e.user, morning)
	if named != 1 {
		t.Error("the failed import does not say when the recording began")
	}
	store(len(file))
	got := e.imported("1", file, e.details(), database.ImportCreated)
	var originals int
	e.read(`SELECT count(*) FROM activities a JOIN user_files f ON f.id = a.file_id WHERE a.id = $1`, &originals, got.TargetID)
	if originals != 1 {
		t.Error("the original was not stored")
	}
}

// endsAfter lets no statement through any more after some, as if the process had
// ended then.
type endsAfter struct{ left atomic.Int64 }

func (p *endsAfter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	if p.left.Add(-1) >= 0 {
		return ctx
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	return stopped
}

func (p *endsAfter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Wherever the process ends, the next one leaves exactly one activity with
// everything that belongs to it.
func TestRunAfterProcessEnded(t *testing.T) {
	e := newEnv(t)
	files := map[string]func(day int) []byte{
		"multisport | To the island | With the ferry | Ferry": func(day int) []byte {
			return fitFile(t, morning.AddDate(0, 0, day), 1, typedef.SportCycling, typedef.SportRunning)
		},
		"hiking | To the island | With the ferry | Ferry": func(day int) []byte { return ride(morning.AddDate(1, 0, day), "logbook") },
	}
	const everything = 1 << 30
	for want, file := range files {
		process := &endsAfter{}
		recordings := e.recordings(e.process(process))
		until := func(statements int64) {
			process.left.Store(statements)
			_, _ = recordings.Run(e.ctx, e.user, time.Now().Add(time.Hour), nil)
			recordings.DB.Pool.Reset()
		}
		e.offer(want+" complete", file(0), e.details())
		until(everything)
		all := everything - process.left.Load()
		checked := e.checked(e.status(want + " complete").TargetID)
		if checked == "" {
			t.Errorf("%s: the values were not checked", want)
		}
		before := e.activities()
		step := max(1, all/40)
		n := 0
		for at := int64(0); at < all; at += step {
			n++
			name := uuid.NewString()
			e.offer(name, file(n), e.details())
			until(at)
			// The server can notice a little later that the sessions of the process
			// have ended. Until then their locks hold, and the next run waits.
			for give := time.Now().Add(time.Minute); e.run().Waits && time.Now().Before(give); {
				time.Sleep(20 * time.Millisecond)
			}
			got := e.status(name)
			if got.State != database.ImportCreated {
				t.Errorf("ended after %d of %d statements: %+v", at, all, got)
				continue
			}
			if s := e.described(got.TargetID); s != want {
				t.Errorf("ended after %d of %d statements: %s, want %s", at, all, s, want)
			}
			if s := e.checked(got.TargetID); s != checked {
				t.Errorf("ended after %d of %d statements: checked values\n%s\nwant\n%s", at, all, s, checked)
			}
			var unsettled int
			e.read(`SELECT count(*) FROM activities WHERE (id = $1 OR parent_id = $1) AND (import_pending_hash IS NOT NULL OR 'processing' = ANY(rule_unavailable_sources))`, &unsettled, got.TargetID)
			if unsettled != 0 {
				t.Errorf("ended after %d of %d statements: %d parts are not complete", at, all, unsettled)
			}
		}
		per := 1
		if strings.HasPrefix(want, "multisport") {
			per = 3
		}
		if made := e.activities() - before; made != n*per {
			t.Errorf("%d activities for %d recordings", made, n)
		}
	}
}

// In the last attempt of a multisport recording the process ended after its first
// leg was stored, but before the gear of that leg was settled.
func TestGearOfLegAfterLastAttempt(t *testing.T) {
	e := newEnv(t)
	file := fitFile(t, morning, 1, typedef.SportCycling, typedef.SportRunning)
	target := e.imported("1", file, e.details(), database.ImportCreated).TargetID
	id := e.upload(file)
	e.exec(`UPDATE activities SET import_pending_hash = file_hash WHERE id = $1`, target)
	e.exec(`UPDATE activities SET rule_unavailable_sources = '{processing}' WHERE id = (SELECT min(id::text)::uuid FROM activities WHERE parent_id = $1)`, target)
	e.exec(`UPDATE agent_import_origins SET end_reason = NULL, attempts = $2, attempt_id = gen_random_uuid(), file_id = $3, details = '{}' WHERE user_id = $1`,
		e.user, database.MaxImportAttempts-1, id)
	e.run()
	var unsettled int
	e.read(`SELECT count(*) FROM activities WHERE parent_id = $1 AND 'processing' = ANY(rule_unavailable_sources)`, &unsettled, target)
	if got := e.status("1"); got.State != database.ImportIncomplete || unsettled != 0 {
		t.Errorf("%+v, %d legs with unsettled gear", got, unsettled)
	}
}

// An attempt that was given up and goes on changes nothing, neither before nor
// after another one has finished its work.
func TestAbandonedAttemptImportsNothing(t *testing.T) {
	for _, broken := range []bool{false, true} {
		e := newEnv(t)
		first := ride(morning, "logbook")
		if broken {
			first = gpxFile("logbook", "<trk><trkseg>")
		}
		e.offer("1", first, e.details())
		var origin string
		e.read(`SELECT id::text FROM agent_import_origins WHERE user_id = $1`, &origin, e.user)
		run, err := e.db.BeginImportRun(e.ctx, e.user)
		if err != nil || run == nil {
			t.Fatal(run, err)
		}
		step, err := run.Decide(e.ctx, origin, nil, true)
		run.End()
		if err != nil || step.Attempt == nil {
			t.Fatal(step, err)
		}
		old := *step.Attempt
		e.run()
		if broken {
			e.offer("1", ride(morning, "logbook"), e.details())
			e.run()
		}
		state := func() (s string) {
			e.read(`SELECT concat_ws(' ', (SELECT string_agg(row(o.*)::text, ',') FROM agent_import_origins o WHERE user_id = $1),
				(SELECT string_agg(row(a.id, a.title, a.updated_at, a.import_pending_hash)::text, ',' ORDER BY a.id) FROM activities a WHERE user_id = $1),
				(SELECT string_agg(row(l.status, l.activity_id)::text, ',' ORDER BY l.id) FROM import_log l WHERE user_id = $1))`, &s, e.user)
			return s
		}
		before := state()
		if _, err := e.recordings(e.db).attempt(e.ctx, e.user, &old); !errors.Is(err, database.ErrImportAttemptOver) {
			t.Errorf("old attempt: %v", err)
		}
		if after := state(); after != before || e.activities() != 1 {
			t.Errorf("the old attempt changed %s to %s", before, after)
		}
	}
}

// A stop between entries or through a shutdown costs no attempt, one by the user
// does.
func TestRunStops(t *testing.T) {
	e := newEnv(t)
	attempts := func() (n int) {
		e.read(`SELECT attempts FROM agent_import_origins WHERE user_id = $1`, &n, e.user)
		return n
	}
	e.offer("1", ride(morning, "logbook"), e.details())
	if result, err := e.recordings(e.db).Run(e.ctx, e.user, time.Now(), nil); err != nil || result.Tried != 0 || attempts() != 0 {
		t.Errorf("without time: %+v, %v, %d attempts", result, err, attempts())
	}
	for _, c := range []struct {
		cause error
		want  int
	}{{tasks.ErrCauseShutdown, 0}, {tasks.ErrCauseCancelled, 1}} {
		ctx, stop := context.WithCancelCause(e.ctx)
		// The right is asked when the attempt begins and when the activity is there.
		asked := 0
		recordings := e.recordings(e.db)
		recordings.Right = func(*database.ExternalAccess) bool {
			if asked++; asked == 2 {
				stop(c.cause)
			}
			return true
		}
		if _, err := recordings.Run(ctx, e.user, time.Now().Add(time.Hour), nil); !errors.Is(err, context.Canceled) || attempts() != c.want {
			t.Errorf("%v: %v, %d attempts, want %d", c.cause, err, attempts(), c.want)
		}
		stop(nil)
	}
	e.run()
	if got := e.status("1"); got.State != database.ImportCreated || e.activities() != 1 {
		t.Errorf("entry = %+v, %d activities", got, e.activities())
	}
}

// While another import or run works for the account, a run does nothing.
func TestRunWaits(t *testing.T) {
	e := newEnv(t)
	e.offer("1", ride(morning, "logbook"), e.details())
	other, err := e.db.BeginImportRun(e.ctx, e.user)
	if err != nil {
		t.Fatal(err)
	}
	if result := e.run(); !result.Waits || result.Tried != 0 {
		t.Errorf("next to another run: %+v", result)
	}
	other.End()
	e.exec(`INSERT INTO background_jobs (user_id, job_type, status, started_at) VALUES ($1, 'data_import', 'running', now())`, e.user)
	if result := e.run(); !result.Waits || result.Tried != 0 {
		t.Errorf("next to another import: %+v", result)
	}
	e.exec(`DELETE FROM background_jobs WHERE user_id = $1`, e.user)
	if result := e.run(); result.Waits || result.Tried != 1 {
		t.Errorf("afterwards: %+v", result)
	}
}

// The right is checked when an attempt begins and when the activity is stored.
func TestRunWithoutRight(t *testing.T) {
	for granted := range 2 {
		e := newEnv(t)
		e.offer("1", ride(morning, "logbook"), e.details())
		asked := 0
		recordings := e.recordings(e.db)
		recordings.Right = func(*database.ExternalAccess) bool { asked++; return asked <= granted }
		if _, err := recordings.Run(e.ctx, e.user, time.Now().Add(time.Hour), nil); err != nil {
			t.Fatal(err)
		}
		if got := e.status("1"); got.State != database.ImportCancelled || e.activities() != 0 {
			t.Errorf("granted %d times: %+v, %d activities", granted, got, e.activities())
		}
	}
}

func TestLateRecordingCompletion(t *testing.T) {
	e := newEnv(t)
	target := e.imported("1", ride(morning, "synthetic"), e.details(), database.ImportCreated).TargetID
	e.exec(`UPDATE agent_import_origins SET end_reason='incomplete', attempts=$2 WHERE user_id=$1`, e.user, database.MaxImportAttempts)
	e.exec(`DELETE FROM agent_files WHERE user_id=$1`, e.user)
	e.exec(`UPDATE activities SET rule_unavailable_sources='{processing}' WHERE id=$1`, target)
	if got := e.status("1"); got.State != database.ImportFinishing {
		t.Errorf("before settling: %s", got.State)
	}
	visited := false
	err := e.db.ForEachAgentImportAccount(e.t.Context(), func(_ context.Context, id string) error {
		if id == e.user {
			visited = true
		}
		return nil
	})
	if err != nil || !visited {
		t.Fatalf("timer visits account: %t, %v", visited, err)
	}
	if got := e.run(); got.Tried != 0 {
		t.Fatal("tried an exhausted entry")
	}
	var settled bool
	e.read(`SELECT NOT ('processing'=ANY(rule_unavailable_sources)) FROM activities WHERE id=$1`, &settled, target)
	if !settled || e.status("1").State != database.ImportCreated {
		t.Fatal("late completion not settled")
	}
}

func TestRecordingSlot(t *testing.T) {
	slot := new(RecordingSlot)
	if !slot.acquire() {
		t.Fatal("first run refused")
	}
	slot.retain() // The reader is still running when the first account leaves.
	slot.release()
	service := Recordings{Slot: slot}
	_, err := service.Run(t.Context(), "second", time.Now(), nil)
	if skip, ok := errors.AsType[*tasks.SkippedError](err); !ok || skip.Final || skip.RetryAfter <= 0 {
		t.Fatalf("second account lost its pending run: %v", err)
	}
	slot.release()
	if !slot.acquire() {
		t.Fatal("slot not returned when the reader finished")
	}
	slot.release()
}

func TestRecordingSlotRetriesOtherAccount(t *testing.T) {
	a, b := newEnv(t), newEnv(t)
	a.offer("first", ride(morning, "logbook"), database.ImportDetails{})
	b.offer("second", ride(morning, "logbook"), database.ImportDetails{})
	first, second := a.recordings(a.db), b.recordings(b.db)
	first.Slot = new(RecordingSlot)
	second.Slot = first.Slot
	until := time.Now().Add(time.Minute)
	var pending bool
	_, err := first.Run(a.ctx, a.user, until, func(done, all int) {
		_, err := second.Run(b.ctx, b.user, until, nil)
		skip, ok := errors.AsType[*tasks.SkippedError](err)
		pending = ok && !skip.Final && skip.RetryAfter > 0
	})
	if err != nil || !pending || b.status("second").State != database.ImportWaiting {
		t.Fatalf("second run not pending: %v, %v", pending, err)
	}
	if result, err := second.Run(b.ctx, b.user, until, nil); err != nil || result.Tried != 1 || b.status("second").State != database.ImportCreated {
		t.Fatalf("second run: %+v, %v", result, err)
	}
}
