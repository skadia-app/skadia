package database

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (f *effortCountingFixture) deleteAccount(userID string) {
	f.t.Helper()
	f.exec(`UPDATE users SET deleted_at = now(), is_active = false WHERE id = $1`, userID)
}

func (f *effortCountingFixture) restoreAccount(userID string) {
	f.t.Helper()
	f.exec(`UPDATE users SET deleted_at = NULL, is_active = true WHERE id = $1`, userID)
}

// refreshRanks does what the counting refresh of the account does for ranks and
// returns the segments it covered.
func (f *effortCountingFixture) refreshRanks(userID string) []string {
	f.t.Helper()
	batch, err := f.db.LoadCountingBatch(f.t.Context(), userID, 1000)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, id := range batch.SegmentIDs {
		if err := f.db.UpdateSegmentEffortRanks(f.t.Context(), id); err != nil {
			f.t.Fatal(err)
		}
	}
	if err := f.db.FinishCountingBatch(f.t.Context(), batch); err != nil {
		f.t.Fatal(err)
	}
	return batch.SegmentIDs
}

type storedEffortRank struct {
	rank         int
	record       bool
	personalRank int
	best         bool
}

func (f *effortCountingFixture) stored(effortID string) (s storedEffortRank) {
	f.t.Helper()
	if err := f.db.Pool.QueryRow(f.t.Context(), `
		SELECT COALESCE(rank_overall, 0), is_segment_record, COALESCE(personal_rank, 0), is_personal_best
		FROM segment_efforts WHERE id = $1`, effortID).Scan(&s.rank, &s.record, &s.personalRank, &s.best); err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f *effortCountingFixture) wantStored(when string, want map[string]storedEffortRank) {
	f.t.Helper()
	for id, w := range want {
		if got := f.stored(id); got != w {
			f.t.Errorf("%s: stored %+v, want %+v", when, got, w)
		}
	}
}

// A deleted account disappears from the leaderboard at once, and the stored
// ranks, the record and the counts follow with the refresh. Restoring the
// account brings everything back. The ranks among its own efforts stay.
func TestDeletedAccountLeavesTheLeaderboard(t *testing.T) {
	f := newEffortCountingFixture(t)
	fastID, middleID, slowID := f.user(), f.user(), f.user()
	fast := f.activity(fastID, "public", effortTestStart)
	middle := f.activity(middleID, "public", effortTestStart)
	slow := f.activity(slowID, "public", effortTestStart)
	fastEffort := f.effort(fast, effortTestStart, 60)
	middleEffort := f.effort(middle, effortTestStart, 70)
	slowEffort := f.effort(slow, effortTestStart, 80)
	f.rank()
	f.observe()
	all := map[string]storedEffortRank{
		fastEffort: {1, true, 1, true}, middleEffort: {2, false, 1, true}, slowEffort: {3, false, 1, true},
	}
	f.wantLeaderboard("before", fast, middle, slow)
	f.wantStored("before", all)

	f.deleteAccount(fastID)
	f.wantLeaderboard("fastest deleted", middle, slow)
	own, err := f.db.GetSegmentLeaderboard(t.Context(), f.segmentID, "", nil, "", slowID)
	if err != nil || len(own) != 1 || own[0].RankOverall == nil || *own[0].RankOverall != 2 {
		t.Fatalf("own efforts %+v, error %v; want rank 2", own, err)
	}
	if got := f.refreshRanks(fastID); !slices.Equal(got, []string{f.segmentID}) {
		t.Fatalf("refreshed segments %v, want %s", got, f.segmentID)
	}
	f.wantStored("fastest deleted", map[string]storedEffortRank{
		fastEffort: {0, false, 1, true}, middleEffort: {1, true, 1, true}, slowEffort: {2, false, 1, true},
	})
	f.wantCounts(f.ownerID, 2, 2, 0)
	f.wantCounts(slowID, 2, 2, 1)

	f.restoreAccount(fastID)
	f.wantLeaderboard("restored", fast, middle, slow)
	f.refreshRanks(fastID)
	f.wantStored("restored", all)
	f.wantCounts(f.ownerID, 3, 3, 0)

	// No gap in the middle.
	f.deleteAccount(middleID)
	f.wantLeaderboard("middle deleted", fast, slow)
	f.refreshRanks(middleID)
	f.wantStored("middle deleted", map[string]storedEffortRank{
		fastEffort: {1, true, 1, true}, middleEffort: {0, false, 1, true}, slowEffort: {2, false, 1, true},
	})
	f.wantCounts(f.ownerID, 2, 2, 0)
}

