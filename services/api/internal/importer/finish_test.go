package importer

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func finishEnv(t *testing.T, backend string, quota int64) *ivEnv {
	return versionEnv(t, backend, 1, quota)
}

func versionEnv(t *testing.T, backend string, versions int, quota int64) *ivEnv {
	e := newIVEnv(t)
	e.setSwitch(false)
	base := t.TempDir()
	files := shadowfs.NewLocalBackend(base)
	e.svc.ShadowFS = shadowfs.NewUnifiedShadowFS(e.db.Pool, files, files, backend, base, shadowfs.NewSchemaRenderer(), nil, versions, quota, "originals", "", "")
	return e
}

func finishHash(body string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(body))) }

func (e *ivEnv) original(body string) OriginalStore {
	return RecordingStore(e.svc.ShadowFS, e.user, "ride.fit", finishHash(body), []byte(body), ActivitySchemaTagsInputFromData("fit", "upload", retryLeg(ivStart)))
}

func (e *ivEnv) finish(ctx context.Context, body string, meta ImportMetadata) (*ActivityResult, error) {
	if meta.SaveOriginal == nil {
		meta.SaveOriginal = e.original(body)
	}
	data := retryLeg(ivStart)
	for i := range data.Streams {
		data.Streams[i].Cadence = new(int16(0))
	}
	if body != "A" {
		data.Description = "New description"
		data.DistanceM = 123
	}
	return e.svc.FinishActivity(ctx, e.user, data, []byte(body), "fit", "ride.fit", meta)
}

func (e *ivEnv) assertOriginal(body string) string {
	e.t.Helper()
	var id, hash, file string
	var count int
	if err := e.db.Pool.QueryRow(e.ctx, `SELECT a.id,a.file_hash,f.id,
 (SELECT count(*) FROM user_files WHERE user_id=a.user_id AND file_type='activity' AND status='active')
 FROM activities a JOIN user_files f ON f.id=a.file_id AND a.user_id=f.user_id
 WHERE a.user_id=$1 AND f.file_hash=a.file_hash AND f.parent_id=a.id AND f.parent_type='activity'
 AND f.status='active' AND a.import_pending_hash IS NULL`, e.user).Scan(&id, &hash, &file, &count); err != nil {
		e.t.Fatalf("completed recording with matching original: %v", err)
	}
	if count != 1 || (body != "" && hash != finishHash(body)) {
		e.t.Fatalf("active=%d hash=%s, want one original for %q", count, hash, body)
	}
	reader, err := e.svc.ShadowFS.Get(e.ctx, e.user, file)
	if err != nil {
		e.t.Fatal(err)
	}
	defer reader.Close()
	b, err := io.ReadAll(reader)
	if err != nil || finishHash(string(b)) != hash {
		e.t.Fatalf("stored bytes disagree: %v", err)
	}
	return id
}

