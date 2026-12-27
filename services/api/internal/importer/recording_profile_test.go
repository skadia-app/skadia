package importer

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func profileSession(at time.Time, age int, values model.UserProfileImport) *model.ActivityData {
	return &model.ActivityData{RecordingProfile: &model.RecordingProfile{RecordedAt: at, AgeYears: age, UserProfileImport: values}}
}

func TestRecordingProfileDates(t *testing.T) {
	now := time.Date(2026, 9, 3, 10, 30, 0, 0, time.UTC)
	cut := now.AddDate(-1, 0, 0)
	stable := model.UserProfileImport{Gender: "F", HeightCm: 173}
	all := model.UserProfileImport{Gender: "F", HeightCm: 173, WeightKg: 68.5, RestingHR: 50, MaxHR: 189, LTHR: 160, FTP: 239, RunningFTP: 301}
	for name, tc := range map[string]struct {
		at        time.Time
		age, year int
		recent    bool
	}{
		"exactly twelve months": {cut, 28, 1997, true},
		"too old":               {cut.Add(-time.Nanosecond), 28, 1997, false},
		"now":                   {now, 5, 2021, true},
		"future":                {now.Add(time.Nanosecond), 28, 0, false},
		"absent":                {time.Time{}, 28, 0, false},
		"unset clock":           {time.Date(1999, 12, 31, 23, 59, 59, 0, time.UTC), 28, 0, false},
		"first valid year":      {time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), 110, 1890, false},
		"too young":             {now, 4, 0, true},
		"too old for age":       {now, 111, 0, true},
	} {
		t.Run(name, func(t *testing.T) {
			p := recordingProfiles{now: now}
			p.add(profileSession(tc.at, tc.age, all))
			want := stable
			if tc.recent {
				want = all
			}
			if tc.year > 0 {
				want.BirthDate = time.Date(tc.year, 1, 1, 0, 0, 0, 0, time.UTC)
			}
			if got := p.fields(); got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

func TestRecordingProfileOrder(t *testing.T) {
	now := time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)
	older := profileSession(now.AddDate(0, -6, 0), 25, model.UserProfileImport{HeightCm: 174, WeightKg: 65, MaxHR: 199, RestingHR: 52, FTP: 245})
	newer := profileSession(now.AddDate(0, -1, 0), 26, model.UserProfileImport{Gender: "M", WeightKg: 68, MaxHR: 182, RunningFTP: 300})
	unknown := profileSession(now.Add(time.Hour), 30, model.UserProfileImport{HeightCm: 161, Gender: "F", LTHR: 172})
	want := model.UserProfileImport{HeightCm: 174, Gender: "M", BirthDate: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), WeightKg: 68, MaxHR: 182, RestingHR: 52, FTP: 245, RunningFTP: 300}
	for _, order := range [][]*model.ActivityData{{older, newer, unknown}, {unknown, newer, older}} {
		p := recordingProfiles{now: now}
		for _, data := range order {
			p.add(data)
		}
		if got := p.fields(); got != want {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	}
	p := recordingProfiles{now: now}
	var wg sync.WaitGroup
	for range 15 {
		for _, data := range []*model.ActivityData{older, newer, unknown} {
			wg.Go(func() { p.add(data) })
		}
	}
	wg.Wait()
	if got := p.fields(); got != want {
		t.Fatalf("parallel: got %+v, want %+v", got, want)
	}
}

func TestRecordingProfileMultisport(t *testing.T) {
	now := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	p := recordingProfiles{now: now}
	p.add(profileSession(now.Add(-49*time.Hour), 32, model.UserProfileImport{FTP: 240}),
		profileSession(now.Add(-47*time.Hour), 32, model.UserProfileImport{LTHR: 165}))
	want := model.UserProfileImport{BirthDate: time.Date(1993, 1, 1, 0, 0, 0, 0, time.UTC), FTP: 240, LTHR: 165}
	if got := p.fields(); got != want {
		t.Fatalf("one file: got %+v, want %+v", got, want)
	}
}

func TestRecordingProfileFirstLink(t *testing.T) {
	e := finishEnv(t, "local", 0)
	run := func(body string, store OriginalStore) error {
		data := retryLeg(ivStart)
		data.RecordingProfile = profileSession(ivStart, 0, model.UserProfileImport{HeightCm: 178}).RecordingProfile
		_, err := e.svc.FinishActivity(e.ctx, e.user, data, []byte(body), "fit", "ride.fit", ImportMetadata{
			GarminActivityID: 518, ConflictStrategy: StrategyReplaceAll, SaveOriginal: store})
		return err
	}
	check := func(want int) {
		t.Helper()
		var height int
		if err := e.db.Pool.QueryRow(e.ctx, "SELECT COALESCE(height_cm,0) FROM users WHERE id=$1", e.user).Scan(&height); err != nil || height != want {
			t.Fatalf("height %d, want %d, error %v", height, want, err)
		}
	}
	if err := run("A", func(context.Context, string, string) (shadowfs.FileRecord, error) {
		return shadowfs.FileRecord{}, io.ErrUnexpectedEOF
	}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	check(0)
	if err := run("A", func(ctx context.Context, id, previous string) (shadowfs.FileRecord, error) {
		if err := run("A", e.original("A")); err != nil {
			t.Fatal(err)
		}
		check(178)
		e.exec("UPDATE users SET height_cm=NULL WHERE id=$1", e.user)
		return e.original("A")(ctx, id, previous)
	}); err != nil {
		t.Fatal(err)
	}
	check(0)
	stop := e.failCompletion()
	if err := run("B", e.original("B")); err == nil {
		t.Fatal("replacement completed")
	}
	stop()
	if err := run("B", e.original("B")); err != nil {
		t.Fatal(err)
	}
	check(0)
}

func TestRecordingProfileDivided(t *testing.T) {
	e := newIVEnv(t)
	meta := stravaDivides
	meta.StoreOriginal = e.storesFiles()
	for _, want := range []int{171, 0} {
		parts := e.dividedParts()
		for i := range parts {
			parts[i].Recording.RecordingProfile = profileSession(ivStart, 0, model.UserProfileImport{HeightCm: 171 + i}).RecordingProfile
		}
		for _, part := range e.divide(parts, meta).Parts {
			if part.Err != nil {
				t.Fatal(part.Err)
			}
		}
		var height int
		if err := e.db.Pool.QueryRow(e.ctx, "SELECT COALESCE(height_cm,0) FROM users WHERE id=$1", e.user).Scan(&height); err != nil || height != want {
			t.Fatalf("height %d, want %d, error %v", height, want, err)
		}
		e.exec("UPDATE users SET height_cm=NULL WHERE id=$1", e.user)
	}
}

// Several retries can store the file of an unfinished recording. Only the one
// whose file is linked contributes to the profile.
func TestRecordingProfileConcurrentDivided(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	ids, err := e.svc.insertParts(e.ctx, e.user, e.dividedParts())
	if err != nil || len(ids) == 0 {
		t.Fatalf("parts %v, error %v", ids, err)
	}
	ctx, cancel := context.WithTimeout(e.ctx, time.Minute)
	defer cancel()
	store := e.storesFiles()
	const runs = 4
	var wg, stored sync.WaitGroup
	stored.Add(runs)
	files, heights, errs := make([]string, runs), make([]int, runs), make([]error, runs)
	for i := range runs {
		parts := e.dividedParts()
		parts[0].Recording.RecordingProfile = profileSession(ivStart, 0, model.UserProfileImport{HeightCm: 171 + i}).RecordingProfile
		meta := stravaDivides
		var once sync.Once
		reached := func() { once.Do(stored.Done) }
		meta.StoreOriginal = func(ctx context.Context) (id string, err error) {
			id, err = store(ctx)
			files[i] = id
			reached()
			stored.Wait() // no run links its file before all have stored theirs
			return id, err
		}
		runCtx, _ := CollectRecordingProfiles(ctx, e.db, e.user, false)
		wg.Go(func() {
			defer reached()
			result, err := e.svc.ProcessDividedRecording(runCtx, e.user, parts, "fit", "hike.fit", meta)
			if errs[i] = err; err == nil {
				for _, part := range result.Parts {
					errs[i] = errors.Join(errs[i], part.Err)
				}
			}
			heights[i] = runCtx.Value(profileBatchKey{}).(*recordingProfiles).fields().HeightCm
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	var linked string
	if err := e.db.Pool.QueryRow(e.ctx, "SELECT COALESCE(file_id::text,'') FROM activities WHERE id=$1", e.activityIDs()[0]).Scan(&linked); err != nil || linked == "" {
		t.Fatalf("linked file %q, error %v", linked, err)
	}
	for i, file := range files {
		if file == "" {
			t.Errorf("run %d stored no file", i+1)
		}
		if contributed := heights[i] != 0; contributed != (file == linked) {
			t.Errorf("run %d: contributed %v, file linked %v", i+1, contributed, file == linked)
		}
	}
	for _, id := range e.activityIDs() {
		if a, err := e.db.GetActivity(e.ctx, id); err != nil || a.ImportPendingHash != nil {
			t.Errorf("activity %s is unfinished: %v", id, err)
		}
	}
}

func TestRecordingProfileBatchIsolation(t *testing.T) {
	e := newIVEnv(t)
	other := newIVEnv(t)
	ctx, save := CollectRecordingProfiles(e.ctx, e.db, e.user, false)
	second, saveSecond := CollectRecordingProfiles(e.ctx, e.db, other.user, false)
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			at := time.Date(2010+i, 1, 1, 0, 0, 0, 0, time.UTC)
			e.svc.recordProfile(ctx, e.user, profileSession(at, 28, model.UserProfileImport{HeightCm: 170 + i}))
			e.svc.recordProfile(second, other.user, profileSession(at, 28, model.UserProfileImport{HeightCm: 150 + i}))
		})
	}
	wg.Wait()
	e.svc.recordProfile(ctx, other.user, profileSession(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), 27, model.UserProfileImport{HeightCm: 190}))
	save()
	saveSecond()
	for id, want := range map[string]int{e.user: 179, other.user: 159} {
		p, err := e.db.GetUserProfile(e.ctx, id)
		if err != nil || p.HeightCm == nil || *p.HeightCm != want {
			t.Fatalf("profile %+v, want height %d, error %v", p, want, err)
		}
	}
}

func TestRecordingProfileLeapDay(t *testing.T) {
	now := time.Date(2024, 2, 29, 12, 30, 0, 0, time.UTC)
	cut := time.Date(2023, 2, 28, 12, 30, 0, 0, time.UTC)
	for at, want := range map[time.Time]int{cut: 250, cut.Add(-time.Nanosecond): 0} {
		p := recordingProfiles{now: now}
		p.add(profileSession(at, 0, model.UserProfileImport{FTP: 250}))
		if got := p.fields().FTP; got != want {
			t.Errorf("%v: FTP %d, want %d", at, got, want)
		}
	}
}
