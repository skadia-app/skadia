package database

import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	calculatedCountRe = regexp.MustCompile(`(?i)\bAS\s+activity_count\b`)
	tagsTableRe       = regexp.MustCompile(`(?i)(?:\b(?:FROM|JOIN|UPDATE|INTO|USING)\s+|\bFROM\s+(?:[\w.]+(?:\s+(?:AS\s+)?\w+)?\s*,\s*)+)(?:ONLY\s+)?(?:public\.)?tags\b(?:\s+(?:AS\s+)?(\w+))?`)
	tagCounterRe      = regexp.MustCompile(`(?i)(?:\b(\w+)\.)?\bactivity_count\b`)
)

// usesTagCounter reports whether a query reads or writes the unused column
// tags.activity_count. A calculated number may have the same name.
func usesTagCounter(sql string) bool {
	names := []string{"", "tags"}
	tables := tagsTableRe.FindAllStringSubmatch(sql, -1)
	if tables == nil {
		return false
	}
	for _, m := range tables {
		names = append(names, m[1])
	}
	for _, m := range tagCounterRe.FindAllStringSubmatch(calculatedCountRe.ReplaceAllString(sql, ""), -1) {
		if slices.Contains(names, m[1]) {
			return true
		}
	}
	return false
}

// TestTagCounterIsUnused keeps queries from using tags.activity_count, which is
// not maintained. The number of activities comes from TagActivityCountsSQL.
func TestTagCounterIsUnused(t *testing.T) {
	// The scan does not see the columns of a list that is inserted into a query.
	if strings.Contains(tagSelectCols, "activity_count") {
		t.Error("tagSelectCols has the unmaintained column activity_count")
	}
	forEachQuery(t, func(key, sql string) {
		if usesTagCounter(sql) {
			t.Errorf("%s uses the unmaintained column tags.activity_count: calculate the number with TagActivityCountsSQL, and write its alias before the name", key)
		}
	})
	for sql, want := range map[string]bool{
		`SELECT id, activity_count FROM tags WHERE user_id = $1`:                                                                              true,
		`SELECT t.id, t.activity_count FROM public.tags AS t`:                                                                                 true,
		`SELECT a.id FROM activities a JOIN activity_tags l ON l.activity_id = a.id JOIN tags t ON t.id = l.tag_id ORDER BY t.activity_count`: true,
		`SELECT id FROM tags ORDER BY tags.activity_count DESC`:                                                                               true,
		`UPDATE tags SET activity_count = activity_count + 1 WHERE id = $1`:                                                                   true,
		`INSERT INTO tags (user_id, name, activity_count) VALUES ($1, $2, 0)`:                                                                 true,
		`SELECT a.id, t.activity_count FROM activities a, tags t`:                                                                             true,
		`DELETE FROM activity_tags l USING tags t WHERE t.activity_count = 0`:                                                                 true,
		`SELECT id, tags FROM activities`:                                                                                                     false,
		`SELECT sport_type, tags, count(*) AS activity_count FROM activities GROUP BY 1, 2 ORDER BY activity_count DESC`:                      false,
		`SELECT t.id, counts.activity_count FROM tags t LEFT JOIN counts ON counts.tag_id = t.id`:                                             false,
		`SELECT t.id, count(l.activity_id) AS activity_count FROM tags t JOIN activity_tags l ON l.tag_id = t.id`:                             false,
		`SELECT tag_id, activity_count FROM counts`:                                                                                           false,
	} {
		if got := usesTagCounter(sql); got != want {
			t.Errorf("match = %v, want %v: %s", got, want, sql)
		}
	}
	file, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\nvar q = `SELECT activity_count ` + `FROM tags`", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(joinedStrings(file.Decls[0]), usesTagCounter) {
		t.Error("a query in two parts is not found")
	}
}

