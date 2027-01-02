package importer

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// slowWalk is a recording whose moving time depends on the sport: walking
// slowly is moving on a hike, but not on a ride.
func slowWalk(hash string, start time.Time) *model.ActivityData {
	data := &model.ActivityData{
		FileFormat: "gpx", FileHash: hash, SportType: "cycling", StartedAt: start, EndedAt: start.Add(ivDurationS * time.Second),
		ElapsedTimeS: ivDurationS, HasGPS: true, Title: "Title of the source", Description: "Text of the source",
	}
	for i := range 361 {
		lat, lng := ivLat0+3*float64(i)/geo.MetersPerDegreeLat, ivLng0
		data.Streams = append(data.Streams, model.StreamPoint{Time: start.Add(time.Duration(i*10) * time.Second), Lat: &lat, Lng: &lng})
		data.TrackPoints = append(data.TrackPoints, model.TrackPoint{Lat: lat, Lng: lng})
	}
	return data
}

// service returns a service with connections of its own, as in another process.
func (e *ivEnv) service(observers ...pgx.QueryTracer) *Service {
	pool, accounts := strict.Open(e.t, observers...)
	svc := NewService(&database.DB{Pool: pool, Accounts: accounts}, nil, nil)
	svc.Stage1Deps = e.svc.Stage1Deps
	e.t.Cleanup(svc.Close)
	return svc
}

// inTx creates activities in a transaction that fails with refuse at its end.
func (e *ivEnv) inTx(svc *Service, refuse error) func(context.Context, func(context.Context, pgx.Tx) (string, error)) error {
	return func(ctx context.Context, insert func(context.Context, pgx.Tx) (string, error)) error {
		return svc.DB.WithUserTx(ctx, e.user, func(tx pgx.Tx) error {
			if _, err := insert(ctx, tx); err != nil {
				return err
			}
			return refuse
		})
	}
}

func (e *ivEnv) activities() (count int) {
	e.t.Helper()
	if err := e.db.Pool.QueryRow(e.ctx, `SELECT count(*) FROM activities WHERE user_id = $1`, e.user).Scan(&count); err != nil {
		e.t.Fatal(err)
	}
	return count
}

