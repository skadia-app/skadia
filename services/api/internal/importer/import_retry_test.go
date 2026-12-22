package importer

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func retryLeg(start time.Time) *model.ActivityData {
	data := postProcessFileInfoData(start)
	data.FileFormat = "fit"
	data.HasGPS = true
	for i := range data.Streams {
		p := metresToLatLng(float64(i)*5, 0)
		data.Streams[i].Lat, data.Streams[i].Lng = &p.Lat, &p.Lng
		data.TrackPoints = append(data.TrackPoints, model.TrackPoint{Lat: p.Lat, Lng: p.Lng})
	}
	return data
}

// Reject one user's track after its streams have been written in the
// transaction. Restrict the trigger to the selected synthetic leg.
func (e *ivEnv) failTrackAt(start time.Time) func() {
	e.t.Helper()
	fn := "fail_track_" + e.user[:8]
	e.exec(`CREATE FUNCTION ` + fn + `() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		IF EXISTS (SELECT 1 FROM activities WHERE id = NEW.activity_id AND user_id = '` + e.user + `'::uuid
			AND started_at = '` + start.Format(time.RFC3339) + `'::timestamptz)
		THEN RAISE EXCEPTION 'injected track failure'; END IF;
		RETURN NEW;
	END $$;
	CREATE TRIGGER ` + fn + ` BEFORE INSERT ON activity_tracks FOR EACH ROW EXECUTE FUNCTION ` + fn + `()`)
	remove := sync.OnceFunc(func() {
		e.exec(`DROP TRIGGER ` + fn + ` ON activity_tracks; DROP FUNCTION ` + fn + `()`)
	})
	e.t.Cleanup(remove)
	return remove
}

func (e *ivEnv) checkTrack(id string, wantPoints int) {
	e.t.Helper()
	var count int
	err := e.db.Pool.QueryRow(e.ctx, `SELECT point_count FROM activity_tracks WHERE activity_id = $1`, id).Scan(&count)
	if err != nil || count != wantPoints {
		e.t.Fatalf("track has %d points, want %d: %v", count, wantPoints, err)
	}
}

func TestImportRetryTrackFailure(t *testing.T) {
	for _, strategy := range []ConflictStrategy{StrategySkip, StrategyEnrichMissing, StrategyReplaceAll} {
		t.Run(string(strategy), func(t *testing.T) {
			e := newIVEnv(t)
			e.setSwitch(false)
			makeData := func() *model.ActivityData {
				d := retryLeg(ivStart)
				d.FileHash = "incoming"
				return d
			}
			var original string
			var before int64
			if strategy != StrategySkip {
				stored := makeData()
				stored.FileHash = "initial"
				stored.TrackPoints = stored.TrackPoints[:5]
				for i := range stored.Streams {
					stored.Streams[i].HeartRate = nil
				}
				original, _ = e.importNew(stored, StrategySkip)
				before = e.iwdStreamsRev(original)
			}
			process := func(strategy ConflictStrategy) (*ActivityResult, *model.ActivityData) {
				d := makeData()
				got, err := e.svc.ProcessActivity(e.ctx, e.user, d, nil, ImportMetadata{ConflictStrategy: strategy})
				if err != nil {
					t.Fatal(err)
				}
				return got, d
			}
			finish := func(result *ActivityResult, d *model.ActivityData) error {
				return e.svc.PostProcess(e.ctx, e.user, result.ActivityID, d, "", "fit", "activity.fit")
			}
			got, data := process(strategy)
			if !got.ShouldPostProcess() || (original != "" && got.ActivityID != original) {
				t.Fatalf("first attempt = %+v", got)
			}
			remove := e.failTrackAt(ivStart)
			if err := finish(got, data); err == nil || !strings.Contains(err.Error(), "injected track failure") {
				t.Fatalf("track failure not propagated: %v", err)
			}
			remove()
			if original != "" {
				e.checkTrack(original, 5)
				if e.iwdStreamsRev(original) != before {
					t.Fatal("failed track write committed new streams")
				}
			}
			// Two replicas classify the same pending import before either
			// finishes. The later one must observe the completed marker.
			retry, d1 := process(StrategySkip)
			stale, d2 := process(StrategySkip)
			if retry.ActivityID != got.ActivityID || !retry.ShouldPostProcess() || !stale.ShouldPostProcess() {
				t.Fatalf("retry was skipped: %+v, %+v", retry, stale)
			}
			if err := finish(retry, d1); err != nil {
				t.Fatal(err)
			}
			e.checkTrack(got.ActivityID, len(data.TrackPoints))
			rev := e.iwdStreamsRev(got.ActivityID)
			e.exec(`UPDATE activities SET sport_type = 'running', sport_type_is_manual = true WHERE id = $1`, got.ActivityID)
			if err := finish(stale, d2); err != nil || e.iwdStreamsRev(got.ActivityID) != rev {
				t.Fatalf("stale worker replayed completed import: %v", err)
			}
			again, _ := process(StrategySkip)
			if again.Status != "skipped" || again.ShouldPostProcess() {
				t.Fatalf("completed recording replayed: %+v", again)
			}
			activity, err := e.db.GetActivity(e.ctx, got.ActivityID)
			if err != nil || activity.SportType != "running" || activity.ImportPendingHash != nil {
				t.Fatalf("lost user edits or import still pending: %v", err)
			}
		})
	}
}

