package backfill

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// fakeCountryStore serves candidates by keyset like the database and records
// every backfill call.
type fakeCountryStore struct {
	waits, waitErrAt int // the wait of this number fails; 0: none

	candidates []database.ActivityCountryBackfillCandidate
	fail       map[string]bool
	changed    map[string]bool
	listErr    error
	calls      []string
	progress   []int64
	pageSizes  []int
}

func (f *fakeCountryStore) ListActivityCountryBackfillCandidates(_ context.Context, afterID string, limit int, _ bool) ([]database.ActivityCountryBackfillCandidate, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	f.pageSizes = append(f.pageSizes, limit)
	var out []database.ActivityCountryBackfillCandidate
	for _, c := range f.candidates {
		if c.ID > afterID && len(out) < limit {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fakeCountryStore) BackfillActivityCountries(_ context.Context, userID, activityID string) (bool, error) {
	f.calls = append(f.calls, userID+"/"+activityID)
	if f.fail[activityID] {
		return false, errors.New("boom")
	}
	return f.changed[activityID], nil
}

func (f *fakeCountryStore) UpdateBackgroundJobProgress(_ context.Context, _ string, current int64) error {
	f.progress = append(f.progress, current)
	return nil
}

var errFakeWait = errors.New("wait stopped")

func (f *fakeCountryStore) WaitForMapData(context.Context, string) error {
	f.waits++
	if f.waits == f.waitErrAt {
		return errFakeWait
	}
	return nil
}

func countryCandidates(n int) []database.ActivityCountryBackfillCandidate {
	out := make([]database.ActivityCountryBackfillCandidate, n)
	for i := range n {
		out[i] = database.ActivityCountryBackfillCandidate{ID: fmt.Sprintf("a%05d", i), UserID: fmt.Sprintf("u%d", i%3)}
	}
	return out
}

func TestRunActivityCountriesBackfillPagesAllCandidates(t *testing.T) {
	n := activityCountriesBatchSize*2 + 5
	store := &fakeCountryStore{
		candidates: countryCandidates(n),
		fail:       map[string]bool{"a00003": true},
		changed:    map[string]bool{"a00001": true, "a00404": true},
	}
	res, aborted, failedIDs, err := runActivityCountriesBackfill(context.Background(), store,
		ActivityCountriesOptions{OwnedJobID: "job"}, 0)
	if err != nil || aborted {
		t.Fatalf("run: aborted=%v err=%v", aborted, err)
	}
	if res.Processed != n-1 || res.Failed != 1 || res.Changed != 2 {
		t.Fatalf("result = %+v, want processed %d, failed 1, changed 2", res, n-1)
	}
	if !slices.Equal(failedIDs, []string{"a00003"}) {
		t.Fatalf("failedIDs = %v", failedIDs)
	}
	if len(store.calls) != n || store.calls[4] != "u1/a00004" {
		t.Fatalf("calls = %d (5th %q), want %d with the candidate's own user", len(store.calls), store.calls[4], n)
	}
	if want := []int64{200, 400, int64(n)}; !slices.Equal(store.progress, want) {
		t.Fatalf("progress = %v, want %v", store.progress, want)
	}
}

func TestRunActivityCountriesBackfillAbortsOnHighFailureRate(t *testing.T) {
	store := &fakeCountryStore{candidates: countryCandidates(20), fail: map[string]bool{}}
	for _, c := range store.candidates {
		store.fail[c.ID] = true
	}
	_, aborted, failedIDs, err := runActivityCountriesBackfill(context.Background(), store, ActivityCountriesOptions{}, 0)
	if err != nil || !aborted {
		t.Fatalf("aborted=%v err=%v, want aborted without error", aborted, err)
	}
	if len(failedIDs) != 20 {
		t.Fatalf("failedIDs = %d, want 20", len(failedIDs))
	}
}

func TestRunActivityCountriesBackfillReturnsListError(t *testing.T) {
	store := &fakeCountryStore{listErr: errors.New("db down")}
	_, _, _, err := runActivityCountriesBackfill(context.Background(), store, ActivityCountriesOptions{}, 0)
	if err == nil {
		t.Fatal("want the list error")
	}
}

func TestRunActivityCountriesBackfillStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	store := &fakeCountryStore{candidates: countryCandidates(activityCountriesBatchSize + 1)}
	_, _, _, err := runActivityCountriesBackfill(ctx, store, ActivityCountriesOptions{}, 0)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(store.calls) > activityCountriesBatchSize {
		t.Fatalf("processed %d candidates after cancel, want at most one batch", len(store.calls))
	}
}
