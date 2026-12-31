package bestefforts

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

type fakeBestEffortStore struct {
	mu                      sync.Mutex
	lockSem                 chan struct{}
	deletedActivityIDs      []string
	deletedUserIDs          []string
	replaceCalls            []replaceBestEffortsCall
	replaceErrAtCall        int
	orphanedKeepActivityIDs []string
	recalcActivities        []ActivityInfo
	activityInfo            *ActivityInfo
	activityInfos           map[string]*ActivityInfo
	activityInfoErr         error
	lockHeld                bool
	lockObservedOnWrite     bool
	streams                 map[string][]model.StreamPointLight
	streamErrForActivity    string
	effectiveSrcs           []model.EffectiveStreamSources
}

func (s *fakeBestEffortStore) sem() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lockSem == nil {
		s.lockSem = make(chan struct{}, 1)
	}
	return s.lockSem
}

type replaceBestEffortsCall struct {
	userID      string
	activityIDs []string
	records     []BestEffortRecord
}

func (s *fakeBestEffortStore) ReplaceBestEffortsForActivities(_ context.Context, userID string, activityIDs []string, records []BestEffortRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lockHeld {
		s.lockObservedOnWrite = true
	}
	s.replaceCalls = append(s.replaceCalls, replaceBestEffortsCall{
		userID:      userID,
		activityIDs: append([]string(nil), activityIDs...),
		records:     append([]BestEffortRecord(nil), records...),
	})
	if s.replaceErrAtCall > 0 && len(s.replaceCalls) == s.replaceErrAtCall {
		return errors.New("replace failed")
	}
	return nil
}

func (s *fakeBestEffortStore) DeleteBestEffortsForActivity(_ context.Context, userID, activityID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lockHeld {
		s.lockObservedOnWrite = true
	}
	s.deletedUserIDs = append(s.deletedUserIDs, userID)
	s.deletedActivityIDs = append(s.deletedActivityIDs, activityID)
	return nil
}

func (s *fakeBestEffortStore) DeleteOrphanedBestEfforts(_ context.Context, _ string, keepActivityIDs []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.orphanedKeepActivityIDs = append([]string(nil), keepActivityIDs...)
	return nil
}

func (s *fakeBestEffortStore) AcquireBestEffortLock(ctx context.Context, _ string) (context.Context, func(), error) {
	sem := s.sem()
	select {
	case sem <- struct{}{}:
		s.mu.Lock()
		s.lockHeld = true
		s.mu.Unlock()
		var once sync.Once
		return ctx, func() {
			once.Do(func() {
				s.mu.Lock()
				s.lockHeld = false
				s.mu.Unlock()
				<-sem
			})
		}, nil
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
}

func (s *fakeBestEffortStore) GetBestEffortsForActivityRec(context.Context, string, string) ([]BestEffortRankedRecord, error) {
	return []BestEffortRankedRecord{}, nil
}

func (s *fakeBestEffortStore) GetBestEffortRecalcActivities(context.Context, string) ([]ActivityInfo, error) {
	return s.recalcActivities, nil
}

func (s *fakeBestEffortStore) GetBestEffortActivityInfo(_ context.Context, activityID string) (*ActivityInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activityInfoErr != nil {
		return nil, s.activityInfoErr
	}
	if s.activityInfos != nil {
		return s.activityInfos[activityID], nil
	}
	return s.activityInfo, nil
}

func (s *fakeBestEffortStore) GetEffectiveStreamPointsLightweight(_ context.Context, src model.EffectiveStreamSources) ([]model.StreamPointLight, error) {
	activityID := src.ActivityID
	s.effectiveSrcs = append(s.effectiveSrcs, src)
	if s.streamErrForActivity == activityID {
		return nil, errors.New("stream failed")
	}
	if s.streams == nil {
		return nil, nil
	}
	return s.streams[activityID], nil
}

func TestComputeForActivityDeletesStaleRowsWhenActivityNoLongerHasRecordGroup(t *testing.T) {
	store := &fakeBestEffortStore{}
	info := ActivityInfo{
		ID:        "activity-unsupported",
		UserID:    "user-1",
		SportType: "alpine_skiing",
	}

	store.activityInfo = &info
	got, err := (&Service{Store: store}).ComputeForActivity(context.Background(), info, nil)
	if err != nil {
		t.Fatalf("ComputeForActivity: %v", err)
	}
	if got != nil {
		t.Fatalf("ComputeForActivity returned %v, want nil for unsupported activity", got)
	}
	if len(store.deletedActivityIDs) != 1 || store.deletedActivityIDs[0] != info.ID {
		t.Fatalf("deleted activities = %#v, want [%q]", store.deletedActivityIDs, info.ID)
	}
	if len(store.deletedUserIDs) != 1 || store.deletedUserIDs[0] != info.UserID {
		t.Fatalf("deleted users = %#v, want [%q]", store.deletedUserIDs, info.UserID)
	}
}

func TestComputeBestEffortRecordsDoesNotPersist(t *testing.T) {
	store := &fakeBestEffortStore{}
	info := ActivityInfo{
		ID:             "activity-running",
		UserID:         "user-1",
		SportType:      "running",
		StartedAt:      time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC),
		DistanceM:      10_000,
		ElevationGainM: 200,
		ElapsedTimeS:   3_600,
		Climbs:         []Climb{{GainM: 100}},
	}

	records := computeBestEffortRecords[model.StreamPointLight](info, nil)

	if len(records) == 0 {
		t.Fatal("computeBestEffortRecords returned no records for running activity")
	}
	if len(store.deletedActivityIDs) != 0 {
		t.Fatalf("deleted activities = %#v, want none", store.deletedActivityIDs)
	}
}

