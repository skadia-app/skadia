package garmin

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

// One failed write does not stop the others of the same file.
func TestMonitoringFileStoresTheRestAfterAFailure(t *testing.T) {
	p := healthJSONUser(t)
	at := time.Date(2026, 6, 15, 9, 0, 0, 0, time.UTC)
	info := mesgdef.NewMonitoringInfo(nil)
	info.Timestamp, info.LocalTimestamp = at, at
	sample := mesgdef.NewMonitoring(nil)
	sample.Timestamp, sample.HeartRate = at, 61
	resting := mesgdef.NewMonitoringHrData(nil)
	resting.Timestamp, resting.CurrentDayRestingHeartRate, resting.RestingHeartRate = at, 50, 52
	raw, err := encodeSyntheticFIT([]proto.Message{syntheticFileID(typedef.FileMonitoringB, at), info.ToMesg(nil), sample.ToMesg(nil), resting.ToMesg(nil)})
	if err != nil {
		t.Fatal(err)
	}
	// The database refuses the samples of this user.
	if _, err := p.DB.Pool.Exec(t.Context(), `
		CREATE OR REPLACE FUNCTION test_refuse_samples() RETURNS trigger LANGUAGE plpgsql AS
			$$BEGIN RAISE EXCEPTION 'refused' USING ERRCODE = 'check_violation'; END$$;
		CREATE OR REPLACE TRIGGER test_refuse_samples BEFORE INSERT ON health_monitoring_samples
			FOR EACH ROW WHEN (NEW.user_id = '`+p.UserID+`') EXECUTE FUNCTION test_refuse_samples()`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := p.DB.Pool.Exec(context.Background(), `
			DROP TRIGGER test_refuse_samples ON health_monitoring_samples; DROP FUNCTION test_refuse_samples()`); err != nil {
			t.Error(err)
		}
	})
	var window monitoringWindow
	_, err = processMonitoringBFIT(t.Context(), p.DB, &archiveOnly{}, raw, p.UserID, &window)
	if !errors.Is(err, importdiag.ErrSomeRecordsFailed) || importdiag.LogReason(err) != "some records failed: database error (SQLSTATE 23514)" {
		t.Errorf("error %v, reason %q", err, importdiag.LogReason(err))
	}
	if window != (monitoringWindow{}) {
		t.Errorf("window %+v covers samples that were not stored", window)
	}
	rows, err := p.DB.GetHealthDailySummaries(t.Context(), p.UserID, "2026-06-15", "2026-06-15")
	if err != nil || len(rows) != 1 || rows[0].RestingHeartRate == nil || *rows[0].RestingHeartRate != 50 {
		t.Errorf("resting heart rate not stored: %+v %v", rows, err)
	}
}

func TestFITWrites(t *testing.T) {
	failure := errors.New("database error")
	for _, tc := range []struct {
		name    string
		results []error
		want    string
	}{
		{"all stored", []error{nil, nil}, ""},
		{"all failed", []error{failure, failure}, "database error"},
		{"first stored", []error{nil, failure}, "some records failed"},
		{"last stored", []error{failure, nil}, "some records failed"},
		{"canceled in between", []error{nil, context.Canceled}, "canceled"},
		{"canceled after a failure", []error{nil, failure, context.Canceled}, "canceled"},
		{"timed out after a failure", []error{failure, nil, context.DeadlineExceeded}, "timeout"},
	} {
		var writes fitWrites
		for _, err := range tc.results {
			writes.record(err)
		}
		skipped, err := writes.result()
		if got := importdiag.SafeErrorReason(err); got != tc.want || skipped != "" {
			t.Errorf("%s: %q, skipped %q, want %q", tc.name, got, skipped, tc.want)
		}
	}
	var none fitWrites
	if skipped, err := none.result(); skipped != skippedNoData || err != nil {
		t.Errorf("nothing to store: skipped %q, %v", skipped, err)
	}
}
