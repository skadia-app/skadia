package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// photoReturnFixture deletes activities through the routes on connections that
// require an account, and seeds and inspects them as the owner.
type photoReturnFixture struct {
	singleDeleteFixture
	start time.Time
}

func newPhotoReturnFixture(t *testing.T) photoReturnFixture {
	t.Helper()
	f := photoReturnFixture{newSingleDeleteFixture(t, 4), time.Date(2026, 1, 2, 8, 0, 0, 0, time.UTC)}
	pool, accounts := strict.Open(t)
	dir := t.TempDir()
	f.h.DB = &database.DB{Pool: pool, Accounts: accounts}
	f.h.ShadowFS = shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 0, "", "", "")
	return f
}

func (f photoReturnFixture) ctx(t *testing.T) context.Context {
	return dbaccount.As(t.Context(), f.user)
}

func (f photoReturnFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// recorded stores an activity that starts after offset and takes an hour.
func (f photoReturnFixture) recorded(t *testing.T, sport, parent string, offset time.Duration) string {
	t.Helper()
	id, start := uuid.NewString(), f.start.Add(offset)
	f.exec(t, `INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, elapsed_time_s, parent_id)
		VALUES ($1, $2, $3, $4, $5, 3600, NULLIF($6, '')::uuid)`, id, f.user, sport, start, start.Add(time.Hour), parent)
	return id
}

func (f photoReturnFixture) fused(t *testing.T, result string, sources ...string) {
	t.Helper()
	for _, source := range sources {
		f.exec(t, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'hr', $3)`,
			result, source, f.user)
	}
}

type storedPhoto struct {
	id     string
	origin string // the source it still names
	files  []string
}

// photo stores a photo with its original and a thumbnail.
func (f photoReturnFixture) photo(t *testing.T, activity, source string, taken *time.Time) storedPhoto {
	t.Helper()
	p := storedPhoto{id: uuid.NewString()}
	f.exec(t, `INSERT INTO activity_photos (id, activity_id, user_id, original_filename, content_type, file_size_bytes, taken_at, source_activity_id)
		VALUES ($1, $2, $3, 'photo.jpg', 'image/jpeg', 5, $4, NULLIF($5, '')::uuid)`, p.id, activity, f.user, taken, source)
	parentType := "photo"
	for _, fileType := range []string{"media", "thumb"} {
		rec, err := f.h.ShadowFS.Put(f.ctx(t), shadowfs.FileEntry{
			UserID: f.user, FileType: fileType, FileName: p.id + ".jpg", ContentType: "image/jpeg", SizeBytes: 5,
			ParentType: &parentType, ParentID: &p.id,
			Tags: map[string]string{"year": "2026", "month": "01", "day": "02", "time": p.id, "sport": "cycling"},
		}, bytes.NewBufferString("photo"))
		if err != nil {
			t.Fatal(err)
		}
		p.files = append(p.files, rec.ID)
	}
	f.exec(t, `UPDATE activity_photos SET file_id = $1 WHERE id = $2`, p.files[0], p.id)
	f.exec(t, `INSERT INTO file_attachments (user_id, file_id, entity_type, entity_id) VALUES ($1, $2, 'activity_photos', $3)`, f.user, p.files[0], p.id)
	return p
}

// wantPhoto checks that a photo belongs to activity with all its files, or is
// gone with them if activity is empty.
func (f photoReturnFixture) wantPhoto(t *testing.T, name string, p storedPhoto, activity string) {
	t.Helper()
	var holder string
	var linked bool
	if err := f.pool.QueryRow(t.Context(), `SELECT
		COALESCE((SELECT activity_id::text FROM activity_photos WHERE id = $1 AND source_activity_id IS NOT DISTINCT FROM NULLIF($2, '')::uuid), ''),
		EXISTS (SELECT FROM file_attachments WHERE entity_type = 'activity_photos' AND entity_id = $1)`, p.id, p.origin).Scan(&holder, &linked); err != nil {
		t.Fatal(err)
	}
	if holder != activity || linked != (activity != "") {
		t.Errorf("%s: activity = %q, attachment = %t; want %q", name, holder, linked, activity)
	}
	for i, id := range p.files {
		file, err := f.h.ShadowFS.Get(f.ctx(t), f.user, id)
		if err == nil {
			_ = file.Close()
		}
		if (err == nil) != (activity != "") {
			t.Errorf("%s: file %d is readable = %t", name, i, err == nil)
		}
	}
}

func (f photoReturnFixture) call(t *testing.T, serve http.HandlerFunc, method, id, query string) {
	t.Helper()
	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(withUserAndAdmin(f.ctx(t), f.user, false), method, "/api/v1/activities/"+id+query, nil)
	serve(rr, injectChiURLParam(req, "id", id))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("%s: %d %s", method, rr.Code, rr.Body)
	}
}

func TestDissolvedMultisportActivityLeavesItsPhotosToTheLegs(t *testing.T) {
	f := newPhotoReturnFixture(t)
	whole := f.recorded(t, "multisport", "", 0)
	second := f.recorded(t, "cycling", whole, 2*time.Hour)
	first := f.recorded(t, "swimming", whole, 0)
	at := func(offset time.Duration) *time.Time { return new(f.start.Add(offset)) }
	during := f.photo(t, whole, "", at(150*time.Minute))
	change := f.photo(t, whole, "", at(70*time.Minute))
	after := f.photo(t, whole, "", at(5*time.Hour))
	undated := f.photo(t, whole, "", nil)
	own := f.photo(t, second, "", nil)

	f.call(t, f.h.UngroupActivities, http.MethodDelete, whole, "/group")

	f.wantPhoto(t, "taken during the second leg", during, second)
	f.wantPhoto(t, "taken shortly after the first leg", change, first)
	f.wantPhoto(t, "taken after the last leg", after, second)
	f.wantPhoto(t, "without a time", undated, first)
	f.wantPhoto(t, "of a leg", own, second)
}

// forBothRemovals runs test with each way to remove a merged recording and
// keep its sources.
func forBothRemovals(t *testing.T, test func(t *testing.T, f photoReturnFixture, remove func(id string))) {
	t.Run("restore originals", func(t *testing.T) {
		f := newPhotoReturnFixture(t)
		test(t, f, func(id string) { f.call(t, f.h.DeleteActivity, http.MethodDelete, id, "") })
	})
	t.Run("revert", func(t *testing.T) {
		f := newPhotoReturnFixture(t)
		test(t, f, func(id string) { f.call(t, f.h.RevertFusion, http.MethodPost, id, "/revert-fusion") })
	})
}

func TestRemovedFusionReturnsItsPhotos(t *testing.T) {
	forBothRemovals(t, func(t *testing.T, f photoReturnFixture, remove func(string)) {
		result := f.recorded(t, "cycling", "", 0)
		a, b := f.recorded(t, "cycling", "", 0), f.recorded(t, "cycling", "", 30*time.Minute)
		f.fused(t, result, a, b)
		ofA, ofB := f.photo(t, result, a, nil), f.photo(t, result, b, nil)
		added := f.photo(t, result, "", new(f.start.Add(80*time.Minute)))

		remove(result)

		f.wantPhoto(t, "of the first source", ofA, a)
		f.wantPhoto(t, "of the second source", ofB, b)
		f.wantPhoto(t, "added to the result", added, b)
	})
}

// Both sources cover the whole ride. The group shows the richer one, although
// the other started earlier.
func TestRemovedFusionGivesItsPhotosToThePrimary(t *testing.T) {
	forBothRemovals(t, func(t *testing.T, f photoReturnFixture, remove func(string)) {
		result, early, primary := f.recorded(t, "cycling", "", 0), f.recorded(t, "cycling", "", 0), f.recorded(t, "cycling", "", time.Minute)
		f.exec(t, `UPDATE activities SET avg_heart_rate = 130, avg_power_w = 200, avg_cadence = 80 WHERE id = $1`, primary)
		f.fused(t, result, early, primary)
		f.exec(t, `WITH grp AS (INSERT INTO recording_groups (user_id, primary_activity_id) VALUES ($1, $2) RETURNING id)
			INSERT INTO recording_group_members (group_id, activity_id) SELECT grp.id, m.id FROM grp, unnest($3::uuid[]) m(id)`,
			f.user, result, []string{result, early, primary})
		during, undated := f.photo(t, result, "", new(f.start.Add(30*time.Minute))), f.photo(t, result, "", nil)

		remove(result)

		var shown string
		if err := f.pool.QueryRow(t.Context(), `SELECT id FROM activities WHERE id IN ($1, $2) AND NOT is_group_secondary`, early, primary).Scan(&shown); err != nil || shown != primary {
			t.Fatalf("the group shows %s, %v; want %s", shown, err, primary)
		}
		f.wantPhoto(t, "taken during both", during, primary)
		f.wantPhoto(t, "without a time", undated, primary)
	})
}

// After removing the outer merge, the equally long inner merge becomes the
// group's primary, even when the other source has more recorded fields.
func TestRemovedNestedFusionGivesTiedPhotosToResultingPrimary(t *testing.T) {
	forBothRemovals(t, func(t *testing.T, f photoReturnFixture, remove func(string)) {
		outer := f.recorded(t, "cycling", "", 0)
		inner := f.recorded(t, "cycling", outer, 0)
		other := f.recorded(t, "cycling", outer, 0)
		source := f.recorded(t, "cycling", inner, 0)
		f.exec(t, `UPDATE activities SET avg_heart_rate = 130, avg_power_w = 200, avg_cadence = 80 WHERE id = $1`, other)
		f.fused(t, inner, source)
		f.fused(t, outer, inner, other)
		f.exec(t, `WITH grp AS (INSERT INTO recording_groups (user_id, primary_activity_id) VALUES ($1, $2) RETURNING id)
			INSERT INTO recording_group_members (group_id, activity_id) SELECT grp.id, m.id FROM grp, unnest($3::uuid[]) m(id)`,
			f.user, outer, []string{outer, inner, other})
		tied := f.photo(t, outer, "", new(f.start.Add(30*time.Minute)))
		undated := f.photo(t, outer, "", nil)
		ofOther := f.photo(t, outer, other, nil)

		remove(outer)

		var shown string
		if err := f.pool.QueryRow(t.Context(), `SELECT id FROM activities WHERE id IN ($1, $2) AND NOT is_group_secondary`, inner, other).Scan(&shown); err != nil || shown != inner {
			t.Fatalf("the group shows %s, %v; want %s", shown, err, inner)
		}
		f.wantPhoto(t, "taken during both", tied, inner)
		f.wantPhoto(t, "without a time", undated, inner)
		f.wantPhoto(t, "known original", ofOther, other)
	})
}

// The sources of an inner merge stay hidden behind its result.
func TestRemovedNestedFusionReturnsItsPhotosToTheInnerResult(t *testing.T) {
	forBothRemovals(t, func(t *testing.T, f photoReturnFixture, remove func(string)) {
		outer := f.recorded(t, "cycling", "", 0)
		inner := f.recorded(t, "cycling", outer, 0)
		later := f.recorded(t, "cycling", outer, 2*time.Hour)
		source := f.recorded(t, "cycling", inner, 0)
		f.fused(t, inner, source)
		f.fused(t, outer, inner, later)
		ofSource, added := f.photo(t, outer, source, nil), f.photo(t, outer, "", new(f.start.Add(30*time.Minute)))

		remove(outer)

		ofSource.origin = source
		f.wantPhoto(t, "of the hidden source", ofSource, inner)
		f.wantPhoto(t, "added to the outer result", added, inner)

		remove(inner)

		ofSource.origin = ""
		f.wantPhoto(t, "of the source", ofSource, source)
		f.wantPhoto(t, "added to the outer result", added, source)
	})
}

// A source that another result needs is all that remains of a deleted nested
// merge. It is not shown itself, so that result gets the photos.
func TestDeletedNestedFusionLeavesItsPhotosToWhatRemains(t *testing.T) {
	f := newPhotoReturnFixture(t)
	outer, inner, gone := f.recorded(t, "cycling", "", 0), f.recorded(t, "cycling", "", 0), f.recorded(t, "cycling", "", 0)
	shared, remaining := f.recorded(t, "cycling", "", 0), f.recorded(t, "cycling", "", 0)
	f.fused(t, inner, gone, shared)
	f.fused(t, outer, inner)
	f.fused(t, remaining, shared)
	added, ofInner := f.photo(t, outer, "", nil), f.photo(t, outer, inner, nil)
	ofShared, ofGone := f.photo(t, outer, shared, nil), f.photo(t, outer, gone, nil)

	f.call(t, f.h.DeleteActivity, http.MethodDelete, outer, "?sources=delete")

	ofInner.origin, ofShared.origin, ofGone.origin = shared, shared, shared
	f.wantPhoto(t, "added to the outer result", added, remaining)
	f.wantPhoto(t, "added to the inner result", ofInner, remaining)
	f.wantPhoto(t, "of the shared source", ofShared, remaining)
	f.wantPhoto(t, "of the deleted source", ofGone, remaining)

	f.call(t, f.h.DeleteActivity, http.MethodDelete, remaining, "")

	ofInner.origin, ofShared.origin, ofGone.origin = "", "", ""
	f.wantPhoto(t, "added to the inner result", ofInner, shared)
	f.wantPhoto(t, "of the shared source", ofShared, shared)
	f.wantPhoto(t, "of the deleted source", ofGone, shared)
}

// A deleted original leaves two recordings that another result hides. That
// result gets the photos. Which recording fits a photo is only decided when the
// result goes too, by the time it was taken.
func TestDeletedSourceLeavesItsPhotosToTheFittingHiddenRecording(t *testing.T) {
	f := newPhotoReturnFixture(t)
	outer, inner, remaining := f.recorded(t, "cycling", "", 0), f.recorded(t, "cycling", "", 0), f.recorded(t, "cycling", "", 0)
	first, second := f.recorded(t, "cycling", "", 0), f.recorded(t, "cycling", "", 2*time.Hour)
	f.fused(t, inner, first, second)
	f.fused(t, outer, inner)
	f.fused(t, remaining, first, second)
	early, late := f.photo(t, outer, inner, new(f.start.Add(30*time.Minute))), f.photo(t, outer, inner, new(f.start.Add(150*time.Minute)))

	f.call(t, f.h.DeleteActivity, http.MethodDelete, outer, "?sources=delete")

	f.wantPhoto(t, "during the first recording", early, remaining)
	f.wantPhoto(t, "during the second recording", late, remaining)

	f.call(t, f.h.DeleteActivity, http.MethodDelete, remaining, "")

	f.wantPhoto(t, "during the first recording", early, first)
	f.wantPhoto(t, "during the second recording", late, second)
}

// A photo added to a multisport activity that was merged later goes to the leg
// recorded closest to it, also when both are deleted at once.
func TestDeletedSourceLeavesItsPhotosToItsLegs(t *testing.T) {
	f := newPhotoReturnFixture(t)
	result, whole := f.recorded(t, "multisport", "", 0), f.recorded(t, "multisport", "", 0)
	swim, ride := f.recorded(t, "swimming", whole, 0), f.recorded(t, "cycling", whole, 2*time.Hour)
	other := f.recorded(t, "cycling", "", 0)
	f.fused(t, result, whole, other)
	early, late := f.photo(t, result, whole, new(f.start.Add(30*time.Minute))), f.photo(t, result, whole, new(f.start.Add(150*time.Minute)))

	if rr := f.deleteAs(t, deleteMode{bulk: true}, result, whole); rr.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rr.Code, rr.Body)
	}

	f.wantPhoto(t, "during the first leg", early, swim)
	f.wantPhoto(t, "during the second leg", late, ride)
}

// Equally close recordings of a deleted origin: the primary the group has after
// the deletion decides, as for a photo without an origin.
func TestDeletedSourceGivesTiedPhotosToResultingPrimary(t *testing.T) {
	f := newPhotoReturnFixture(t)
	outer, inner := f.recorded(t, "cycling", "", 0), f.recorded(t, "cycling", "", 0)
	merged, richer, source := f.recorded(t, "cycling", "", 0), f.recorded(t, "cycling", "", 0), f.recorded(t, "cycling", "", 0)
	f.exec(t, `UPDATE activities SET avg_heart_rate = 130, avg_power_w = 200, avg_cadence = 80 WHERE id = $1`, richer)
	f.fused(t, merged, source)
	f.fused(t, inner, merged, richer)
	f.fused(t, outer, inner)
	f.exec(t, `WITH grp AS (INSERT INTO recording_groups (user_id, primary_activity_id) VALUES ($1, $2) RETURNING id)
		INSERT INTO recording_group_members (group_id, activity_id) SELECT grp.id, m.id FROM grp, unnest($3::uuid[]) m(id)`,
		f.user, outer, []string{outer, inner, merged, richer})
	tied, undated := f.photo(t, outer, inner, new(f.start.Add(30*time.Minute))), f.photo(t, outer, inner, nil)

	if rr := f.deleteAs(t, deleteMode{bulk: true}, outer, inner); rr.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rr.Code, rr.Body)
	}

	var shown string
	if err := f.pool.QueryRow(t.Context(), `SELECT id FROM activities WHERE id IN ($1, $2) AND NOT is_group_secondary`, merged, richer).Scan(&shown); err != nil || shown != merged {
		t.Fatalf("the group shows %s, %v; want %s", shown, err, merged)
	}
	f.wantPhoto(t, "taken during both", tied, merged)
	f.wantPhoto(t, "without a time", undated, merged)
}

func TestDeletingAFusionWithItsSourcesDeletesThePhotos(t *testing.T) {
	f := newPhotoReturnFixture(t)
	result := f.recorded(t, "cycling", "", 0)
	source := f.recorded(t, "cycling", result, 0)
	f.fused(t, result, source)
	other := f.recorded(t, "cycling", "", 0)
	returned, added, unrelated := f.photo(t, result, source, nil), f.photo(t, result, "", nil), f.photo(t, other, "", nil)

	f.call(t, f.h.DeleteActivity, http.MethodDelete, result, "?sources=delete")

	f.wantPhoto(t, "of the source", returned, "")
	f.wantPhoto(t, "added to the result", added, "")
	f.wantPhoto(t, "of another activity", unrelated, other)
}

// Recreating can store a copy after the deletion listed the files and before
// the photo is gone. Nobody else would remove it.
func TestDeletingAnActivityRemovesCopiesMadeMeanwhile(t *testing.T) {
	f := newPhotoReturnFixture(t)
	activity := f.recorded(t, "cycling", "", 0)
	kept := f.recorded(t, "cycling", "", 2*time.Hour)
	photo, other := f.photo(t, activity, "", nil), f.photo(t, kept, "", nil)

	files, err := f.h.collectBulkActivityFiles(f.ctx(t), f.h.DB.Pool, f.user, []string{activity})
	if err != nil {
		t.Fatal(err)
	}
	late, err := f.h.ShadowFS.Put(f.ctx(t), shadowfs.PhotoDerivative(f.user, photo.id, "late", "thumb", []byte("late")), bytes.NewBufferString("late"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.DB.DeleteActivities(f.ctx(t), f.user, []string{activity}); err != nil {
		t.Fatal(err)
	}
	if f.h.cleanupBulkActivityFiles(f.ctx(t), f.user, files) {
		t.Fatal("cleanup incomplete")
	}
	photo.files = append(photo.files, late.ID)
	f.wantPhoto(t, "deleted", photo, "")
	f.wantPhoto(t, "kept", other, kept)
}