func TestComputeForActivityPersistsComputedRecords(t *testing.T) {
	store := &fakeBestEffortStore{}
	info := ActivityInfo{
		ID:             "activity-running",
		UserID:         "user-1",
		SportType:      "running",
		StartedAt:      time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC),
		DistanceM:      10_000,
		ElevationGainM: 200,
		ElapsedTimeS:   3_600,
		Climbs:         []Climb{{GainM: 100}},
	}

	store.activityInfo = &info
	if _, err := (&Service{Store: store}).ComputeForActivity(context.Background(), info, nil); err != nil {
		t.Fatalf("ComputeForActivity: %v", err)
	}
	if len(store.replaceCalls) != 1 || len(store.replaceCalls[0].records) == 0 || !store.lockObservedOnWrite {
		t.Fatalf("expected atomic replacement under lock, got %#v", store.replaceCalls)
	}
}

func TestRecalcAllLoadedActivitiesReplacesBatchesAndCleansOrphans(t *testing.T) {
	activities := []ActivityInfo{
		testBestEffortActivity("activity-running-1", "running", 10_000, 3_600),
		testBestEffortActivity("activity-unsupported", "alpine_skiing", 10_000, 3_600),
		testBestEffortActivity("activity-running-zero", "running", 0, 0),
	}
	store := &fakeBestEffortStore{}

	var progress []RecalcProgress
	err := recalcAllLoadedActivities(context.Background(), store, "user-1", activities, 1, "", func(_ context.Context, p RecalcProgress) {
		progress = append(progress, p)
	})
	if err != nil {
		t.Fatalf("recalcAllLoadedActivities: %v", err)
	}

	if len(store.deletedActivityIDs) != 0 {
		t.Fatalf("per-activity deletes = %#v, want none", store.deletedActivityIDs)
	}
	if got, want := len(store.replaceCalls), 3; got != want {
		t.Fatalf("replace call count = %d, want %d", got, want)
	}
	for i, activity := range activities {
		call := store.replaceCalls[i]
		if call.userID != "user-1" {
			t.Fatalf("replace call %d userID = %q, want user-1", i, call.userID)
		}
		if !reflect.DeepEqual(call.activityIDs, []string{activity.ID}) {
			t.Fatalf("replace call %d activity IDs = %#v, want [%q]", i, call.activityIDs, activity.ID)
		}
	}
	if len(store.replaceCalls[0].records) == 0 {
		t.Fatal("supported running activity replacement contained no computed records")
	}
	if len(store.replaceCalls[1].records) != 0 {
		t.Fatalf("unsupported activity replacement records = %#v, want none", store.replaceCalls[1].records)
	}
	if len(store.replaceCalls[2].records) != 0 {
		t.Fatalf("zero-record supported activity replacement records = %#v, want none", store.replaceCalls[2].records)
	}
	if !reflect.DeepEqual(store.orphanedKeepActivityIDs, []string{"activity-running-1", "activity-unsupported", "activity-running-zero"}) {
		t.Fatalf("orphan keep IDs = %#v", store.orphanedKeepActivityIDs)
	}
	if len(progress) == 0 {
		t.Fatal("progress callbacks = none, want committed checkpoints")
	}
	last := progress[len(progress)-1]
	if last.Done != 3 || last.Total != 3 || last.LastProcessedActivityID != "activity-running-zero" {
		t.Fatalf("last progress = %#v, want final committed checkpoint for activity-running-zero", last)
	}
}