func TestFinishOriginalPolicy(t *testing.T) {
	for _, backend := range []string{"local", "s3"} {
		t.Run(backend, func(t *testing.T) {
			e := finishEnv(t, backend, 1)
			if _, err := e.finish(e.ctx, "A", ImportMetadata{}); err != nil {
				t.Fatal(err)
			}
			id := e.assertOriginal("A")
			rev := e.iwdStreamsRev(id)
			fail := func(context.Context, string, string) (shadowfs.FileRecord, error) {
				return shadowfs.FileRecord{}, errors.New("storage unavailable")
			}
			for _, strategy := range []ConflictStrategy{StrategyEnrichMissing, StrategyReplaceAll} {
				res, err := e.finish(e.ctx, "A", ImportMetadata{ConflictStrategy: strategy, SaveOriginal: fail})
				if err != nil || !res.RecordingStored || res.RecordingReplaced || res.ShouldPostProcess() != (strategy == StrategyReplaceAll) || (rev != e.iwdStreamsRev(id)) != res.ShouldPostProcess() {
					t.Fatalf("same file: %+v %v", res, err)
				}
			}
			for _, store := range []OriginalStore{nil, fail} {
				_, err := e.finish(e.ctx, "too large", ImportMetadata{ConflictStrategy: StrategyReplaceAll, StravaActivityID: 987, SaveOriginal: store})
				if stage, ok := errors.AsType[*FinishError](err); !ok || !stage.Storage || store == nil && !errors.Is(err, shadowfs.ErrQuotaExceeded) {
					t.Fatalf("expected storage failure: %v", err)
				}
				a, err := e.db.GetActivity(e.ctx, id)
				if err != nil || a.StravaActivityID != nil || a.Description != nil {
					t.Fatalf("metadata changed on storage failure: %v", err)
				}
				e.assertOriginal("A")
			}
			if _, err := e.finish(e.ctx, "B", ImportMetadata{ConflictStrategy: StrategyReplaceAll}); err != nil {
				t.Fatal(err)
			}
			e.assertOriginal("B")
			e.exec("UPDATE activities SET file_hash=$2 WHERE id=$1", id, finishHash("A"))
			if _, err := e.finish(e.ctx, "A", ImportMetadata{ConflictStrategy: StrategyReplaceAll}); err != nil {
				t.Fatal(err)
			}
			e.assertOriginal("A")
		})
	}
}

func TestFinishReplacementNearQuota(t *testing.T) {
	for _, target := range []string{"local", "s3"} {
		t.Run(target, func(t *testing.T) {
			e := versionEnv(t, target, 0, 101)
			for i, body := range []string{strings.Repeat("a", 100), strings.Repeat("b", 100)} {
				res, err := e.finish(e.ctx, body, ImportMetadata{ConflictStrategy: StrategyReplaceAll})
				if err != nil || !res.RecordingStored || res.RecordingReplaced != (i == 1) {
					t.Fatalf("import %d: %+v %v", i, res, err)
				}
				e.assertOriginal(body)
			}
			var total int
			if err := e.db.Pool.QueryRow(e.ctx, `SELECT count(*) FROM user_files WHERE user_id=$1 AND file_type='activity'`, e.user).Scan(&total); err != nil || total != 1 {
				t.Fatalf("files left: %d %v", total, err)
			}
		})
	}
}

func TestFinishRestartsAfterInterruption(t *testing.T) {
	for _, backend := range []string{"local", "s3"} {
		for _, initial := range []string{"", "A"} {
			for _, step := range []string{"before storage", "after storage", "link", "postprocess", "completion", "complete"} {
				t.Run(backend+"/"+initial+"/"+step, func(t *testing.T) {
					e := finishEnv(t, backend, 0)
					if initial != "" {
						if _, err := e.finish(e.ctx, initial, ImportMetadata{}); err != nil {
							t.Fatal(err)
						}
					}
					ctx, cancel := context.WithCancel(e.ctx)
					defer cancel()
					meta := ImportMetadata{ConflictStrategy: StrategyReplaceAll}
					remove := func() {}
					switch step {
					case "before storage":
						meta.SaveOriginal = func(context.Context, string, string) (shadowfs.FileRecord, error) {
							return shadowfs.FileRecord{}, io.ErrUnexpectedEOF
						}
					case "after storage":
						meta.SaveOriginal = func(ctx context.Context, owner, previous string) (shadowfs.FileRecord, error) {
							rec, err := e.original("B")(ctx, owner, previous)
							cancel()
							return rec, err
						}
					case "link":
						fn := "reject_link_" + e.user[:8]
						e.exec(`CREATE FUNCTION ` + fn + `() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected link failure'; END $$;
 CREATE TRIGGER ` + fn + ` BEFORE UPDATE OF file_id ON activities FOR EACH ROW WHEN (NEW.user_id='` + e.user + `'::uuid) EXECUTE FUNCTION ` + fn + `()`)
						remove = sync.OnceFunc(func() { e.exec("DROP TRIGGER " + fn + " ON activities; DROP FUNCTION " + fn + "()") })
						t.Cleanup(remove)
					case "postprocess":
						remove = e.failTrackAt(ivStart)
					case "completion":
						remove = e.failCompletion()
					}
					_, err := e.finish(ctx, "B", meta)
					if (err == nil) != (step == "complete") {
						t.Fatalf("interruption: %v", err)
					}
					if initial != "" && (step == "link" || step == "before storage" || step == "after storage") {
						e.assertOriginal(initial)
					}
					remove()
					res, err := e.finish(e.ctx, "B", ImportMetadata{ConflictStrategy: StrategyReplaceAll})
					if err != nil || !res.RecordingStored {
						t.Fatalf("retry: %+v, %v", res, err)
					}
					e.assertOriginal("B")
				})
			}
		}
	}
}

