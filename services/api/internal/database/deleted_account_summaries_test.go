package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// refreshSummaries does what the counting refresh of the account does for the
// stored numbers, one change at a time, and returns how many it rebuilt.
func (f *effortCountingFixture) refreshSummaries(userID string) (rebuilt int) {
	f.t.Helper()
	for {
		batch, err := f.db.LoadCountingBatch(f.t.Context(), userID, 1)
		if err != nil {
			f.t.Fatal(err)
		}
		if batch.Changes() == 0 {
			return rebuilt
		}
		if len(batch.Summaries)+len(batch.SegmentIDs) != 1 || len(batch.ActivityIDs) != 0 || batch.CurveDue {
			f.t.Fatalf("batch %+v, want one summary or segment", batch)
		}
		for _, summary := range batch.Summaries {
			if err := f.db.RefreshCountingSummary(f.t.Context(), summary); err != nil {
				f.t.Fatal(err)
			}
			rebuilt++
		}
		if err := f.db.FinishCountingBatch(f.t.Context(), batch); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *effortCountingFixture) write(userID, kind, id string, version *string, contentKind, payload string) {
	f.t.Helper()
	if _, err := f.db.CreateTargetUserContent(f.t.Context(), userID, model.CreateTargetUserContentInput{
		SubjectKind: kind, SubjectID: id, TargetVersionID: version, ContentKind: contentKind, Payload: []byte(payload), Visibility: "public",
	}); err != nil {
		f.t.Fatal(err)
	}
}

// The numbers of an object leave out what a deleted account wrote and count it
// again once the account is restored.
func TestSummaryLeavesOutDeletedAccount(t *testing.T) {
	f := newSharedContentFixture(t)
	ctx := t.Context()
	place := createTargetPlaceFixture(t, f.db, f.ownerID, "Test place", "public", nil, `[10,1]`).ID
	for rider, rating := range map[string]string{f.goneID: `{"rating":5}`, f.strangerID: `{"rating":2}`} {
		f.write(rider, "place", place, nil, "comment", `{"text":"Test"}`)
		f.write(rider, "place", place, nil, "rating", rating)
		f.write(rider, "course", f.segmentID, &f.versionID, "comment", `{"text":"Test"}`)
	}
	severity := 4
	state := "closed"
	if _, err := f.db.CreateTargetReport(ctx, f.goneID, model.CreateTargetReportInput{
		SubjectKind: "place", SubjectID: place, ReportType: "closure", Visibility: "public", AttributionMode: "named", Description: "Test",
		ConditionState: &state, ConditionSeverity: &severity, ObservedAt: effortTestStart,
	}); err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO target_activity_observations (overlay_subject_kind, subject_id, user_id, observation_type, source_type, source_id,
			source_occurrence_key, visibility, occurred_at) VALUES ('place', $1, $2, 'visit', 'test_source', $3, 'once', 'public', now())`,
		place, f.goneID, uuid.NewString())
	if err := f.db.RebuildTargetOverlaySummary(ctx, "place", place, nil); err != nil {
		t.Fatal(err)
	}

	type numbers struct {
		comments, ratings, reports, observations, courseComments int
		mean                                                     float64
		closed                                                   bool
	}
	check := func(when string, want numbers) {
		t.Helper()
		summary, err := f.db.GetTargetOverlaySummary(ctx, "place", place, nil)
		if err != nil || summary == nil || summary.PublicRatingMean == nil {
			t.Fatalf("%s: summary %+v, error %v", when, summary, err)
		}
		course, err := f.db.GetTargetOverlaySummary(ctx, "course", f.segmentID, &f.versionID)
		if err != nil || course == nil {
			t.Fatalf("%s: summary %+v, error %v", when, course, err)
		}
		if got := (numbers{summary.PublicCommentCount, summary.PublicRatingCount, summary.PublicOpenReportCount, summary.PublicRecentObservationCount30d,
			course.PublicCommentCount, *summary.PublicRatingMean, summary.CurrentConditionState != nil}); got != want {
			t.Errorf("%s: %+v, want %+v", when, got, want)
		}
	}
	all, without := numbers{2, 2, 1, 1, 2, 3.5, true}, numbers{1, 1, 0, 0, 1, 2, false}
	check("before", all)
	f.deleteAccount(f.goneID)
	if got := f.refreshSummaries(f.goneID); got != 2 {
		t.Errorf("%d summaries rebuilt, want those of the place and the course", got)
	}
	check("deleted", without)
	f.write(f.strangerID, "place", place, nil, "check_in", `{}`)
	check("deleted, with a new text of somebody else", without)
	f.restoreAccount(f.goneID)
	f.refreshSummaries(f.goneID)
	check("restored", all)
}

// The outline and the member counts of a collection follow the account whose
// objects are in it.
func TestCollectionSummaryLeavesOutDeletedAccount(t *testing.T) {
	f := newSharedContentFixture(t)
	collection := createTargetCollectionFixture(t, f.db, f.strangerID, "Own tour", "public", nil)
	publication := publishSearchTestCourse(t, f.db, f.goneID, "Test route", "summary")
	f.exec(`UPDATE segments SET visibility = 'public' WHERE id = $1`, publication.CourseSegmentID)
	for kind, id := range map[string]string{
		"course":            f.drawnCourse("public", nil),
		"place":             createTargetPlaceFixture(t, f.db, f.goneID, "Test place", "public", nil, `[20,1]`).ID,
		"region":            createTargetRegionFixture(t, f.db, f.goneID, "Test region", "public", nil, `[[[30,1],[30.1,1],[30.1,1.1],[30,1]]]`).ID,
		"collection":        createTargetCollectionFixture(t, f.db, f.goneID, "Test tour", "public", nil).ID,
		"route_publication": publication.ID,
	} {
		addTargetCollectionMemberFixture(t, f.db, f.strangerID, collection.ID, kind, id, "member")
	}
	addTargetCollectionMemberFixture(t, f.db, f.strangerID, collection.ID, "place",
		createTargetPlaceFixture(t, f.db, f.strangerID, "Own place", "public", nil, `[10,1]`).ID, "member")
	check := func(when string, wantMembers int, wantEast float64) {
		t.Helper()
		var members int
		var east float64
		if err := f.db.Pool.QueryRow(t.Context(), `SELECT owner_member_count, ST_XMax(bounds) FROM target_collection_summary_projection WHERE collection_id = $1`, collection.ID).
			Scan(&members, &east); err != nil {
			t.Fatal(err)
		}
		if members != wantMembers || east != wantEast {
			t.Errorf("%s: %d members up to longitude %v, want %d up to %v", when, members, east, wantMembers, wantEast)
		}
	}
	check("before", 6, 30.1)
	f.deleteAccount(f.goneID)
	if got := f.refreshSummaries(f.goneID); got != 2 {
		t.Errorf("%d summaries rebuilt, want those of the collection and of its own one", got)
	}
	check("deleted", 1, 10)
	f.restoreAccount(f.goneID)
	f.refreshSummaries(f.goneID)
	check("restored", 6, 30.1)
}

// A rebuild waits for one that is under way, so that neither overwrites the
// other with older numbers.
func TestSummaryRebuildsWaitForEachOther(t *testing.T) {
	f := newSharedContentFixture(t)
	ctx := t.Context()
	place := createTargetPlaceFixture(t, f.db, f.ownerID, "Test place", "public", nil, `[10,1]`).ID
	f.write(f.goneID, "place", place, nil, "comment", `{"text":"Test"}`)

	tx, err := f.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `INSERT INTO target_user_content (overlay_subject_kind, subject_id, user_id, content_kind, payload, visibility)
		VALUES ('place', $1, $2, 'comment', '{"text":"Test"}', 'public')`, place, f.strangerID); err != nil {
		t.Fatal(err)
	}
	if err := rebuildTargetOverlaySummaryTx(ctx, tx, "place", place, nil); err != nil {
		t.Fatal(err)
	}
	f.deleteAccount(f.goneID)
	done := make(chan error, 1)
	go func() { done <- f.db.RefreshCountingSummary(ctx, CountingSummary{Kind: "place", ID: place}) }()
	select {
	case err := <-done:
		t.Fatalf("the rebuild did not wait, error %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	summary, err := f.db.GetTargetOverlaySummary(ctx, "place", place, nil)
	if err != nil || summary == nil || summary.PublicCommentCount != 1 {
		t.Errorf("summary %+v, error %v; want the comment of the other account only", summary, err)
	}
}

// Only administrators see the collection of a deleted account, with all its
// members and its outline.
func TestCollectionOfDeletedAccountKeepsItsNumbers(t *testing.T) {
	f := newSharedContentFixture(t)
	ctx := t.Context()
	otherGone := f.user()
	collection := createTargetCollectionFixture(t, f.db, f.goneID, "Test tour", "public", nil)
	for owner, at := range map[string]string{f.goneID: `[10,1]`, f.strangerID: `[20,1]`, otherGone: `[30,1]`} {
		addTargetCollectionMemberFixture(t, f.db, f.goneID, collection.ID, "place", createTargetPlaceFixture(t, f.db, owner, "Test place", "public", nil, at).ID, "member")
	}
	check := func(when string, wantStored int, wantEast float64) {
		t.Helper()
		var stored int
		var east float64
		if err := f.db.Pool.QueryRow(ctx, `SELECT owner_member_count, ST_XMax(bounds) FROM target_collection_summary_projection WHERE collection_id = $1`, collection.ID).
			Scan(&stored, &east); err != nil {
			t.Fatal(err)
		}
		if stored != wantStored || east != wantEast {
			t.Errorf("%s: %d members up to longitude %v, want %d up to %v", when, stored, east, wantStored, wantEast)
		}
		list, err := f.db.ListTargetCollections(ctx, model.ListTargetCollectionsParams{UserID: f.admin.userID, IsAdmin: true, Limit: 1000})
		if err != nil {
			t.Fatal(err)
		}
		detail, err := f.db.GetTargetCollectionWithAccess(ctx, f.admin.userID, collection.ID, nil, true, true)
		if err != nil {
			t.Fatal(err)
		}
		if got := findTargetCollectionSummary(t, list, collection.ID).OwnerMemberCount; got != 3 || len(detail.Members) != 3 {
			t.Errorf("%s: administrator sees %d members in the list and %d on the page, want 3", when, got, len(detail.Members))
		}
	}
	check("before", 3, 30)
	f.deleteAccount(otherGone)
	f.refreshSummaries(otherGone)
	check("account of a member deleted", 2, 20)
	f.deleteAccount(f.goneID)
	f.refreshSummaries(f.goneID)
	check("both deleted", 3, 30)
	f.restoreAccount(f.goneID)
	f.refreshSummaries(f.goneID)
	check("collection restored", 2, 20)
}

// Several changes of a collection at the same time are all counted, whichever is
// stored last.
func TestCollectionSummaryRebuildsWaitForEachOther(t *testing.T) {
	f := newSharedContentFixture(t)
	ctx := t.Context()
	collection := createTargetCollectionFixture(t, f.db, f.strangerID, "Own tour", "public", nil)
	add := func(at string) (pgx.Tx, error) {
		place := createTargetPlaceFixture(t, f.db, f.strangerID, "Own place", "public", nil, at).ID
		tx, err := f.db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		_, err = tx.Exec(ctx, `INSERT INTO target_collection_members (collection_id, member_kind, member_id, binding_mode, membership_visibility, origin_key, role, added_by)
			VALUES ($1, 'place', $2, 'live_current', 'inherit_collection', 'manual', 'member', $3)`, collection.ID, place, f.strangerID)
		return tx, err
	}
	first, err := add(`[10,1]`)
	if err != nil {
		t.Fatal(err)
	}
	if err := rebuildTargetCollectionSummaryTx(ctx, first, collection.ID); err != nil {
		t.Fatal(err)
	}
	type rebuild struct {
		tx  pgx.Tx
		err error
	}
	rebuilt := make(chan rebuild, 2)
	for _, at := range []string{`[20,1]`, `[30,1]`} {
		tx, err := add(at)
		if err != nil {
			t.Fatal(err)
		}
		go func() { rebuilt <- rebuild{tx, rebuildTargetCollectionSummaryTx(ctx, tx, collection.ID)} }()
	}
	next := first
	for range 2 {
		select {
		case r := <-rebuilt:
			t.Fatalf("a rebuild did not wait, error %v", r.err)
		case <-time.After(300 * time.Millisecond):
		}
		if err := next.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		r := <-rebuilt
		if r.err != nil {
			t.Fatal(r.err)
		}
		next = r.tx
	}
	if err := next.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var members int
	if err := f.db.Pool.QueryRow(ctx, `SELECT owner_member_count FROM target_collection_summary_projection WHERE collection_id = $1`, collection.ID).Scan(&members); err != nil || members != 3 {
		t.Errorf("%d members, error %v; want all three", members, err)
	}
}

// A change of the collection holds its row before it rebuilds the summary. A
// rebuild by somebody else must not hold the summary and wait for the row.
func TestCollectionSummaryRebuildTakesTheRowFirst(t *testing.T) {
	f := newSharedContentFixture(t)
	ctx := t.Context()
	collection := createTargetCollectionFixture(t, f.db, f.strangerID, "Own tour", "public", nil)
	tx, err := f.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `SELECT FROM target_collections WHERE id = $1 FOR UPDATE`, collection.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- f.db.RefreshCountingSummary(ctx, CountingSummary{Kind: collectionMembersSummary, ID: collection.ID})
	}()
	select {
	case err := <-done:
		t.Fatalf("the rebuild did not wait, error %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := rebuildTargetCollectionSummaryTx(ctx, tx, collection.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// The purge of an account rebuilds the numbers of every collection that loses
// something with it, and neither changes nor waits for any other.
func TestPurgeRebuildsOnlyTheCollectionsItChanges(t *testing.T) {
	f := newSharedContentFixture(t)
	ctx := t.Context()
	publication := publishSearchTestCourse(t, f.db, f.goneID, "Test route", "purge")
	f.exec(`UPDATE segments SET visibility = 'public' WHERE id = $1`, publication.CourseSegmentID)
	ownPlace := createTargetPlaceFixture(t, f.db, f.strangerID, "Own place", "public", nil, `[10,1]`).ID
	collections := map[string]string{}
	collection := func(name string) string {
		id := createTargetCollectionFixture(t, f.db, f.strangerID, "Tour with "+name, "public", nil).ID
		addTargetCollectionMemberFixture(t, f.db, f.strangerID, id, "place", ownPlace, "member")
		collections[name] = id
		return id
	}
	for kind, id := range map[string]string{
		"course":            f.drawnCourse("public", nil),
		"place":             createTargetPlaceFixture(t, f.db, f.goneID, "Test place", "public", nil, `[20,1]`).ID,
		"region":            createTargetRegionFixture(t, f.db, f.goneID, "Test region", "public", nil, `[[[30,1],[30.1,1],[30.1,1.1],[30,1]]]`).ID,
		"collection":        createTargetCollectionFixture(t, f.db, f.goneID, "Test tour", "public", nil).ID,
		"route_publication": publication.ID,
	} {
		addTargetCollectionMemberFixture(t, f.db, f.strangerID, collection(kind), kind, id, "member")
	}
	f.exec(`INSERT INTO target_collection_members (collection_id, member_kind, member_ref, binding_mode, membership_visibility, origin_key, role, added_by)
		VALUES ($1, 'external_ref', 'test:entry', 'external_ref', 'inherit_collection', 'manual', 'member', $2)`, collection("an entry added by the account"), f.goneID)
	f.exec(`UPDATE target_collections SET visibility = 'shared', access_scope_id = $2 WHERE id = $1`, collection("access through the account"), f.scopeID)
	for _, id := range collections {
		if err := pgx.BeginFunc(ctx, f.db.Pool, func(tx pgx.Tx) error { return rebuildTargetCollectionSummaryTx(ctx, tx, id) }); err != nil {
			t.Fatal(err)
		}
	}
	untouched := collection("nothing of the account")
	delete(collections, "nothing of the account")
	f.exec(`UPDATE target_collection_summary_projection SET owner_member_count = 77 WHERE collection_id = $1`, untouched)

	f.exec(`UPDATE users SET deleted_at = now() - interval '31 days', is_active = false WHERE id = $1`, f.goneID)
	editing, err := f.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer editing.Rollback(context.Background()) //nolint:errcheck
	if _, err := editing.Exec(ctx, `SELECT FROM target_collections WHERE id = $1 FOR UPDATE`, untouched); err != nil {
		t.Fatal(err)
	}
	limited, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := f.db.DeleteUserData(limited, f.goneID, nil); err != nil {
		t.Fatal(err)
	}

	stored := func(id string) (members int, visibility string, east float64) {
		t.Helper()
		if err := f.db.Pool.QueryRow(ctx, `SELECT owner_member_count, visibility, ST_XMax(bounds) FROM target_collection_summary_projection WHERE collection_id = $1`, id).
			Scan(&members, &visibility, &east); err != nil {
			t.Fatal(err)
		}
		return members, visibility, east
	}
	for name, id := range collections {
		wantVisibility := "public"
		if name == "access through the account" {
			wantVisibility = "private"
		}
		if members, visibility, east := stored(id); members != 1 || visibility != wantVisibility || east != 10 {
			t.Errorf("collection with %s: %d members, %s, up to longitude %v; want its own place only, %s", name, members, visibility, east, wantVisibility)
		}
	}
	if members, _, _ := stored(untouched); members != 77 {
		t.Errorf("collection with nothing of the account was rebuilt: %d members", members)
	}
}

// A rebuild that is under way when the last access is revoked read the
// collection as shared. The stored row must not stay like that.
func TestRevokedScopeReachesTheSummaryDuringARebuild(t *testing.T) {
	f := newSharedContentFixture(t)
	ctx := t.Context()
	collection := createTargetCollectionFixture(t, f.db, f.goneID, "Test tour", "shared", &f.scopeID)
	tx, err := f.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if err := rebuildTargetCollectionSummaryTx(ctx, tx, collection.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- pgx.BeginFunc(ctx, f.db.Pool, func(tx pgx.Tx) error { return f.db.demoteSharedObjectsForScopeTx(ctx, tx, f.scopeID) })
	}()
	select {
	case err := <-done:
		t.Fatalf("the revocation did not wait, error %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var visibility string
	var scope *string
	if err := f.db.Pool.QueryRow(ctx, `SELECT visibility, access_scope_id::text FROM target_collection_summary_projection WHERE collection_id = $1`, collection.ID).
		Scan(&visibility, &scope); err != nil || visibility != "private" || scope != nil {
		t.Errorf("stored as %s with scope %v, error %v; want private", visibility, scope, err)
	}
}