func TestRecalcAllLoadedActivitiesAbortsBeforeOrphanCleanupOnStreamError(t *testing.T) {
	activities := []ActivityInfo{testBestEffortActivity("activity-running-1", "running", 10_000, 3_600)}
	store := &fakeBestEffortStore{streamErrForActivity: activities[0].ID}

	err := recalcAllLoadedActivities(context.Background(), store, "user-1", activities, 1, "", nil)
	if err == nil {
		t.Fatal("recalcAllLoadedActivities returned nil, want stream error")
	}
	if len(store.replaceCalls) != 0 {
		t.Fatalf("replace calls = %#v, want none", store.replaceCalls)
	}
	if store.orphanedKeepActivityIDs != nil {
		t.Fatalf("orphan cleanup keep IDs = %#v, want nil", store.orphanedKeepActivityIDs)
	}
}

func TestRecalcAllLoadedActivitiesAbortsBeforeOrphanCleanupOnReplacementError(t *testing.T) {
	activities := []ActivityInfo{
		testBestEffortActivity("activity-running-1", "running", 10_000, 3_600),
		testBestEffortActivity("activity-running-2", "running", 20_000, 7_200),
	}
	store := &fakeBestEffortStore{replaceErrAtCall: 2}

	err := recalcAllLoadedActivities(context.Background(), store, "user-1", activities, 1, "", nil)
	if err == nil {
		t.Fatal("recalcAllLoadedActivities returned nil, want replacement error")
	}
	if got, want := len(store.replaceCalls), 2; got != want {
		t.Fatalf("replace call count = %d, want %d", got, want)
	}
	if store.orphanedKeepActivityIDs != nil {
		t.Fatalf("orphan cleanup keep IDs = %#v, want nil", store.orphanedKeepActivityIDs)
	}
}

func TestRecalcAllLoadedActivitiesStartsAfterCheckpointAndKeepsEarlierEligibleIDs(t *testing.T) {
	activities := []ActivityInfo{
		testBestEffortActivity("activity-running-1", "running", 10_000, 3_600),
		testBestEffortActivity("activity-running-2", "running", 20_000, 7_200),
		testBestEffortActivity("activity-running-3", "running", 30_000, 10_800),
	}
	store := &fakeBestEffortStore{}

	err := recalcAllLoadedActivities(context.Background(), store, "user-1", activities, 1, "activity-running-2", nil)
	if err != nil {
		t.Fatalf("recalcAllLoadedActivities: %v", err)
	}

	if got, want := len(store.replaceCalls), 1; got != want {
		t.Fatalf("replace call count = %d, want %d", got, want)
	}
	if !reflect.DeepEqual(store.replaceCalls[0].activityIDs, []string{"activity-running-3"}) {
		t.Fatalf("replace activity IDs = %#v, want [activity-running-3]", store.replaceCalls[0].activityIDs)
	}
	if !reflect.DeepEqual(store.orphanedKeepActivityIDs, []string{"activity-running-1", "activity-running-2", "activity-running-3"}) {
		t.Fatalf("orphan keep IDs = %#v, want all eligible IDs", store.orphanedKeepActivityIDs)
	}
}