func TestFinishConcurrentFirstImport(t *testing.T) {
	for _, strategy := range []ConflictStrategy{"", StrategyEnrichMissing, StrategySkip, StrategyReplaceAll} {
		t.Run(string(strategy), func(t *testing.T) {
			e := finishEnv(t, "local", 0)
			var revision int64
			save := func(ctx context.Context, id, old string) (shadowfs.FileRecord, error) {
				other, err := e.finish(ctx, "A", ImportMetadata{ConflictStrategy: strategy})
				if err != nil || other.ActivityID != id || !other.RecordingStored || !other.Completed {
					t.Fatalf("concurrent import: %+v %v", other, err)
				}
				revision = e.iwdStreamsRev(id)
				return e.original("A")(ctx, id, old)
			}
			res, err := e.finish(e.ctx, "A", ImportMetadata{ConflictStrategy: strategy, SaveOriginal: save})
			if err != nil || res.Status != "created" || !res.RecordingStored || res.ShouldPostProcess() || res.RecordingReplaced || res.Completed {
				t.Fatalf("first import: %+v %v", res, err)
			}
			if id := e.assertOriginal("A"); res.ActivityID != id || revision != e.iwdStreamsRev(id) {
				t.Fatal("first import processed the finished recording again")
			}
		})
	}
}

func TestFinishDecisionChanges(t *testing.T) {
	for _, change := range []string{"deleted", "deleted after registration", "archived", "twice", "claimed"} {
		t.Run(change, func(t *testing.T) {
			e := finishEnv(t, "s3", 0)
			calls := 0
			store := e.original("B")
			meta := ImportMetadata{ConflictStrategy: StrategyReplaceAll}
			if change == "claimed" {
				if _, err := e.finish(e.ctx, "A", ImportMetadata{}); err != nil {
					t.Fatal(err)
				}
			}
			meta.SaveOriginal = func(ctx context.Context, owner, old string) (shadowfs.FileRecord, error) {
				calls++
				if change == "deleted" && calls == 1 {
					e.exec("DELETE FROM activities WHERE id=$1", owner)
				}
				rec, err := store(ctx, owner, old)
				if change == "deleted after registration" && calls == 1 {
					e.exec("DELETE FROM activities WHERE id=$1", owner)
				}
				if err == nil && (change == "twice" || change == "archived" && calls == 1) {
					err = e.svc.ShadowFS.Archive(ctx, e.user, rec.ID, "")
				}
				if change == "claimed" {
					e.exec(`INSERT INTO activities(user_id,file_hash,sport_type,started_at) VALUES($1,$2,'running',now())`, e.user, finishHash("B"))
				}
				return rec, err
			}
			res, err := e.finish(e.ctx, "B", meta)
			if change == "archived" && (err != nil || res.Status != "created" || res.Completed) {
				t.Fatalf("restarted creation: %+v %v", res, err)
			}
			if change == "claimed" {
				if err != nil {
					t.Fatal(err)
				}
				e.assertOriginal("A")
				return
			}
			if calls != 2 || (change == "twice") != errors.Is(err, database.ErrRecordingChanged) {
				t.Fatalf("calls=%d, err=%v", calls, err)
			}
			if err == nil {
				e.assertOriginal("B")
			}
		})
	}
}