func TestMultisportRetryPendingAndMissingLegs(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(map[bool]string{false: "insert", true: "replace"}[replace], func(t *testing.T) {
			e := newIVEnv(t)
			e.setSwitch(false)
			bike, err := e.db.CreateGear(e.ctx, e.user, &model.GearCreate{Name: "Test bike", Type: "bike"})
			if err != nil {
				t.Fatal(err)
			}
			run := func(hash string, strategy ConflictStrategy) (*MultisportResult, error) {
				legs := []*model.ActivityData{retryLeg(ivStart), retryLeg(ivStart.Add(time.Minute)), retryLeg(ivStart.Add(2 * time.Minute))}
				legs[1].SportType = "running"
				for _, leg := range legs {
					leg.Visibility, leg.Source = "public", "Komoot"
				}
				tourID := int64(76543)
				if replace && hash == "incoming" && strategy == StrategySkip {
					tourID = 0 // The retry came from a file upload.
				}
				return e.svc.ProcessMultisport(e.ctx, e.user, legs, nil, hash, "", "fit", "sample.fit", ImportMetadata{
					ConflictStrategy: strategy, KomootTourID: tourID, RecordingTitle: "Morning ride", ImportGearIDs: []string{bike.ID},
				})
			}
			strategy := StrategySkip
			if replace {
				if _, err := run("old", StrategySkip); err != nil {
					t.Fatal(err)
				}
				strategy = StrategyReplaceAll
			}
			remove := e.failTrackAt(ivStart.Add(time.Minute))
			if _, err := run("incoming", strategy); err == nil || !strings.Contains(err.Error(), "injected track failure") {
				t.Fatalf("track failure not propagated: %v", err)
			}
			remove()
			id, err := e.db.GetActivityIDByKomootTourID(e.ctx, e.user, 76543)
			if err != nil || id == "" {
				t.Fatal(err)
			}
			before, err := e.db.GetChildActivities(e.ctx, id)
			if err != nil || len(before) < 2 || before[0].ImportPendingHash != nil || before[1].ImportPendingHash == nil {
				t.Fatalf("unexpected pending legs: %d / %v", len(before), err)
			}
			rev := e.iwdStreamsRev(before[0].ID)
			if _, err := run("unrelated", StrategySkip); err == nil {
				t.Fatal("unrelated export acknowledged pending recording")
			}
			got, err := run("incoming", StrategySkip)
			if err != nil || got.ParentID != id || len(got.Children) != 3 || got.Status == "skipped" {
				t.Fatalf("retry = %+v, %v", got, err)
			}
			if got.Children[1].ActivityID != before[1].ID || rev != e.iwdStreamsRev(before[0].ID) {
				t.Fatal("pending leg duplicated or completed leg replayed")
			}
			parent, err := e.db.GetActivity(e.ctx, id)
			if err != nil || parent.ImportPendingHash != nil || *parent.FileHash != "incoming" || parent.Title == nil || *parent.Title != "Morning ride" || parent.Visibility != "public" || parent.Source == nil || *parent.Source != "Komoot" {
				t.Fatalf("parent metadata lost or import still pending: %v", err)
			}
			if parent.GearID == nil || *parent.GearID != bike.ID {
				t.Fatalf("gear of the completed recording = %v, want %s", parent.GearID, bike.ID)
			}
			for _, child := range got.Children {
				e.checkTrack(child.ActivityID, 10)
				a, err := e.db.GetActivity(e.ctx, child.ActivityID)
				if err != nil || a.ImportPendingHash != nil || a.Visibility != "public" || a.Source == nil || *a.Source != "Komoot" {
					t.Fatalf("child metadata lost or import still pending: %v", err)
				}
			}
			if again, err := run("incoming", StrategySkip); err != nil || again.Status != "skipped" {
				t.Fatalf("completed recording replayed: %+v, %v", again, err)
			}
		})
	}
}

func TestPostProcessMissingActivityAndHistoricalDuplicate(t *testing.T) {
	e := newIVEnv(t)
	d := retryLeg(ivStart)
	d.FileHash = "historical"
	if err := e.svc.PostProcess(e.ctx, e.user, uuid.NewString(), d, "", "fit", "ride.fit"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("missing activity: %v", err)
	}
	existing, err := e.db.InsertActivity(e.ctx, e.user, d)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.PostProcess(e.ctx, uuid.NewString(), existing.ID, d, "", "fit", "ride.fit"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("wrong owner: %v", err)
	}
	got, err := e.svc.ProcessActivity(e.ctx, e.user, d, nil, ImportMetadata{ConflictStrategy: StrategySkip})
	if err != nil || got.Status != "skipped" || got.ShouldPostProcess() {
		t.Fatalf("historical row without track was assumed incomplete: %+v, %v", got, err)
	}
}