// An effort that is stored and ranked while the account is being marked still
// counts it in. The refresh has to cover its segment, too.
func TestEffortStoredWhileTheAccountIsDeleted(t *testing.T) {
	f := newEffortCountingFixture(t)
	goneID, riderID := f.user(), f.user()
	stays := f.effort(f.activity(riderID, "public", effortTestStart), effortTestStart, 70)
	gone := f.activity(goneID, "public", effortTestStart)

	tx, err := f.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := tx.Exec(t.Context(), `UPDATE users SET deleted_at = now() WHERE id = $1`, goneID); err != nil {
		t.Fatal(err)
	}
	f.effort(gone, effortTestStart, 60)
	f.rank()
	f.wantStored("before the commit", map[string]storedEffortRank{stays: {2, false, 1, true}})
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	if got := f.refreshRanks(goneID); !slices.Equal(got, []string{f.segmentID}) {
		t.Fatalf("refreshed segments %v, want %s", got, f.segmentID)
	}
	f.wantStored("after the refresh", map[string]storedEffortRank{stays: {1, true, 1, true}})
	f.wantCounts(f.ownerID, 1, 1, 0)
}

// The segments of an account are worked through in batches, and its training
// load curve is not due.
func TestAccountChangeIsSplitIntoBatches(t *testing.T) {
	f := newEffortCountingFixture(t)
	goneID := f.user()
	want := []string{f.segmentID}
	f.effort(f.activity(goneID, "public", effortTestStart), effortTestStart, 60)
	for range 2 {
		segmentID, versionID := f.segment()
		f.effortOn(segmentID, versionID, f.activity(goneID, "public", effortTestStart), effortTestStart, 60)
		want = append(want, segmentID)
	}
	f.deleteAccount(goneID)
	var got []string
	for {
		batch, err := f.db.LoadCountingBatch(t.Context(), goneID, 1)
		if err != nil {
			t.Fatal(err)
		}
		if batch.Changes() == 0 {
			break
		}
		if len(batch.SegmentIDs) != 1 || len(batch.ActivityIDs) != 0 || batch.CurveDue {
			t.Fatalf("batch %+v, want one segment only", batch)
		}
		got = append(got, batch.SegmentIDs...)
		if err := f.db.FinishCountingBatch(t.Context(), batch); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(sortedIDs(got...), sortedIDs(want...)) {
		t.Errorf("segments %v, want %v", got, want)
	}
}

// The server may read the ridden segments by skipping through an index. It
// cannot do that for every form of the statement and then reports an error. The
// settings make it choose that plan for few efforts, as it does for many.
func TestAccountChangeSkipsThroughEfforts(t *testing.T) {
	f := newEffortCountingFixture(t)
	goneID := f.user()
	activityID := f.activity(goneID, "public", effortTestStart)
	for n := range 100 {
		f.effort(activityID, effortTestStart.AddDate(0, 0, 7*(n%5)).Add(time.Duration(n)*time.Minute), 60)
	}
	f.exec(`ANALYZE segment_efforts`)
	cfg := f.db.Pool.Config()
	maps.Copy(cfg.ConnConfig.RuntimeParams, map[string]string{
		"plan_cache_mode": "force_generic_plan", "enable_hashagg": "off",
		"cpu_tuple_cost": "1", "cpu_index_tuple_cost": "1",
	})
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	f.deleteAccount(goneID)
	batch, err := (&DB{Pool: pool}).LoadCountingBatch(t.Context(), goneID, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(batch.SegmentIDs, f.segmentID) {
		t.Errorf("segments %v lack %s", batch.SegmentIDs, f.segmentID)
	}
}

// Every kind of leaderboard leaves the account out, also for checkpoint courses.
func TestDeletedAccountInLeaderboardScopes(t *testing.T) {
	f := newEffortCountingFixture(t)
	goneID, riderID := f.user(), f.user()
	gone := f.activity(goneID, "public", effortTestStart)
	stays := f.activity(riderID, "public", effortTestStart)
	f.effort(gone, effortTestStart, 60)
	f.effort(stays, effortTestStart, 70)
	f.deleteAccount(goneID)
	var groupID string
	if err := f.db.Pool.QueryRow(t.Context(), `
		SELECT group_id FROM segment_leaderboard_equivalence_group_versions WHERE segment_version_id = $1 AND retired_at IS NULL`, f.versionID).
		Scan(&groupID); err != nil {
		t.Fatal(err)
	}
	check := func(what string, q model.SegmentLeaderboardQuery) {
		t.Helper()
		q.SegmentID = f.segmentID
		efforts, err := f.db.GetSegmentLeaderboardWithQuery(t.Context(), q)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if len(efforts) != 1 || efforts[0].ActivityID != stays || efforts[0].RankOverall == nil || *efforts[0].RankOverall != 1 || !efforts[0].IsSegmentRecord {
			t.Errorf("%s: %+v, want only the other rider on rank 1", what, efforts)
		}
	}
	check("current version", model.SegmentLeaderboardQuery{})
	check("version", model.SegmentLeaderboardQuery{Scope: "version", VersionID: f.versionID})
	check("group", model.SegmentLeaderboardQuery{Scope: "equivalence_group", LeaderboardEquivalenceGroupID: groupID})
	check("sport", model.SegmentLeaderboardQuery{Scope: "sport_overall", SportType: "cycling"})
	check("not electric", model.SegmentLeaderboardQuery{ElectricMode: "exclude_electric"})

	f.exec(`UPDATE segments SET course_kind = 'checkpoint_sequence' WHERE id = $1`, f.segmentID)
	f.exec(`UPDATE segment_efforts SET leaderboard_contract_key = 'checkpoint_sequence_v1', matching_contract_key = 'checkpoint_sequence_v1',
		leaderboard_version_policy_key = 'checkpoint_sequence_current_version' WHERE segment_id = $1`, f.segmentID)
	query, args := segmentLeaderboardScope{versionID: f.versionID}.leaderboardSQL(model.SegmentLeaderboardQuery{SegmentID: f.segmentID})
	var riders []string
	if err := f.db.Pool.QueryRow(t.Context(), `SELECT array_agg(user_id::text) FROM (`+query+`) shown`, args...).Scan(&riders); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(riders, []string{riderID}) {
		t.Errorf("checkpoint course: riders %v, want %s", riders, riderID)
	}
}

// The list is cut after the deleted accounts are left out, not before.
func TestDeletedAccountDoesNotShortenTheLeaderboard(t *testing.T) {
	f := newEffortCountingFixture(t)
	goneID, riderID := f.user(), f.user()
	var gone []string
	for i := range 105 {
		start := effortTestStart.Add(time.Duration(i) * time.Hour)
		if i < 5 {
			id := f.activity(goneID, "public", start)
			f.effort(id, start, 60)
			gone = append(gone, id)
		}
		f.effort(f.activity(riderID, "public", start), start, 70+i)
	}
	f.deleteAccount(goneID)
	got := f.leaderboard()
	if len(got) != 100 || slices.ContainsFunc(got, func(id string) bool { return slices.Contains(gone, id) }) {
		t.Errorf("%d efforts, want 100 of the other rider: %v", len(got), got)
	}
}

// Another rider's best places move up with the refresh.
func TestDeletedAccountInGlobalTop(t *testing.T) {
	f := newEffortCountingFixture(t)
	goneID, fastID, riderID := f.user(), f.user(), f.user()
	for i := range 10 {
		userID := fastID
		if i == 4 {
			userID = goneID
		}
		start := effortTestStart.Add(time.Duration(i) * time.Hour)
		f.effort(f.activity(userID, "public", start), start, 60+i)
	}
	f.effort(f.activity(riderID, "public", effortTestStart), effortTestStart, 100)
	f.rank()
	top := func() []GlobalTopSegmentEffort {
		t.Helper()
		efforts, err := f.db.GetUserGlobalTopSegmentEfforts(t.Context(), riderID)
		if err != nil {
			t.Fatal(err)
		}
		return efforts
	}
	if got := top(); len(got) != 0 {
		t.Fatalf("rank 11 is among the top: %+v", got)
	}
	f.deleteAccount(goneID)
	f.refreshRanks(goneID)
	if got := top(); len(got) != 1 || *got[0].RankOverall != 10 || got[0].AthleteCount != 2 {
		t.Errorf("top = %+v, want rank 10 among 2 athletes", got)
	}
}

// Nobody else rode the segment: its counts drop to zero.
func TestDeletedAccountWasTheOnlyRider(t *testing.T) {
	f := newEffortCountingFixture(t)
	goneID := f.user()
	f.effort(f.activity(goneID, "public", effortTestStart), effortTestStart, 60)
	f.rank()
	f.wantCounts(f.ownerID, 1, 1, 0)
	f.deleteAccount(goneID)
	f.refreshRanks(goneID)
	f.wantCounts(f.ownerID, 0, 0, 0)
	f.restoreAccount(goneID)
	f.refreshRanks(goneID)
	f.wantCounts(f.ownerID, 1, 1, 0)
}

// Several recordings of a ride and a private zone do not bring the account back.
func TestDeletedAccountWithRecordingsAndZones(t *testing.T) {
	f := newEffortCountingFixture(t)
	goneID, riderID := f.user(), f.user()
	primary := f.ride(goneID, effortTestStart, effortOnCourse)
	secondary := f.ride(goneID, effortTestStart, effortOnCourse)
	f.group(goneID, primary, secondary)
	f.effort(primary, effortTestStart, 60)
	f.effort(secondary, effortTestStart, 60)
	stays := f.ride(riderID, effortTestStart, effortOnCourse)
	f.effort(stays, effortTestStart, 70)
	f.rank()
	f.observe()
	f.wantCounts(f.ownerID, 2, 2, 0)

	f.newZone(goneID, 1, 11, 100)
	f.deleteAccount(goneID)
	f.wantLeaderboard("while the zone is checked", stays)
	f.runChecks(goneID)
	f.wantLeaderboard("after the check", stays)
	f.refreshRanks(goneID)
	f.wantCounts(f.ownerID, 1, 1, 0)
}

// Nobody sees observations of a deleted account, whatever their source.
func TestObservationsOfDeletedAccount(t *testing.T) {
	f := newEffortCountingFixture(t)
	goneID, riderID, adminID := f.user(), f.user(), f.user()
	gone := f.activity(goneID, "public", effortTestStart)
	stays := f.activity(riderID, "public", effortTestStart)
	f.effort(gone, effortTestStart, 60)
	f.effort(stays, effortTestStart, 70)
	f.observe()
	for _, activityID := range []string{gone, stays} {
		f.exec(`INSERT INTO target_activity_observations (overlay_subject_kind, subject_id, target_version_id, activity_id, user_id,
				observation_type, source_type, source_id, source_occurrence_key, visibility, occurred_at)
			SELECT 'course', $1, $2, id, user_id, 'visit', 'test_source', id::text, 'once', 'public', started_at FROM activities WHERE id = $3`,
			f.segmentID, f.versionID, activityID)
	}
	views := []struct {
		name, viewer string
		admin        bool
	}{{"anonymous", "", false}, {"rider", riderID, false}, {"admin", adminID, true}}
	want := func(when string, activityIDs ...string) {
		t.Helper()
		for _, v := range views {
			if got := f.observations(v.viewer, v.admin); !slices.Equal(got, sortedIDs(slices.Clone(activityIDs)...)) {
				t.Errorf("%s, %s: observations of %v, want %v", when, v.name, got, activityIDs)
			}
		}
	}
	want("before", gone, gone, stays, stays)
	f.deleteAccount(goneID)
	want("deleted", stays, stays)
	f.restoreAccount(goneID)
	want("restored", gone, gone, stays, stays)
}

// effortReaderClass says whose efforts a reader of segment_efforts returns.
type effortReaderClass string

const (
	// effortsOfOthers can reach somebody else, also as a rank or a number. The
	// function has to apply the rule for deleted accounts.
	effortsOfOthers effortReaderClass = "others"
	// effortsOwn are limited to one account or one of its activities.
	effortsOwn effortReaderClass = "own"
	// effortsUpkeep decide what to compute, store or delete. No response
	// contains them.
	effortsUpkeep effortReaderClass = "upkeep"
)

// effortReaders lists every function outside internal/migrate whose SQL reads
// segment_efforts. Keys are "<path relative to services/api>:<function>".
var effortReaders = map[string]effortReaderClass{
	"internal/database/segments_leaderboard.go:UpdateSegmentEffortRanksTx":             effortsOfOthers,
	"internal/database/segments_leaderboard.go:leaderboardSQL":                         effortsOfOthers,
	"internal/database/segments_detail.go:leaderboardSportsSQL":                        effortsOfOthers,
	"internal/database/target_overlays.go:observedEffortSQL":                           effortsOfOthers,
	"internal/database/lift_stats_db.go:recomputeLiftStatsTx":                          effortsOwn,
	"internal/database/rule_input_batch.go:getRuleSegmentEfforts":                      effortsOwn,
	"internal/database/rule_preview.go:LegacyRuleEfforts":                              effortsOwn,
	"internal/database/segment_effort_counting.go:CountedEffortsOfUserSQL":             effortsOwn,
	"internal/database/segment_effort_counting.go:ownEffortCountsSQL":                  effortsOwn,
	"internal/database/segments_effort_reads.go:GetActivitySegmentEffortHistory":       effortsOwn,
	"internal/database/segments_effort_reads.go:GetActivitySegmentEfforts":             effortsOwn,
	"internal/database/segments_effort_reads.go:GetSegmentPerformances":                effortsOwn,
	"internal/database/segments_effort_reads.go:GetUserGlobalTopSegmentEfforts":        effortsOwn,
	"internal/database/segments_effort_reads.go:GetUserSegmentPRs":                     effortsOwn,
	"internal/database/counting_refresh.go:LoadCountingBatch":                          effortsUpkeep,
	"internal/database/counting_refresh.go:expandAccountChanges":                       effortsUpkeep,
	"internal/database/enrichment_results_db.go:clearHiddenLiftsTx":                    effortsUpkeep,
	"internal/database/segment_effort_zones.go:enqueueEffortZoneChecksTx":              effortsUpkeep,
	"internal/database/segment_effort_zones.go:markEffortsInZonesTx":                   effortsUpkeep,
	"internal/database/segment_recalculation.go:seedSegmentRecalculationActivitiesSQL": effortsUpkeep,
	"internal/database/segments_effort_writes.go:affectedSegmentIDs":                   effortsUpkeep,
	"internal/database/segments_effort_writes.go:ImportedLiftSegmentIDs":               effortsUpkeep,
	"internal/database/segments_effort_writes.go:lockCurrentEffortsTx":                 effortsUpkeep,
	"internal/database/target_overlays.go:RebuildTargetObservationsFromSegmentEfforts": effortsUpkeep,
	"internal/database/target_overlays.go:addSegmentEffortObservations":                effortsUpkeep,
	"internal/enrichment/lift_enrich.go:clearStreamLifts":                              effortsUpkeep,
	"internal/enrichment/lift_enrich.go:lookupCanonicalSegmentEffortIDTx":              effortsUpkeep,
}

var (
	effortReadRe   = tableReadRe("segment_efforts")
	effortRuleFunc = map[string]bool{"effortCountsPubliclySQL": true, "AccountNotDeletedSQL": true}
)

// tableReadRe finds reads of the tables. The first group is set for a DELETE.
func tableReadRe(tables ...string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(\bdelete\s+)?\b(?:from|join|using)\s+(?:public\.)?"?(?:` + strings.Join(tables, "|") + `)\b`)
}

// tableReadersIn returns the functions of a source file whose SQL matches
// readRe, and whether each calls one of the functions that contain the rule
// for deleted accounts. SQL in a constant or variable counts under its name.
func tableReadersIn(t *testing.T, name string, src any, readRe *regexp.Regexp, ruleFunc map[string]bool) map[string]bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	readers := map[string]bool{}
	inspect := func(name string, node ast.Node) {
		var reads, rule bool
		ast.Inspect(node, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				switch f := x.Fun.(type) {
				case *ast.Ident:
					rule = rule || ruleFunc[f.Name]
				case *ast.SelectorExpr:
					rule = rule || ruleFunc[f.Sel.Name]
				}
			case *ast.BasicLit:
				if x.Kind != token.STRING {
					break
				}
				sql, err := strconv.Unquote(x.Value)
				if err != nil {
					t.Fatal(err)
				}
				for _, m := range readRe.FindAllStringSubmatch(sql, -1) {
					reads = reads || m[1] == ""
				}
			}
			return true
		})
		if reads {
			readers[name] = rule
		}
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			inspect(d.Name.Name, d)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if v, ok := spec.(*ast.ValueSpec); ok {
					inspect(v.Names[0].Name, v)
				}
			}
		}
	}
	return readers
}