func TestFinishHashTakesPrecedenceOverSourceID(t *testing.T) {
	e := finishEnv(t, "local", 0)
	if _, err := e.finish(e.ctx, "A", ImportMetadata{StravaActivityID: 812}); err != nil {
		t.Fatal(err)
	}
	original := e.assertOriginal("A")
	var holder string
	if err := e.db.Pool.QueryRow(e.ctx, `INSERT INTO activities(user_id,file_hash,sport_type,started_at) VALUES($1,$2,'running',now()) RETURNING id`, e.user, finishHash("B")).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	result, err := e.finish(e.ctx, "B", ImportMetadata{StravaActivityID: 812, ConflictStrategy: StrategyReplaceAll})
	if err != nil || result.ActivityID != holder || result.Status != "skipped" || result.ShouldPostProcess() {
		t.Fatalf("claimed file: %+v %v", result, err)
	}
	if got := e.assertOriginal("A"); got != original {
		t.Fatal("changed the original activity")
	}
	a, err := e.db.GetActivity(e.ctx, holder)
	if err != nil || a.FileID != nil || a.StravaActivityID != nil || a.Description != nil {
		t.Fatalf("changed hash owner: %v", err)
	}
}

func TestFinishPendingHashWithAnotherSourceOwner(t *testing.T) {
	e := finishEnv(t, "local", 0)
	e.exec(`INSERT INTO activities(user_id,file_hash,sport_type,started_at,strava_activity_id) VALUES($1,'another','running',now(),812)`, e.user)
	stop := e.failCompletion()
	if _, err := e.finish(e.ctx, "A", ImportMetadata{}); err == nil {
		t.Fatal("completion succeeded")
	}
	stop()
	res, err := e.finish(e.ctx, "A", ImportMetadata{StravaActivityID: 812, GarminActivityID: 915, ConflictStrategy: StrategySkip})
	if err != nil || !res.Completed || !res.RecordingStored {
		t.Fatalf("pending hash: %+v %v", res, err)
	}
	a, err := e.db.GetActivity(e.ctx, e.assertOriginal("A"))
	if err != nil || a.StravaActivityID != nil || a.GarminActivityID == nil || *a.GarminActivityID != 915 {
		t.Fatalf("wrong source IDs after resume: %v", err)
	}
}

func TestFinishPendingRecordingKeepsOwnMetadata(t *testing.T) {
	e := finishEnv(t, "local", 0)
	e.exec(`INSERT INTO activities(user_id,file_hash,sport_type,started_at,strava_activity_id) VALUES($1,'another','running',now(),812)`, e.user)
	stop := e.failCompletion()
	if _, err := e.finish(e.ctx, "A", ImportMetadata{StravaActivityID: 813}); err == nil {
		t.Fatal("completion succeeded")
	}
	stop()
	data := retryLeg(ivStart)
	data.Description = "Another activity"
	sport := &PlatformSport{Source: "strava", Reported: SportSnapshot{Sport: "hiking"}, Corrects: true}
	sport.Apply(data)
	res, err := e.svc.FinishActivity(e.ctx, e.user, data, []byte("A"), "fit", "ride.fit", ImportMetadata{
		SourcePlatform: "strava", StravaActivityID: 812, PlatformSport: sport, ConflictStrategy: StrategySkip,
	})
	if err != nil || !res.Completed || !res.RecordingStored {
		t.Fatalf("pending hash: %+v %v", res, err)
	}
	a, err := e.db.GetActivity(e.ctx, e.assertOriginal("A"))
	if err != nil || a.StravaActivityID == nil || *a.StravaActivityID != 813 || a.Description != nil || a.SportType != "cycling" || a.SportConflictMeta != nil {
		t.Fatalf("foreign description or sport after resume: %v", err)
	}
}