func TestRetryStandaloneMultisportPreservesContainers(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	process := func(hash string) (*ActivityResult, *model.ActivityData) {
		d := postProcessFileInfoData(ivStart)
		d.FileHash, d.SportType = hash, "multisport"
		got, err := e.svc.ProcessActivity(e.ctx, e.user, d, nil, ImportMetadata{ConflictStrategy: StrategySkip})
		if err != nil {
			t.Fatal(err)
		}
		return got, d
	}
	initial, _ := process("single")
	retry, data := process("single")
	if retry.ActivityID != initial.ActivityID || !retry.ShouldPostProcess() || !retry.ResumeStorage {
		t.Fatalf("standalone retry = %+v", retry)
	}
	if err := e.svc.PostProcess(e.ctx, e.user, retry.ActivityID, data, "", "fit", "single.fit"); err != nil {
		t.Fatal(err)
	}
	if done, _ := process("single"); done.ShouldPostProcess() || done.Status != "skipped" {
		t.Fatalf("completed standalone replayed: %+v", done)
	}

	parent := &model.Activity{ID: uuid.NewString(), UserID: e.user, SportType: "multisport", StartedAt: ivStart,
		FileHash: new("container"), ImportPendingHash: new("container")}
	if err := e.db.InsertMultisportParent(e.ctx, parent); err != nil {
		t.Fatal(err)
	}
	if got, _ := process("container"); got.ShouldPostProcess() || got.Status != "skipped" {
		t.Fatalf("bare parent treated as a standalone retry: %+v", got)
	}
	e.exec(`UPDATE activities SET parsed_sport_type = 'multisport' WHERE id = $1`, parent.ID)
	e.exec(`INSERT INTO activities(user_id,parent_id,sport_type,started_at) VALUES($1,$2,'cycling',$3)`, e.user, parent.ID, ivStart)
	if got, _ := process("container"); got.ShouldPostProcess() || got.Status != "skipped" {
		t.Fatalf("grouped recording treated as a standalone retry: %+v", got)
	}
}

type retryArchiveStore struct {
	shadowfs.ShadowFS
	archived [][2]string
}

func (s *retryArchiveStore) Archive(_ context.Context, _, previous, next string) error {
	s.archived = append(s.archived, [2]string{previous, next})
	return nil
}

func TestUploadRetryArchivesOnlyDisplacedOriginal(t *testing.T) {
	e := newIVEnv(t)
	e.setSwitch(false)
	fs := &retryArchiveStore{}
	e.svc.ShadowFS = fs
	e.svc.metaCompanionWriter = func(context.Context, string, string, string, *model.ActivityData, *model.Activity) {}
	store := func() string {
		id := uuid.NewString()
		e.exec(`INSERT INTO user_files(id,user_id,file_type,storage_backend,storage_path,content_type,file_name,size_bytes)
			VALUES ($1,$2,'activity','s3',$3,'application/octet-stream','ride.fit',64)`, id, e.user, e.user+"/"+id+".fit")
		return id
	}
	process := func() (*ActivityResult, *model.ActivityData) {
		data := postProcessFileInfoData(ivStart)
		data.FileHash = "incoming"
		got, err := e.svc.ProcessActivity(e.ctx, e.user, data, nil, ImportMetadata{ConflictStrategy: StrategySkip})
		if err != nil || !got.ShouldPostProcess() {
			t.Fatalf("pending worker = %+v, %v", got, err)
		}
		return got, data
	}
	first, data := process()
	old, active, late := store(), store(), store()
	if err := e.db.LinkActivityOriginalFile(e.ctx, first.ActivityID, old, "fit", "ride.fit"); err != nil {
		t.Fatal(err)
	}
	second, stale := process()
	for _, attempt := range []struct {
		id, fileID string
		data       *model.ActivityData
	}{{first.ActivityID, active, data}, {second.ActivityID, late, stale}} {
		if err := e.svc.PostProcess(e.ctx, e.user, attempt.id, attempt.data, attempt.fileID, "fit", "ride.fit", ArchivePreviousOriginal); err != nil {
			t.Fatal(err)
		}
	}
	got, err := e.db.GetActivity(e.ctx, first.ActivityID)
	if err != nil || got == nil || got.FileID == nil || *got.FileID != active || len(fs.archived) != 1 || fs.archived[0] != [2]string{old, active} {
		t.Fatalf("wrong original linked or archived: %v, %v", fs.archived, err)
	}
}