func testBestEffortActivity(id, sportType string, distanceM float64, elapsedTimeS int) ActivityInfo {
	elevationGainM := 100.0
	biggestClimbM := 50.0
	if distanceM == 0 && elapsedTimeS == 0 {
		elevationGainM = 0
		biggestClimbM = 0
	}
	return ActivityInfo{
		ID:             id,
		Effective:      model.EffectiveStreamSources{ActivityID: id},
		UserID:         "user-1",
		SportType:      sportType,
		StartedAt:      time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC),
		DistanceM:      distanceM,
		ElevationGainM: elevationGainM,
		ElapsedTimeS:   elapsedTimeS,
		Climbs:         []Climb{{GainM: biggestClimbM}},
	}
}

func TestRecalcAllLoadedActivitiesPassesEffectiveSourcesToStore(t *testing.T) {
	a := testBestEffortActivity("activity-running-1", "running", 10_000, 3_600)
	a.Effective = model.EffectiveStreamSources{ActivityID: a.ID, DistanceSource: "gps"}
	b := testBestEffortActivity("activity-running-2", "running", 20_000, 7_200)
	b.Effective = model.EffectiveStreamSources{ActivityID: b.ID, DistanceSource: "file"}
	store := &fakeBestEffortStore{}

	if err := recalcAllLoadedActivities(context.Background(), store, "user-1", []ActivityInfo{a, b}, 10, "", nil); err != nil {
		t.Fatalf("recalcAllLoadedActivities: %v", err)
	}
	if len(store.effectiveSrcs) != 2 || store.effectiveSrcs[0] != a.Effective || store.effectiveSrcs[1] != b.Effective {
		t.Fatalf("effective sources passed to store = %#v", store.effectiveSrcs)
	}
}

func TestRecomputeActivityWaitsForContendingLockAndConverges(t *testing.T) {
	info1 := testBestEffortActivity("activity-1", "cycling", 20_000, 3_600)
	info2 := testBestEffortActivity("activity-2", "running", 10_000, 3_000)
	store := &fakeBestEffortStore{
		activityInfos: map[string]*ActivityInfo{
			info1.ID: &info1,
			info2.ID: &info2,
		},
	}
	svc := &Service{Store: store}

	firstEnteredStream := make(chan struct{})
	releaseFirst := make(chan struct{})

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)

	go func() {
		defer wg.Done()
		_, err := svc.RecomputeActivity(context.Background(), "user-1", info1.ID, func(context.Context) ([]model.StreamPoint, error) {
			close(firstEnteredStream)
			<-releaseFirst
			return nil, nil
		})
		if err != nil {
			errs <- err
			return
		}
	}()

	<-firstEnteredStream

	secondDone := make(chan struct{})
	go func() {
		defer wg.Done()
		defer close(secondDone)
		// The import already read this activity before the first writer finished.
		// It must wait, then use the current sport even if its own snapshot is stale.
		stale := info2
		stale.SportType = "cycling"
		_, err := svc.ComputeForActivity(context.Background(), stale, nil)
		if err != nil {
			errs <- err
			return
		}
	}()

	// Second call must block while first holds the per-user lock.
	select {
	case <-secondDone:
		t.Fatalf("import returned before first released the per-user lock")
	case <-time.After(30 * time.Millisecond):
	}

	close(releaseFirst)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent RecomputeActivity failed: %v", err)
	}

	if got := len(store.replaceCalls); got != 2 {
		t.Fatalf("replace call count = %d, want 2 (both activities must converge)", got)
	}
	if records := store.replaceCalls[1].records; len(records) == 0 || records[0].SportGroup != "running" {
		t.Fatalf("import used stale grouping: %v", records)
	}
	if !reflect.DeepEqual(store.replaceCalls[0].activityIDs, []string{info1.ID}) ||
		!reflect.DeepEqual(store.replaceCalls[1].activityIDs, []string{info2.ID}) {
		t.Fatalf("replace order = [%v, %v], want [%s, %s]",
			store.replaceCalls[0].activityIDs, store.replaceCalls[1].activityIDs, info1.ID, info2.ID)
	}
}