// TestTagWritesLeaveTheCounterAlone runs the ways to change the tags of an
// activity and finds the column tags.activity_count as it was.
func TestTagWritesLeaveTheCounterAlone(t *testing.T) {
	db, userID := newTagLifecycleTestEnv(t)
	ctx := t.Context()
	activity := insertTagLifecycleActivity(t, db, userID, "cycling")
	if err := db.SeedSystemDefaults(ctx, userID); err != nil {
		t.Fatal(err)
	}
	// Rebuilds the modifier tags, which creates all four.
	if err := db.WithSystemModifierTagSyncSuspended(ctx, "test", []string{activity}, func(context.Context, pgx.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	indoor := mustSystemTagID(t, db, userID, "Indoor")
	source, err := db.CreateTag(ctx, userID, "Counter source", "#ffffff", "#000000", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	target, err := db.CreateTag(ctx, userID, "Counter target", "#ffffff", "#000000", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE tags SET activity_count = 77 WHERE user_id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		name string
		run  func() error
	}{
		{"assign", func() error {
			_, err := db.AssignActivitiesToTag(ctx, source.ID, userID, []string{activity})
			return err
		}},
		{"assign a modifier", func() error { _, err := db.AssignActivitiesToTag(ctx, indoor, userID, []string{activity}); return err }},
		{"remove a modifier", func() error {
			_, err := db.UnassignActivitiesFromTag(ctx, indoor, userID, []string{activity})
			return err
		}},
		{"rule", func() error { _, err := db.ApplyRuleChange(ctx, userID, activity, "add_tag", target.ID); return err }},
		{"rename", func() error {
			_, err := db.UpdateTag(ctx, source.ID, userID, "Counter renamed", "", "", nil, nil, nil, nil, nil, nil, nil, false)
			return err
		}},
		{"merge", func() error { _, err := db.MergeTag(ctx, target.ID, source.ID, userID); return err }},
		{"provision", func() error { return db.SeedSystemDefaults(ctx, userID) }},
		{"delete the activity", func() error {
			_, err := db.Pool.Exec(ctx, `DELETE FROM activities WHERE id = $1`, activity)
			return err
		}},
	} {
		if err := step.run(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		var written int
		if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM tags WHERE user_id = $1 AND activity_count <> 77`, userID).Scan(&written); err != nil {
			t.Fatal(err)
		}
		if written != 0 {
			t.Errorf("%s wrote the counter of %d tags, want none", step.name, written)
		}
	}
}

// tagRaceFixture is an account whose activities get tags in several transactions
// at the same time.
type tagRaceFixture struct {
	db     *DB
	userID string
	indoor string
}

func newTagRaceFixture(t *testing.T) tagRaceFixture {
	t.Helper()
	db, userID := newTagLifecycleTestEnv(t)
	indoor, _, err := EnsureSystemTagTx(t.Context(), db.Pool, userID, "is_indoor", "Indoor", "#3B82F6", "#FFFFFF", "system", "")
	if err != nil {
		t.Fatal(err)
	}
	return tagRaceFixture{db, userID, indoor}
}

func (f tagRaceFixture) tag(t *testing.T, name string) string {
	t.Helper()
	tag, err := f.db.CreateTag(t.Context(), f.userID, name, "#ffffff", "#000000", false, nil, nil, "", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tag.ID
}

func (f tagRaceFixture) rename(ctx context.Context, tag, name string) error {
	_, err := f.db.UpdateTag(ctx, tag, f.userID, name, "", "", nil, nil, nil, nil, nil, nil, nil, false)
	return err
}

// link assigns a tag without the lock for the tags of the account.
func (f tagRaceFixture) link(ctx context.Context, activity, tag string) error {
	return pgx.BeginFunc(ctx, f.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'merge')`, activity, tag); err != nil {
			return err
		}
		return tagNamesFromLinks(ctx, tx, activity)
	})
}

func tagNamesFromLinks(ctx context.Context, tx pgx.Tx, activity string) error {
	_, err := tx.Exec(ctx, `UPDATE activities a SET tags = ARRAY(
		SELECT t.name FROM activity_tags l JOIN tags t ON t.id = l.tag_id WHERE l.activity_id = a.id)
		WHERE a.id = $1`, activity)
	return err
}

// run starts the writers together and returns their errors by name.
func (f tagRaceFixture) run(writers map[string]func() error) map[string]error {
	start := make(chan struct{})
	var mu sync.Mutex
	var wg sync.WaitGroup
	errs := map[string]error{}
	for name, write := range writers {
		wg.Go(func() {
			<-start
			err := write()
			mu.Lock()
			defer mu.Unlock()
			errs[name] = err
		})
	}
	close(start)
	wg.Wait()
	return errs
}

// checkNames compares the names at the activities with the assigned tags.
func (f tagRaceFixture) checkNames(t *testing.T, step string) {
	t.Helper()
	var differing int
	if err := f.db.Pool.QueryRow(t.Context(), `
		SELECT count(*) FROM activities a WHERE a.user_id = $1
		  AND ARRAY(SELECT unnest(COALESCE(a.tags, '{}')) ORDER BY 1)
		   <> ARRAY(SELECT t.name::text FROM activity_tags l JOIN tags t ON t.id = l.tag_id WHERE l.activity_id = a.id ORDER BY 1)`,
		f.userID).Scan(&differing); err != nil {
		t.Fatal(err)
	}
	if differing != 0 {
		t.Fatalf("%s: names and assignments differ at %d activities, want none", step, differing)
	}
}

// TestAssignmentPassesLockOfTagRow assigns a tag while another transaction holds
// the row lock of a change to the tag that keeps its name. Counting the
// activities at each assignment needed the same lock and had to wait.
func TestAssignmentPassesLockOfTagRow(t *testing.T) {
	f := newTagRaceFixture(t)
	ctx := t.Context()
	tag := f.tag(t, "Locked")
	activity := insertTagLifecycleActivity(t, f.db, f.userID, "cycling")
	holder, err := f.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx) //nolint:errcheck
	if _, err := holder.Exec(ctx, `SELECT 1 FROM tags WHERE id = $1 FOR NO KEY UPDATE`, tag); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, f.db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '2s'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'manual')`, activity, tag)
		return err
	}); err != nil {
		t.Fatalf("the assignment waits for the row of the tag: %v", err)
	}
}

// TestConcurrentTagWritesAndRename assigns tags while one of them is renamed and
// the modifier tags change. The writers "link" and "flag" do not take the lock
// for the tags of the account, so that only the row locks order them. Nothing
// may run into a deadlock, and names and assignments agree in the end.
func TestConcurrentTagWritesAndRename(t *testing.T) {
	f := newTagRaceFixture(t)
	ctx := t.Context()
	tag := f.tag(t, "Race")
	activities := make([]string, 4)
	for i := range activities {
		activities[i] = insertTagLifecycleActivity(t, f.db, f.userID, "cycling")
	}
	for round := range 20 {
		change := f.db.AssignActivitiesToTag
		if round%2 == 1 {
			change = f.db.UnassignActivitiesFromTag
		}
		fresh := insertTagLifecycleActivity(t, f.db, f.userID, "cycling")
		for name, err := range f.run(map[string]func() error{
			"assign":   func() error { _, err := change(ctx, tag, f.userID, activities[:2]); return err },
			"modifier": func() error { _, err := change(ctx, f.indoor, f.userID, activities[1:3]); return err },
			"link":     func() error { return f.link(ctx, fresh, tag) },
			"flag": func() error {
				_, err := f.db.Pool.Exec(ctx, `UPDATE activities SET is_indoor = NOT COALESCE(is_indoor, false) WHERE id = $1`, activities[3])
				return err
			},
			"rename": func() error { return f.rename(ctx, tag, fmt.Sprintf("Race %d", round)) },
			"rebuild": func() error {
				return f.db.WithSystemModifierTagSyncSuspended(ctx, "test", activities, func(context.Context, pgx.Tx) error { return nil })
			},
		}) {
			if err != nil {
				t.Fatalf("round %d, %s: %v", round, name, err)
			}
		}
		f.checkNames(t, fmt.Sprintf("round %d", round))
	}
}

// TestConcurrentLinkAndTagDelete hands the tag of an activity on to a new one, as
// a merge of recordings does, while the tag is deleted. It locks the source
// without waiting. So either it comes first and the new activity loses the tag
// too, or it fails or finds the source without the tag.
func TestConcurrentLinkAndTagDelete(t *testing.T) {
	f := newTagRaceFixture(t)
	ctx := t.Context()
	for round := range 24 {
		tag := f.tag(t, fmt.Sprintf("Race source %d", round))
		source := insertTagLifecycleActivity(t, f.db, f.userID, "cycling")
		if _, err := f.db.AssignActivitiesToTag(ctx, tag, f.userID, []string{source}); err != nil {
			t.Fatal(err)
		}
		activity := insertTagLifecycleActivity(t, f.db, f.userID, "cycling")
		errs := f.run(map[string]func() error{
			"link": func() error {
				return pgx.BeginFunc(ctx, f.db.Pool, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `SELECT 1 FROM activities WHERE id = $1 FOR UPDATE NOWAIT`, source); err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, `INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
						SELECT $1, tag_id, 'merge' FROM activity_tags WHERE activity_id = $2`, activity, source); err != nil {
						return err
					}
					return tagNamesFromLinks(ctx, tx, activity)
				})
			},
			"delete": func() error { return f.db.DeleteTag(ctx, tag, f.userID) },
		})
		if errs["delete"] != nil {
			t.Fatalf("round %d: %v", round, errs["delete"])
		}
		if pgErr, ok := errors.AsType[*pgconn.PgError](errs["link"]); errs["link"] != nil && (!ok || pgErr.Code != "55P03") {
			t.Fatalf("round %d: link: %v, want success or a busy source", round, errs["link"])
		}
		f.checkNames(t, fmt.Sprintf("round %d", round))
	}
}
