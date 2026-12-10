package database

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Parallel value_check runs (valueCheckBatch): the same results as one
// activity at a time, a cursor that never passes an unfinished activity,
// cancellation and takeover in the middle of a batch, and a small pool.
// Synthetic activities of the vtEnv fixture.

// vcpEnv is another user on e's database with its own DB value, so its
// worker budget is its own.
func vcpEnv(t *testing.T, e *vtEnv, pool *pgxpool.Pool) *vtEnv {
	t.Helper()
	if pool == nil {
		pool = e.pool
	}
	return &vtEnv{t: t, ctx: e.ctx, pool: pool, db: &DB{Pool: pool}, user: vcUser(t, e.ctx, e.pool)}
}

// vcpFixture builds the same synthetic activities for e's user: decided
// and undecided ones, ones without a decision row, device rules, a
// recording group pair, a multisport parent with children, and bare
// activities, some of them in groups. It returns a label per activity and
// the recording group of each grouped activity.
func vcpFixture(t *testing.T, e *vtEnv, bare int) (labels, groups map[string]string) {
	t.Helper()
	ref := vtReference(t, vtDefaultHike())
	labels, groups = map[string]string{}, map[string]string{}
	stored := func(label string, a vtAct, f *FileTotals) string {
		id := e.activity(a)
		e.apply(id, TotalsOptions{File: f, SkipCheck: true})
		labels[id] = label
		return id
	}
	group := func(ids ...string) {
		var gid string
		if err := e.pool.QueryRow(e.ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id`, e.user).Scan(&gid); err != nil {
			t.Fatalf("group: %v", err)
		}
		e.exec(`INSERT INTO recording_group_members (group_id, activity_id, is_fused)
		        SELECT $1, m.id, false FROM unnest($2::uuid[]) AS m(id)`, gid, ids)
		for _, id := range ids {
			groups[id] = gid
		}
	}
	for i := range 4 {
		stored(fmt.Sprintf("impossible-%d", i), vtAct{}, vtImpossibleDistance(ref))
	}
	for i := range 3 {
		id := stored(fmt.Sprintf("legacy-%d", i), vtAct{}, vtImpossibleDistance(ref))
		e.exec(`DELETE FROM activity_value_decisions WHERE activity_id = $1`, id)
	}
	for i := range 3 {
		stored(fmt.Sprintf("plausible-%d", i), vtAct{}, vtPlausible(ref))
	}
	strict := vcDevice(t, e.ctx, e.pool, e.user)
	e.setRule(strict, valuecheck.MetricDistance, valuecheck.PolicyStrict)
	stored("strict", vtAct{deviceID: strict}, vtNotableDistance(ref))
	trust := vcDevice(t, e.ctx, e.pool, e.user)
	e.setRule(trust, valuecheck.MetricDistance, valuecheck.PolicyTrust)
	stored("trust", vtAct{deviceID: trust}, vtImpossibleDistance(ref))
	rm := e.activity(vtAct{})
	e.apply(rm, TotalsOptions{File: vtImpossibleDistance(ref)})
	e.apply(rm, TotalsOptions{File: vtPlausible(ref), SkipCheck: true})
	labels[rm] = "removal"
	// A recording group pair: own with an impossible distance, a faster
	// sibling.
	sh := vtDefaultHike()
	sh.SpeedMS = 1.4
	ga := stored("group-own", vtAct{deviceID: vcDevice(t, e.ctx, e.pool, e.user)}, vtImpossibleDistance(ref))
	gb := stored("group-sibling", vtAct{deviceID: vcDevice(t, e.ctx, e.pool, e.user), hike: sh}, vtPlausible(vtReference(t, sh)))
	group(ga, gb)
	// A multisport parent whose children's corrections change its
	// aggregate.
	parent := e.activity(vtAct{noStream: true})
	labels[parent] = "parent"
	for i := range 3 {
		stored(fmt.Sprintf("child-%d", i), vtAct{parentID: parent}, vtImpossibleDistance(ref))
	}
	var bareIDs []string
	for i := range bare {
		id := e.activity(vtAct{noStream: true})
		labels[id] = fmt.Sprintf("bare-%d", i)
		bareIDs = append(bareIDs, id)
	}
	// Bare activities in groups of five, so conflicts within a batch are
	// likely.
	for i := 0; i+5 <= len(bareIDs) && i < 20; i += 5 {
		group(bareIDs[i : i+5]...)
	}
	return labels, groups
}

// vcpStates describes, per label, the decision rows and governed columns
// of the activities (ids aside).
func vcpStates(e *vtEnv, labels map[string]string) map[string]string {
	e.t.Helper()
	f := func(v *float64) string {
		if v == nil {
			return "-"
		}
		return fmt.Sprintf("%.6f", *v)
	}
	out := map[string]string{}
	for id, label := range labels {
		var b strings.Builder
		rows := e.rows(id)
		for _, m := range valueMetrics {
			r := rows[m]
			keys := slices.Sorted(maps.Keys(r.ReasonParams))
			fmt.Fprintf(&b, "%s[%v %s %s %s %s %s %s v%d", m, r.Exists, vtDecision(r), r.Verdict, r.ReasonCode, r.ReviewState,
				f(r.AppliedValue), f(r.AppliedLossValue), r.Version)
			for _, k := range keys {
				fmt.Fprintf(&b, " %s=%g", k, r.ReasonParams[k])
			}
			b.WriteString("] ")
		}
		c := e.cols(id)
		fmt.Fprintf(&b, "cols[%s %s %s %s %s %s %s %s]", f(c.DistanceM), f(c.ElevationGainM), f(c.ElevationLossM),
			f(c.MovingTimeS), f(c.AvgSpeedMS), f(c.MaxSpeedMS), c.DistanceSource, c.ElevationSource)
		out[label] = b.String()
	}
	return out
}

// vcpConcurrency records, through the step hook, how many activities run
// at once and whether two activities of one recording group ever did.
// Each step start sleeps briefly, so overlapping steps overlap in the
// hook.
type vcpConcurrency struct {
	mu      sync.Mutex
	running map[string]bool
	max     int
	overlap []string
}

func vcpWatch(t *testing.T, groups map[string]string, pause time.Duration) *vcpConcurrency {
	t.Helper()
	c := &vcpConcurrency{running: map[string]bool{}}
	prev := valueCheckJobStepHook
	valueCheckJobStepHook = func(id string) {
		c.mu.Lock()
		for other := range c.running {
			if g := groups[id]; g != "" && groups[other] == g {
				c.overlap = append(c.overlap, id+"+"+other)
			}
		}
		c.running[id] = true
		c.max = max(c.max, len(c.running))
		c.mu.Unlock()
		time.Sleep(pause)
		c.mu.Lock()
		delete(c.running, id)
		c.mu.Unlock()
	}
	t.Cleanup(func() { valueCheckJobStepHook = prev })
	return c
}

// A parallel preview and a parallel run count and decide exactly what the
// same runs decide one activity at a time, over several batches, and two
// activities of one recording group never run at once.
func TestValueCheckJob_ParallelMatchesSequential(t *testing.T) {
	e := newVTEnv(t)
	o := vcpEnv(t, e, nil)
	e.setSwitch(true)
	o.setSwitch(true)
	const bare = 60
	seqLabels, _ := vcpFixture(t, e, bare)
	parLabels, groups := vcpFixture(t, o, bare)
	if len(seqLabels) <= valueCheckJobBatch {
		t.Fatalf("fixture of %d activities fits one batch", len(seqLabels))
	}
	o.db.SetValueCheckExtraWorkers(valueCheckJobMaxWorkers - 1)
	if st, pt := vcpStates(e, seqLabels), vcpStates(o, parLabels); !reflect.DeepEqual(st, pt) {
		t.Fatal("fixtures differ before the runs")
	}

	for _, dry := range []bool{true, false, true} {
		name := map[bool]string{true: "preview", false: "run"}[dry]
		seq := e.runValueCheck(ValueCheckJobParams{DryRun: dry}, "w-seq-"+name)
		watch := vcpWatch(t, groups, 5*time.Millisecond)
		par := o.runValueCheck(ValueCheckJobParams{DryRun: dry}, "w-par-"+name)
		valueCheckJobStepHook = nil
		if watch.max < 2 {
			t.Fatalf("%s: at most %d activities ran at once", name, watch.max)
		}
		if len(watch.overlap) > 0 {
			t.Fatalf("%s: activities of one recording group ran at once: %v", name, watch.overlap)
		}
		sc, pc := e.jobCounts(seq), o.jobCounts(par)
		if !reflect.DeepEqual(sc, pc) {
			t.Fatalf("%s counts differ:\nsequential %+v\nparallel   %+v", name, sc, pc)
		}
		if pc.Processed != int64(len(parLabels)) || pc.Errors != 0 {
			t.Fatalf("%s counts %+v, want %d processed", name, pc, len(parLabels))
		}
		if sr, pr := e.jobRow(seq), o.jobRow(par); pr.Status != "completed" || pr.Progress != sr.Progress || pr.Total != sr.Total {
			t.Fatalf("%s job %+v, sequential %+v", name, pr, sr)
		}
		st, pt := vcpStates(e, seqLabels), vcpStates(o, parLabels)
		for label, s := range st {
			if pt[label] != s {
				t.Fatalf("%s: %s differs:\nsequential %s\nparallel   %s", name, label, s, pt[label])
			}
		}
		e.exec(`DELETE FROM background_jobs WHERE id = $1`, seq)
		o.exec(`DELETE FROM background_jobs WHERE id = $1`, par)
	}
	// The run changed the children, and the parent's aggregate holds their
	// sum.
	var parentDist, childSum float64
	if err := o.pool.QueryRow(o.ctx, `
		SELECT p.distance_m, (SELECT sum(c.distance_m) FROM activities c WHERE c.parent_id = p.id)
		FROM activities p WHERE p.user_id = $1 AND EXISTS (SELECT 1 FROM activities c WHERE c.parent_id = p.id)`,
		o.user).Scan(&parentDist, &childSum); err != nil {
		t.Fatalf("parent aggregate: %v", err)
	}
	if parentDist != childSum {
		t.Fatalf("parent distance %v, children sum %v", parentDist, childSum)
	}
}

// vcpBlock blocks the first step of one activity until release is closed
// (the step hook; other activities run on). started is closed when the
// blocked step began.
func vcpBlock(t *testing.T, blocked string) (started, release chan struct{}) {
	t.Helper()
	started, release = make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	calls := map[string]int{}
	prev := valueCheckJobStepHook
	valueCheckJobStepHook = func(id string) {
		mu.Lock()
		calls[id]++
		first := calls[id] == 1
		mu.Unlock()
		if id == blocked && first {
			close(started)
			<-release
		}
	}
	t.Cleanup(func() { valueCheckJobStepHook = prev })
	return started, release
}

// vcpWait polls cond until it holds or the deadline passes.
func vcpWait(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// While an early activity of a parallel batch is still running, the later
// ones finish, yet the stored cursor, progress and counts stay before it.
// A takeover then repeats it and everything after it: nothing is skipped.
// The stuck worker finishes its activity afterwards (a repeat with the
// same result) and stops without touching the job.
func TestValueCheckJob_ParallelCursorAndTakeover(t *testing.T) {
	e := newVTEnv(t)
	e.setSwitch(true)
	ref := vtReference(t, vtDefaultHike())
	for range 12 {
		id := e.activity(vtAct{})
		e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref), SkipCheck: true})
	}
	ids := e.bareActivities(0)
	e.db.SetValueCheckExtraWorkers(valueCheckJobMaxWorkers - 1)
	job := e.valueCheckJob(ValueCheckJobParams{})
	started, release := vcpBlock(t, ids[2])
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()

	a := e.claim("w-a", time.Minute)
	done := make(chan error, 1)
	go func() { done <- e.db.RunValueCheckJob(e.ctx, a, "w-a", time.Minute) }()
	<-started
	// Every other activity is checked (its cache row is written in its
	// transaction) while ids[2] is still blocked.
	vcpWait(t, "the other activities", func() bool {
		c := e.checkedActivities()
		for i, id := range ids {
			if i != 2 && !c[id] {
				return false
			}
		}
		return true
	})
	// The stored state never passes ids[2]: its cursor is the last
	// activity of the gap-free finished prefix (none, ids[0] or ids[1],
	// depending on which stores followed their ends).
	r := e.jobRow(job)
	stored := int(r.Progress)
	if stored > 2 || (stored == 0 && r.Cursor != "") || (stored > 0 && r.Cursor != ids[stored-1]) {
		t.Fatalf("stored cursor %q progress %d while ids[2] runs", r.Cursor, r.Progress)
	}
	if c := e.jobCounts(job); c.Processed != r.Progress {
		t.Fatalf("stored counts %+v with progress %d", c, r.Progress)
	}

	// Takeover: worker b resumes after the stored cursor.
	e.expireLease(job)
	b := e.claim("w-b", time.Minute)
	if b == nil || b.Cursor != r.Cursor || b.ProgressCurrent != r.Progress {
		t.Fatalf("takeover %+v", b)
	}
	var stepsB []string
	recordValueCheckSteps(t, func(id string, _ int) { stepsB = append(stepsB, id) })
	if err := e.db.RunValueCheckJob(e.ctx, b, "w-b", time.Minute); err != nil {
		t.Fatalf("run b: %v", err)
	}
	valueCheckJobAfterStepHook = nil
	if !slices.Equal(stepsB, ids[stored:]) {
		t.Fatalf("b processed %v, want everything from ids[%d]", stepsB, stored)
	}
	// The counts count each activity once: the stored prefix, then what b
	// changed itself (only ids[2]; a had decided the others before the
	// takeover, which b finds unchanged).
	r, c := e.jobRow(job), e.jobCounts(job)
	if r.Status != "completed" || r.Progress != 12 || c.Processed != 12 || c.Errors != 0 || c.Activities.Auto != int64(stored)+1 {
		t.Fatalf("after b: job %+v counts %+v", r, c)
	}
	want := vcpStates(e, map[string]string{ids[2]: "x"})

	// a finishes its activity: the repeat finds nothing to change, and a
	// stops without writing to the job.
	close(release)
	select {
	case err := <-done:
		if !errors.Is(err, ErrLeaseLost) {
			t.Fatalf("run a: %v, want ErrLeaseLost", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("worker a did not stop")
	}
	if got := vcpStates(e, map[string]string{ids[2]: "x"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("repeat changed ids[2]:\nbefore %v\nafter  %v", want, got)
	}
	if r2, c2 := e.jobRow(job), e.jobCounts(job); r2.LockedBy != "w-b" || r2.Progress != 12 || !reflect.DeepEqual(c2, c) {
		t.Fatalf("a touched the job: %+v %+v", r2, c2)
	}
	for _, id := range ids {
		if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
			t.Fatalf("%s: %s", id, vtDecision(d))
		}
	}
}

// A cancel request in the middle of a parallel batch starts no further
// activity; the run waits for the ones in progress and stores a gap-free
// prefix: exactly the activities up to the cursor are checked.
func TestValueCheckJob_ParallelCancel(t *testing.T) {
	e := newVTEnv(t)
	ids := e.bareActivities(30)
	e.db.SetValueCheckExtraWorkers(valueCheckJobMaxWorkers - 1)
	job := e.valueCheckJob(ValueCheckJobParams{Origin: ValueCheckOriginWorkshop})
	started, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	seen := map[string]bool{}
	prev := valueCheckJobStepHook
	valueCheckJobStepHook = func(id string) {
		mu.Lock()
		seen[id] = true
		mu.Unlock()
		switch id {
		case ids[2]:
			close(started)
			<-release
		case ids[4]:
			// The request lands while ids[2] still runs.
			if ans, err := e.db.RequestLeaseJobCancel(e.ctx, e.user, JobTypeValueCheck, job); err != nil || ans != LeaseJobCancelling {
				t.Errorf("cancel: %q %v", ans, err)
			}
			close(cancelled)
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	t.Cleanup(func() { valueCheckJobStepHook = prev })

	a := e.claim("w-a", time.Minute)
	done := make(chan error, 1)
	go func() { done <- e.db.RunValueCheckJob(e.ctx, a, "w-a", time.Minute) }()
	<-started
	<-cancelled
	// Give the worker time to see the request while ids[2] still runs.
	time.Sleep(300 * time.Millisecond)
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("run did not end")
	}
	s, r, c := e.vcJobState(job), e.jobRow(job), e.jobCounts(job)
	if s.Status != "cancelled" {
		t.Fatalf("job state %+v", s)
	}
	n := int(r.Progress)
	if n <= 4 || n >= len(ids) || c.Processed != r.Progress || r.Cursor != ids[n-1] {
		t.Fatalf("cursor %q progress %d processed %d, want a gap-free prefix past ids[4]", r.Cursor, r.Progress, c.Processed)
	}
	checked := e.checkedActivities()
	for i, id := range ids {
		if checked[id] != (i < n) {
			t.Fatalf("activity %d checked=%v with cursor at %d", i, checked[id], n-1)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != n {
		t.Fatalf("started %d activities, stored %d", len(seen), n)
	}
}

// With a pool of 4 connections and the full worker budget, a real run
// with follow-up refreshes (parent aggregate) and recording groups ends
// within a hard deadline with the right counts: the workers, the lease
// stores and the heartbeat cannot exhaust the pool into a hang.
func TestValueCheckJob_ParallelSmallPool(t *testing.T) {
	e := newVTEnv(t)
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	cfg.MaxConns = 4
	small, err := pgxpool.NewWithConfig(e.ctx, cfg)
	if err != nil {
		t.Fatalf("small pool: %v", err)
	}
	t.Cleanup(small.Close)
	o := vcpEnv(t, e, small)
	o.setSwitch(true)
	labels, _ := vcpFixture(t, o, 40)
	o.db.SetValueCheckExtraWorkers(valueCheckJobMaxWorkers - 1)

	for _, dry := range []bool{true, false} {
		job := o.valueCheckJob(ValueCheckJobParams{DryRun: dry})
		j := o.claim(fmt.Sprintf("w-small-%v", dry), time.Minute)
		ctx, cancel := context.WithTimeout(o.ctx, 120*time.Second)
		err := o.db.RunValueCheckJob(ctx, j, j.LockedBy, time.Minute)
		cancel()
		if err != nil {
			t.Fatalf("dry %v: run: %v", dry, err)
		}
		r, c := o.jobRow(job), o.jobCounts(job)
		if r.Status != "completed" || c.Processed != int64(len(labels)) || c.Errors != 0 || c.Activities.Auto == 0 {
			t.Fatalf("dry %v: job %+v counts %+v", dry, r, c)
		}
		o.exec(`DELETE FROM background_jobs WHERE id = $1`, job)
	}
}

// The budget: at most the extra workers set, given back after use.
func TestValueCheckExtraWorkers(t *testing.T) {
	db := &DB{}
	if n, release := db.acquireValueCheckWorkers(4); n != 1 {
		t.Fatalf("no budget: %d workers", n)
	} else {
		release()
	}
	db.SetValueCheckExtraWorkers(5)
	n1, r1 := db.acquireValueCheckWorkers(4)
	n2, r2 := db.acquireValueCheckWorkers(4)
	n3, r3 := db.acquireValueCheckWorkers(4)
	if n1 != 4 || n2 != 3 || n3 != 1 {
		t.Fatalf("workers %d %d %d, want 4 3 1", n1, n2, n3)
	}
	r1()
	r2()
	r3()
	if n, release := db.acquireValueCheckWorkers(6); n != 6 {
		t.Fatalf("after release: %d workers, want 6", n)
	} else {
		release()
	}
	if n, release := db.acquireValueCheckWorkers(1); n != 1 {
		t.Fatalf("want 1: %d", n)
	} else {
		release()
	}
	db.SetValueCheckExtraWorkers(0)
	if n, _ := db.acquireValueCheckWorkers(4); n != 1 {
		t.Fatalf("budget removed: %d workers", n)
	}
}