func TestFinishNewSourceBeforeStorage(t *testing.T) {
	e := finishEnv(t, "local", 0)
	meta := ImportMetadata{GarminActivityID: 901, SaveOriginal: func(context.Context, string, string) (shadowfs.FileRecord, error) {
		return shadowfs.FileRecord{}, io.ErrUnexpectedEOF
	}}
	res, err := e.finish(e.ctx, "A", meta)
	id, lookupErr := e.db.GetActivityIDByGarminID(e.ctx, e.user, 901)
	if !errors.Is(err, io.ErrUnexpectedEOF) || lookupErr != nil || id == "" || res == nil || res.ActivityID != id {
		t.Fatalf("missing source identity: %+v %v %v", res, err, lookupErr)
	}
	meta.SaveOriginal = nil
	if _, err := e.finish(e.ctx, "B", meta); err == nil || !strings.Contains(err.Error(), "different recording") {
		t.Fatalf("created a second activity: %v", err)
	}
}

func TestFinishMissingOriginal(t *testing.T) {
	for _, strategy := range []ConflictStrategy{StrategySkip, StrategyEnrichMissing, StrategyReplaceAll} {
		t.Run(string(strategy), func(t *testing.T) {
			e := finishEnv(t, "local", 0)
			data := retryLeg(ivStart)
			data.FileHash = finishHash("A")
			a, err := e.db.InsertActivity(e.ctx, e.user, data)
			if err != nil {
				t.Fatal(err)
			}
			res, err := e.finish(e.ctx, "A", ImportMetadata{ConflictStrategy: strategy})
			if err != nil || res.RecordingStored != (strategy != StrategySkip) || res.RecordingReplaced || res.ShouldPostProcess() != (strategy == StrategyReplaceAll) {
				t.Fatalf("backfill: %+v %v", res, err)
			}
			if strategy != StrategySkip && e.assertOriginal("A") != a.ID {
				t.Fatal("wrong owner")
			}
		})
	}
}

type interruptedArchive struct{ shadowfs.ShadowFS }

func (interruptedArchive) Archive(context.Context, string, string, string) error {
	return io.ErrUnexpectedEOF
}

func TestFinishResumedArchive(t *testing.T) {
	for _, target := range []string{"local", "s3"} {
		for _, versions := range []int{0, -1} {
			t.Run(fmt.Sprintf("%s/%d", target, versions), func(t *testing.T) {
				e := versionEnv(t, target, versions, 0)
				if _, err := e.finish(e.ctx, "A", ImportMetadata{}); err != nil {
					t.Fatal(err)
				}
				id := e.assertOriginal("A")
				fs := e.svc.ShadowFS
				e.svc.ShadowFS = interruptedArchive{fs}
				stop := e.failCompletion()
				if _, err := e.finish(e.ctx, "B", ImportMetadata{ConflictStrategy: StrategyReplaceAll}); err == nil {
					t.Fatal("completion succeeded")
				}
				stop()
				e.svc.ShadowFS = fs
				staged, err := e.original("C")(e.ctx, id, "")
				if err != nil {
					t.Fatal(err)
				}
				res, err := e.finish(e.ctx, "B", ImportMetadata{ConflictStrategy: StrategySkip})
				if err != nil || !res.Completed || res.RecordingReplaced {
					t.Fatalf("resume: %+v %v", res, err)
				}
				var old, newer int
				err = e.db.Pool.QueryRow(e.ctx, `SELECT count(*) FILTER(WHERE file_hash=$2 AND status='archived'),count(*) FILTER(WHERE id=$3 AND status='active') FROM user_files WHERE user_id=$1`, e.user, finishHash("A"), staged.ID).Scan(&old, &newer)
				if err != nil || newer != 1 || (old == 1) != (versions != 0) {
					t.Fatalf("archived=%d staged=%d %v", old, newer, err)
				}
				if err := fs.Archive(e.ctx, e.user, staged.ID, ""); err != nil {
					t.Fatal(err)
				}
				e.assertOriginal("B")
			})
		}
	}
}