// What a source says about an activity is stored together with it. An import
// that broke off afterwards completes the activity without saying it again, and
// has the same result as one that did not break off.
func TestCreateInCallersTransaction(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	ctx := dbaccount.As(t.Context(), e.user)
	hiking := func(data *model.ActivityData) ImportMetadata {
		meta := ImportMetadata{ConflictStrategy: StrategySkip, PreserveExistingSport: true, SkipDeleted: true, KeepExisting: true,
			PlatformSport: &PlatformSport{Source: "agent", Reported: SportSnapshot{Sport: "hiking"}, Corrects: true}}
		meta.PlatformSport.Apply(data)
		return meta
	}
	state := func(id string) (s string) {
		t.Helper()
		if err := e.db.Pool.QueryRow(ctx, `SELECT row(sport_type, sport_type_is_manual, parsed_sport_type, moving_time_s, title, title_is_manual, description, import_pending_hash, sport_conflict_pending,
			(SELECT count(*) FROM import_queue WHERE user_id = $1 AND metadata->>'activity_id' = a.id::text))::text FROM activities a WHERE id = $2`, e.user, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	refused := errors.New("refused")
	data := slowWalk("refused", ivStart)
	meta := hiking(data)
	meta.Create = e.inTx(e.service(), refused)
	if _, err := e.service().ProcessActivity(ctx, e.user, data, nil, meta); !errors.Is(err, refused) || e.activities() != 0 {
		t.Fatalf("refused: %v, %d activities", err, e.activities())
	}

	// Started alike, so they are one recording for a source that compares GPS.
	svc := e.service()
	whole := slowWalk("whole", ivStart)
	meta = hiking(whole)
	meta.Create = e.inTx(svc, nil)
	res, err := svc.FinishActivity(ctx, e.user, whole, nil, "gpx", "walk.gpx", meta)
	if err != nil || res.Status != "created" {
		t.Fatalf("whole: %+v, %v", res, err)
	}
	want := state(res.ActivityID)

	resumeAfter := func(hash string, start time.Time, between func(id string)) string {
		t.Helper()
		data := slowWalk(hash, start)
		meta := hiking(data)
		meta.Create = e.inTx(svc, nil)
		id, created, err := svc.findOrInsertActivity(ctx, e.user, data, nil, &meta)
		if err != nil || !created {
			t.Fatal(created, err)
		}
		between(id)
		// The file alone says something else about the sport and the texts.
		data = slowWalk(hash, start)
		data.Title, data.Description = "Title in the file", "Text in the file"
		res, err := svc.FinishActivity(ctx, e.user, data, nil, "gpx", "walk.gpx", ImportMetadata{
			ConflictStrategy: StrategySkip, PreserveExistingSport: true, SkipDeleted: true, TargetID: id,
		})
		if err != nil || res.ActivityID != id || !res.Completed {
			t.Fatalf("resume: %+v, %v", res, err)
		}
		return state(id)
	}
	if got := resumeAfter("resumed", ivStart.AddDate(0, 0, 1), func(string) {}); got != want {
		t.Errorf("resumed: %s, want %s", got, want)
	}
	// What the user changed in between stays.
	got := resumeAfter("changed", ivStart.AddDate(0, 0, 2), func(id string) {
		e.exec(`UPDATE activities SET title = 'Own title', title_is_manual = true, description = NULL, sport_type = 'cycling', sport_type_is_manual = true, sport_conflict_pending = false WHERE id = $1`, id)
		e.exec(`DELETE FROM import_queue WHERE user_id = $1 AND metadata->>'activity_id' = $2`, e.user, id)
	})
	if got == want {
		t.Fatal("the change of the user is not visible in the comparison")
	}
	var title, description, sport string
	if err := e.db.Pool.QueryRow(ctx, `SELECT title, COALESCE(description, ''), sport_type FROM activities WHERE user_id = $1 AND file_hash = 'changed'`, e.user).Scan(&title, &description, &sport); err != nil {
		t.Fatal(err)
	}
	if title != "Own title" || description != "" || sport != "cycling" {
		t.Errorf("after the user changed it: %q, %q, %s", title, description, sport)
	}
	var cleared string
	resumeAfter("cleared", ivStart.AddDate(0, 0, 4), func(id string) {
		if _, err := e.db.UpdateActivity(ctx, id, e.user, &model.ActivityUpdate{ClearTitle: new(true)}); err != nil {
			t.Fatal(err)
		}
	})
	if err := e.db.Pool.QueryRow(ctx, `SELECT COALESCE(title, '') FROM activities WHERE user_id = $1 AND file_hash = 'cleared'`, e.user).Scan(&cleared); err != nil || cleared != "" {
		t.Errorf("the title that the user removed: %q, %v", cleared, err)
	}

	// A target that does not wait for this file is left alone, and nothing is
	// created in its place.
	before := e.activities()
	for name, target := range map[string]string{"complete": res.ActivityID, "gone": "00000000-0000-4000-8000-000000000001"} {
		_, err := svc.FinishActivity(ctx, e.user, slowWalk("whole", ivStart), nil, "gpx", "walk.gpx", ImportMetadata{ConflictStrategy: StrategySkip, TargetID: target})
		if !errors.Is(err, database.ErrRecordingChanged) || e.activities() != before {
			t.Errorf("%s target: %v, %d activities instead of %d", name, err, e.activities(), before)
		}
	}
	if state(res.ActivityID) != want {
		t.Error("the complete activity has changed")
	}
}

// An import that creates in the transaction of its caller leaves every activity
// alone that already stands for the recording, also an unfinished one.
func TestCreateLeavesExistingAlone(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	ctx := dbaccount.As(t.Context(), e.user)
	svc := e.service()
	meta := ImportMetadata{ConflictStrategy: StrategySkip, SkipDeleted: true, CompareTimes: true, KeepExisting: true, Create: e.inTx(svc, nil)}

	single := slowWalk("single", ivStart)
	id, _, err := svc.findOrInsertActivity(ctx, e.user, single, nil, &ImportMetadata{})
	if err != nil {
		t.Fatal(err)
	}
	legs := func(start time.Time) []*model.ActivityData {
		return []*model.ActivityData{retryLeg(start), retryLeg(start.Add(time.Minute))}
	}
	finished, err := svc.FinishActivity(ctx, e.user, slowWalk("finished", ivStart.AddDate(0, 0, 1)), nil, "gpx", "walk.gpx", ImportMetadata{})
	if err != nil {
		t.Fatal(err)
	}
	later := ivStart.AddDate(0, 0, 3)
	parent, err := svc.ProcessMultisport(ctx, e.user, legs(later), nil, "multi", "fit", "brick.fit", ImportMetadata{})
	if err != nil {
		t.Fatal(err)
	}
	rows := func() (s string) {
		t.Helper()
		if err := e.db.Pool.QueryRow(ctx, `SELECT string_agg(row(a.id, a.updated_at, a.import_pending_hash)::text, ',' ORDER BY a.id) FROM activities a WHERE user_id = $1`, e.user).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := rows()
	exists := func(what, want string, err error) {
		t.Helper()
		if found, ok := errors.AsType[*RecordingExistsError](err); !ok || found.ActivityID != want {
			t.Errorf("%s: %v, want activity %s", what, err, want)
		}
		if got := rows(); got != before {
			t.Errorf("%s: %s, want %s", what, got, before)
		}
	}
	_, err = svc.FinishActivity(ctx, e.user, slowWalk("single", ivStart), nil, "gpx", "walk.gpx", meta)
	exists("same file", id, err)
	_, err = svc.FinishActivity(ctx, e.user, slowWalk("another file", ivStart.AddDate(0, 0, 1)), nil, "gpx", "walk.gpx", meta)
	exists("same route and start", finished.ActivityID, err)
	_, err = svc.ProcessMultisport(ctx, e.user, legs(later), nil, "multi", "fit", "brick.fit", meta)
	exists("same multisport file", parent.ParentID, err)

	// Another source inserts the file after the search for it.
	race := meta
	another := slowWalk("race", ivStart.AddDate(0, 0, 5))
	race.Create = func(ctx context.Context, insert func(context.Context, pgx.Tx) (string, error)) error {
		if id, _, err = svc.findOrInsertActivity(ctx, e.user, slowWalk("race", ivStart.AddDate(0, 0, 5)), nil, &ImportMetadata{}); err != nil {
			t.Fatal(err)
		}
		before = rows()
		return e.inTx(svc, nil)(ctx, insert)
	}
	_, err = svc.FinishActivity(ctx, e.user, another, nil, "gpx", "walk.gpx", race)
	exists("file inserted meanwhile", id, err)
	race.Create = func(ctx context.Context, insert func(context.Context, pgx.Tx) (string, error)) error {
		if id, _, err = svc.findOrInsertActivity(ctx, e.user, slowWalk("multi race", ivStart.AddDate(0, 0, 7)), nil, &ImportMetadata{}); err != nil {
			t.Fatal(err)
		}
		before = rows()
		return e.inTx(svc, nil)(ctx, insert)
	}
	_, err = svc.ProcessMultisport(ctx, e.user, legs(ivStart.AddDate(0, 0, 7)), nil, "multi race", "fit", "brick.fit", race)
	exists("multisport file inserted meanwhile", id, err)
}

// A deleted recording is recognized by its times in a file with another content.
// For a multisport recording that also holds if it was deleted unfinished.
func TestCreateSkipsDeletedByTime(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	ctx := dbaccount.As(t.Context(), e.user)
	svc := e.service()
	meta := ImportMetadata{ConflictStrategy: StrategySkip, SkipDeleted: true, CompareTimes: true, Create: e.inTx(svc, nil)}
	legs := func() []*model.ActivityData {
		return []*model.ActivityData{retryLeg(ivStart), retryLeg(ivStart.Add(time.Hour))}
	}
	single := func(hash string) (string, error) {
		data := slowWalk(hash, ivStart)
		data.EndedAt = time.Time{} // the duration tells it
		res, err := svc.FinishActivity(ctx, e.user, data, nil, "gpx", "walk.gpx", meta)
		if err != nil {
			return "", err
		}
		return res.ActivityID, nil
	}
	multisport := func(hash string) (string, error) {
		res, err := svc.ProcessMultisport(ctx, e.user, legs(), nil, hash, "fit", "brick.fit", meta)
		if err != nil {
			return "", err
		}
		return res.ParentID, nil
	}
	unfinished := func(hash string) (string, error) {
		if hash != "first" {
			return multisport(hash)
		}
		restore := e.failTrackAt(ivStart)
		defer restore()
		if _, err := multisport(hash); err == nil {
			t.Fatal("the import did not break off")
		}
		var id string
		var ended *time.Time
		err := e.db.Pool.QueryRow(ctx, `SELECT id::text, ended_at FROM activities WHERE user_id = $1 AND sport_type = 'multisport'`, e.user).Scan(&id, &ended)
		if _, end := RecordingPeriod(legs()); ended == nil || !ended.Equal(end) {
			t.Errorf("the unfinished recording ends at %v, want %v", ended, end)
		}
		return id, err
	}
	for name, run := range map[string]func(hash string) (string, error){"single": single, "multisport": multisport, "unfinished multisport": unfinished} {
		e.exec(`DELETE FROM activities WHERE user_id = $1`, e.user)
		e.exec(`DELETE FROM deleted_recordings WHERE user_id = $1`, e.user)
		id, err := run("first")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := svc.DB.DeleteActivity(ctx, e.user, id); err != nil {
			t.Fatal(err)
		}
		if _, err := run("second"); !errors.Is(err, ErrDeletedRecording) {
			t.Errorf("%s: %v, want a deleted recording", name, err)
		}
	}
}