func TestRecomputeActivityReturnsErrorOnContextExpiryWithoutDeleting(t *testing.T) {
	info := testBestEffortActivity("activity-1", "running", 10_000, 3_600)
	store := &fakeBestEffortStore{activityInfo: &info}
	svc := &Service{Store: store}

	_, unlock, err := store.AcquireBestEffortLock(context.Background(), "user-1")
	if err != nil {
		t.Fatalf("AcquireBestEffortLock: %v", err)
	}
	defer unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()

	streamLoaded := false
	_, err = svc.RecomputeActivity(ctx, "user-1", "activity-1", func(context.Context) ([]model.StreamPoint, error) {
		streamLoaded = true
		return nil, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RecomputeActivity err = %v, want context.DeadlineExceeded", err)
	}
	if streamLoaded {
		t.Fatalf("stream loader must not run when lock acquisition timed out")
	}
	if len(store.deletedActivityIDs) != 0 || len(store.replaceCalls) != 0 {
		t.Fatalf("lock timeout must not modify best efforts: deletes=%v replaces=%v",
			store.deletedActivityIDs, store.replaceCalls)
	}
}

func TestRecomputeActivityReplacesAtomicallyUnderLock(t *testing.T) {
	info := testBestEffortActivity("activity-1", "cycling", 30_000, 3_600)
	store := &fakeBestEffortStore{activityInfo: &info}
	svc := &Service{Store: store}

	_, err := svc.RecomputeActivity(context.Background(), "user-1", "activity-1", func(context.Context) ([]model.StreamPoint, error) {
		return nil, nil
	})
	if err != nil {
		t.Fatalf("RecomputeActivity: %v", err)
	}
	if !store.lockObservedOnWrite {
		t.Fatalf("replacement did not execute while holding user lock")
	}
	if store.lockHeld {
		t.Fatalf("user lock was not released after RecomputeActivity")
	}
	if len(store.replaceCalls) != 1 {
		t.Fatalf("replace call count = %d, want 1", len(store.replaceCalls))
	}
	if !reflect.DeepEqual(store.replaceCalls[0].activityIDs, []string{"activity-1"}) {
		t.Fatalf("replace activity IDs = %#v, want [activity-1]", store.replaceCalls[0].activityIDs)
	}
	if len(store.replaceCalls[0].records) == 0 {
		t.Fatalf("expected cycling superlative records in replacement")
	}
}

func TestRecomputeActivityDeletesIneligibleUnderLockAndPreservesOnInfoError(t *testing.T) {
	store := &fakeBestEffortStore{activityInfo: nil}
	svc := &Service{Store: store}

	_, err := svc.RecomputeActivity(context.Background(), "user-1", "activity-ineligible", func(context.Context) ([]model.StreamPoint, error) {
		t.Fatalf("stream loader must not run for ineligible activity")
		return nil, nil
	})
	if err != nil {
		t.Fatalf("RecomputeActivity ineligible: %v", err)
	}
	if !store.lockObservedOnWrite {
		t.Fatalf("ineligible delete did not execute under user lock")
	}
	if !reflect.DeepEqual(store.deletedActivityIDs, []string{"activity-ineligible"}) {
		t.Fatalf("deleted activities = %#v, want [activity-ineligible]", store.deletedActivityIDs)
	}

	errStore := &fakeBestEffortStore{activityInfoErr: errors.New("db unavailable")}
	errSvc := &Service{Store: errStore}
	if _, err := errSvc.RecomputeActivity(context.Background(), "user-1", "activity-err", nil); err == nil {
		t.Fatalf("expected error from GetBestEffortActivityInfo failure")
	}
	if len(errStore.deletedActivityIDs) != 0 {
		t.Fatalf("info lookup failure must not delete existing best efforts")
	}
}