// A new query that reads segment efforts has to say whose they are. One that
// shows efforts of others, or counts or ranks them, needs the rule for deleted
// accounts, which effortCountsPubliclySQL contains. The test looks at whole
// functions: in one with several queries it does not see that one lacks the
// rule.
func TestEveryReaderOfSegmentEffortsIsClassified(t *testing.T) {
	found := map[string]bool{}
	forEachTableReader(t, effortReadRe, effortRuleFunc, func(key string, rule bool) {
		found[key] = true
		switch class, ok := effortReaders[key]; {
		case !ok:
			t.Errorf("%s reads segment_efforts; add it to effortReaders", key)
		case class == effortsOfOthers && !rule:
			t.Errorf("%s shows efforts of others without effortCountsPubliclySQL or AccountNotDeletedSQL", key)
		}
	})
	for key := range effortReaders {
		if !found[key] {
			t.Errorf("%s no longer reads segment_efforts; remove it from effortReaders", key)
		}
	}
}

// forEachTableReader calls fn for every function outside internal/migrate that
// tableReadersIn finds. Keys are "<path relative to services/api>:<function>".
func forEachTableReader(t *testing.T, readRe *regexp.Regexp, ruleFunc map[string]bool, fn func(key string, rule bool)) {
	t.Helper()
	root := filepath.Join("..", "..")
	if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || d.Name() == "migrate" || isTestOnlyDir(root, path) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for reader, rule := range tableReadersIn(t, path, nil, readRe, ruleFunc) {
			fn(filepath.ToSlash(rel)+":"+reader, rule)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEffortReaderScanner(t *testing.T) {
	got := tableReadersIn(t, "x.go", "package x\n"+
		"const list = `SELECT 1 FROM segment_efforts se`\n"+
		"func ruled() string { return `SELECT 1 FROM a JOIN public.segment_efforts se ON ` + effortCountsPubliclySQL(`se`, `a`) }\n"+
		"func plain() string { return \"SELECT 1 FROM segment_efforts\" }\n"+
		"func removes() string { return `DELETE FROM segment_efforts` }\n"+
		"func other() string { return `SELECT 1 FROM segments` }\n"+
		"func elsewhere() string { return `SELECT 1 FROM segment_efforts` + database.effortCountsPubliclySQL(`se`, `a`) }\n",
		effortReadRe, effortRuleFunc)
	if len(got) != 4 || !got["ruled"] || !got["elsewhere"] || got["plain"] || got["list"] {
		t.Errorf("readers = %v", got)
	}
}