func TestFinishDisplacedOriginal(t *testing.T) {
	for _, backend := range []string{"local", "s3"} {
		for _, reuse := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/reuse-%t", backend, reuse), func(t *testing.T) {
				e := versionEnv(t, backend, 0, 0)
				if _, err := e.finish(e.ctx, "A", ImportMetadata{}); err != nil {
					t.Fatal(err)
				}
				fs := e.svc.ShadowFS
				e.svc.ShadowFS = interruptedArchive{fs}
				replace := ImportMetadata{ConflictStrategy: StrategyReplaceAll}
				if _, err := e.finish(e.ctx, "B", replace); err != nil {
					t.Fatal(err)
				}
				body := "B"
				if reuse {
					// The reused original predates the file it displaces.
					body = "A"
					stop := e.failCompletion()
					if _, err := e.finish(e.ctx, body, replace); err == nil {
						t.Fatal("completion succeeded")
					}
					stop()
				}
				e.svc.ShadowFS = fs
				res, err := e.finish(e.ctx, body, ImportMetadata{ConflictStrategy: StrategySkip})
				if err != nil || res.Completed != reuse || !res.RecordingStored {
					t.Fatalf("repeat import: %+v %v", res, err)
				}
				e.assertOriginal(body)
			})
		}
	}
}

func TestFinishLegacyReplacementReferences(t *testing.T) {
	e := versionEnv(t, "local", 0, 0)
	if _, err := e.finish(e.ctx, "A", ImportMetadata{}); err != nil {
		t.Fatal(err)
	}
	id := e.assertOriginal("A")
	other, err := e.db.InsertActivity(e.ctx, e.user, retryLeg(ivStart.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	// A restored chain can name a different owner or a still linked file.
	// Neither is safe to remove, even with no archived versions retained.
	for _, owner := range []string{id, other.ID} {
		file, err := e.original(owner)(e.ctx, owner, "")
		if err != nil {
			t.Fatal(err)
		}
		e.exec("UPDATE user_files SET replaced_by=(SELECT file_id FROM activities WHERE id=$1) WHERE id=$2", id, file.ID)
		if owner == id {
			e.exec("UPDATE activities SET file_id=$1 WHERE id=$2", file.ID, other.ID)
		}
	}
	if _, err := e.finish(e.ctx, "A", ImportMetadata{ConflictStrategy: StrategySkip}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := e.db.Pool.QueryRow(e.ctx, "SELECT count(*) FROM user_files WHERE user_id=$1 AND status='active' AND replaced_by IS NOT NULL", e.user).Scan(&n); err != nil || n != 2 {
		t.Fatalf("remaining originals = %d, want 2: %v", n, err)
	}
}

func TestFinishFirstImportDetails(t *testing.T) {
	e := finishEnv(t, "local", 0)
	calls := 0
	meta := ImportMetadata{GarminActivityID: 420, ConflictStrategy: StrategyReplaceAll, PrepareFirstImport: func(ctx context.Context, id string) error {
		calls++
		if calls == 1 {
			return io.ErrUnexpectedEOF
		}
		return e.db.UpdateEnrichmentFields(ctx, id, map[string]any{"title": "First"})
	}}
	if _, err := e.finish(e.ctx, "A", meta); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("first details: %v", err)
	}
	if _, err := e.finish(e.ctx, "A", meta); err != nil {
		t.Fatal(err)
	}
	id := e.assertOriginal("A")
	e.exec("UPDATE activities SET title='Edited' WHERE id=$1", id)
	stop := e.failCompletion()
	if _, err := e.finish(e.ctx, "B", meta); err == nil {
		t.Fatal("completion succeeded")
	}
	stop()
	if _, err := e.finish(e.ctx, "B", meta); err != nil {
		t.Fatal(err)
	}
	a, err := e.db.GetActivity(e.ctx, id)
	if err != nil || calls != 2 || a.Title == nil || *a.Title != "Edited" {
		t.Fatalf("first details ran during a replacement: calls=%d, %v", calls, err)
	}
}

func TestFinishConcurrentReplacements(t *testing.T) {
	for _, second := range []string{"B", "C"} {
		t.Run(second, func(t *testing.T) {
			e := finishEnv(t, "s3", 0)
			if _, err := e.finish(e.ctx, "A", ImportMetadata{}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(e.ctx, 30*time.Second)
			defer cancel()
			var wg sync.WaitGroup
			ready := make(chan struct{}, 2)
			proceed := make(chan struct{})
			var results [2]error
			for i, body := range []string{"B", second} {
				wg.Go(func() {
					store := e.original(body)
					meta := ImportMetadata{ConflictStrategy: StrategyReplaceAll, SaveOriginal: func(ctx context.Context, owner, old string) (shadowfs.FileRecord, error) {
						rec, err := store(ctx, owner, old)
						select {
						case ready <- struct{}{}:
						case <-ctx.Done():
							return rec, ctx.Err()
						}
						select {
						case <-proceed:
						case <-ctx.Done():
							return rec, ctx.Err()
						}
						return rec, err
					}}
					_, results[i] = e.finish(ctx, body, meta)
				})
			}
			for range 2 {
				select {
				case <-ready:
				case <-ctx.Done():
					t.Fatal("imports blocked while storing")
				}
			}
			close(proceed)
			wg.Wait()
			for _, err := range results {
				if err != nil && (second == "B" || !strings.Contains(err.Error(), "different recording")) {
					t.Fatal(err)
				}
			}
			e.assertOriginal("")
		})
	}
}

func TestFinishReleasesSlotsBeforeStoringAndContinuingParts(t *testing.T) {
	e := finishEnv(t, "local", 0)
	parts := e.dividedParts()
	for _, p := range parts {
		p.Recording.FileHash = finishHash("file-0")
	}
	meta := stravaDivides
	meta.StoreOriginal = func(context.Context) (string, error) { return "", io.ErrUnexpectedEOF }
	if _, err := e.svc.ProcessDividedRecording(e.ctx, e.user, parts, "fit", "parts.fit", meta); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("prepare parts: %v", err)
	}
	const total = maxConcurrentPostProcess + 2
	ctx, cancel := context.WithTimeout(e.ctx, 90*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	ready := make(chan struct{}, total)
	release := make(chan struct{})
	failures := make([]error, total)
	for i := range total {
		body := fmt.Sprintf("file-%d", i)
		data := retryLeg(ivStart.Add(time.Duration(i) * 24 * time.Hour))
		if i == 0 {
			data = e.dividedRecording()
		}
		store := e.original(body)
		wg.Go(func() {
			meta := ImportMetadata{SaveOriginal: func(ctx context.Context, id, previous string) (shadowfs.FileRecord, error) {
				ready <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
					return shadowfs.FileRecord{}, ctx.Err()
				}
				return store(ctx, id, previous)
			}}
			_, failures[i] = e.svc.FinishActivity(ctx, e.user, data, []byte(body), "fit", "ride.fit", meta)
		})
	}
	for range total {
		select {
		case <-ready:
		case <-ctx.Done():
			wg.Wait()
			t.Fatalf("storing blocked: %v", failures)
		}
	}
	if len(postProcessGlobalSem) != 0 {
		t.Error("a slot is held while storing")
	}
	close(release)
	wg.Wait()
	for i, err := range failures {
		if err != nil {
			t.Errorf("import %d: %v", i, err)
		}
	}
	var complete int
	if err := e.db.Pool.QueryRow(e.ctx, `SELECT count(*) FROM activities WHERE user_id=$1 AND import_pending_hash IS NULL`, e.user).Scan(&complete); err != nil || complete != total+2 {
		t.Fatalf("complete=%d: %v", complete, err)
	}
}

func TestMultisportOriginalRetry(t *testing.T) {
	for _, backend := range []string{"local", "s3"} {
		for _, replace := range []bool{false, true} {
			for _, step := range []string{"storage", "stored", "leg", "completion", "parent", "complete"} {
				t.Run(fmt.Sprintf("%s/replace-%t/%s", backend, replace, step), func(t *testing.T) {
					e := finishEnv(t, backend, 0)
					run := func(ctx context.Context, body string, save OriginalStore) (*MultisportResult, error) {
						legs := []*model.ActivityData{retryLeg(ivStart), retryLeg(ivStart.Add(time.Minute))}
						legs[1].SportType = "running"
						return e.svc.ProcessMultisport(ctx, e.user, legs, []byte(body), finishHash(body), "fit", "legs.fit", ImportMetadata{ConflictStrategy: StrategyReplaceAll, GarminActivityID: 501, SaveOriginal: save})
					}
					if replace {
						if _, err := run(e.ctx, "A", e.original("A")); err != nil {
							t.Fatal(err)
						}
					}
					ctx, cancel := context.WithCancel(e.ctx)
					defer cancel()
					save := e.original("B")
					remove := func() {}
					switch step {
					case "storage":
						save = func(context.Context, string, string) (shadowfs.FileRecord, error) {
							return shadowfs.FileRecord{}, io.ErrUnexpectedEOF
						}
					case "stored":
						save = func(ctx context.Context, id, credit string) (shadowfs.FileRecord, error) {
							rec, err := e.original("B")(ctx, id, credit)
							cancel()
							return rec, err
						}
					case "leg":
						remove = e.failTrackAt(ivStart.Add(time.Minute))
					case "parent":
						fs := e.svc.ShadowFS
						e.svc.ShadowFS = interruptedArchive{fs}
						fn := "fail_parent_" + e.user[:8]
						e.exec(`CREATE FUNCTION ` + fn + `() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected completion failure'; END $$;
						CREATE TRIGGER ` + fn + ` BEFORE UPDATE OF import_pending_hash ON activities FOR EACH ROW
						WHEN (OLD.user_id = '` + e.user + `'::uuid AND OLD.sport_type='multisport' AND NEW.import_pending_hash IS NULL)
						EXECUTE FUNCTION ` + fn + `()`)
						remove = sync.OnceFunc(func() {
							e.svc.ShadowFS = fs
							e.exec("DROP TRIGGER " + fn + " ON activities; DROP FUNCTION " + fn + "()")
						})
						t.Cleanup(remove)
					case "completion":
						remove = e.failCompletion()
					case "complete":
						fs := e.svc.ShadowFS
						e.svc.ShadowFS = interruptedArchive{fs}
						remove = func() { e.svc.ShadowFS = fs }
					}
					_, err := run(ctx, "B", save)
					if (err == nil) != (step == "complete") {
						t.Fatalf("first run: %v", err)
					}
					remove()
					result, err := run(e.ctx, "B", e.original("B"))
					// Only a failure before beginning the replacement lets
					// the retry start a new one. Later retries finish it.
					replaced := replace && (step == "storage" || step == "stored")
					if err != nil || !result.RecordingStored || result.RecordingReplaced != replaced {
						t.Fatalf("retry: %+v %v", result, err)
					}
					id := e.assertOriginal("B")
					children, err := e.db.GetChildActivities(e.ctx, id)
					if err != nil || len(children) != 2 {
						t.Fatalf("legs: %v", err)
					}
					for _, leg := range children {
						if leg.ImportPendingHash != nil || leg.FileID != nil {
							t.Fatal("unfinished leg or separate original")
						}
					}
				})
			}
		}
	}
}
