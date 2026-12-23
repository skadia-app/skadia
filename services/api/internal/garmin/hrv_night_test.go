package garmin

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/muktihari/fit/kit/datetime"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func syntheticHRVValue(ts time.Time, ms uint16) proto.Message {
	m := mesgdef.NewHrvValue(nil)
	m.Timestamp, m.Value = ts, ms*128
	return m.ToMesg(nil)
}

// Every value of a night counts for the day on which its recording ends.
func TestMonitorMain_NightDay(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 6, 14, 21, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		end    time.Time
		offset time.Duration
		want   string
	}{
		"account zone":        {start.Add(80 * time.Minute), 0, "2026-06-15"},
		"offset in the file":  {start.Add(80 * time.Minute), time.Hour, "2026-06-14"},
		"sleep into daylight": {start.Add(17 * time.Hour), 0, "2026-06-15"},
	} {
		t.Run(name, func(t *testing.T) {
			messages := []proto.Message{syntheticFileID(typedef.File(68), start), syntheticHRVValue(tc.end, 50)}
			for at := start; at.Before(tc.end); at = at.Add(time.Hour) {
				messages = append(messages, syntheticHRVValue(at, 45))
			}
			offsets := 0
			if tc.offset != 0 {
				offsets = 1
				c := mesgdef.NewTimestampCorrelation(nil)
				c.Timestamp, c.LocalTimestamp = start, start.Add(tc.offset)
				messages = append(messages, c.ToMesg(nil))
			}
			raw, err := encodeSyntheticFIT(messages)
			if err != nil {
				t.Fatal(err)
			}
			got := parseMonitorMainFIT(raw, "user-1", berlin)
			if len(got.HRVNightValues) != len(messages)-1-offsets {
				t.Fatalf("values: %+v", got.HRVNightValues)
			}
			for _, v := range got.HRVNightValues {
				if v.CalendarDate != tc.want {
					t.Errorf("%s: day %s, want %s", v.TS, v.CalendarDate, tc.want)
				}
			}
		})
	}
}

func TestMonitorMain_TwoNights(t *testing.T) {
	var messages []proto.Message
	end := time.Date(2026, 6, 15, 5, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{end.Add(24 * time.Hour), end, end.Add(-7 * time.Hour), end.Add(-3 * time.Hour), end.Add(17 * time.Hour), end.Add(20 * time.Hour)} {
		messages = append(messages, syntheticHRVValue(at, 50))
	}
	raw, err := encodeSyntheticFIT(append([]proto.Message{syntheticFileID(typedef.File(68), end)}, messages...))
	if err != nil {
		t.Fatal(err)
	}
	var days []string
	for _, v := range parseMonitorMainFIT(raw, "user-1", time.UTC).HRVNightValues {
		days = append(days, v.CalendarDate)
	}
	if want := []string{"2026-06-15", "2026-06-15", "2026-06-15", "2026-06-16", "2026-06-16", "2026-06-16"}; !slices.Equal(days, want) {
		t.Errorf("days %v, want %v", days, want)
	}
}

func TestMonitorMain_StatusWithoutWeeklyMean(t *testing.T) {
	at := time.Date(2026, 6, 15, 5, 0, 0, 0, time.UTC)
	status := mesgdef.NewHrvStatusSummary(nil)
	status.Timestamp, status.LastNightAverage = at, 48*128
	raw, err := encodeSyntheticFIT([]proto.Message{syntheticFileID(typedef.File(68), at), status.ToMesg(nil)})
	if err != nil {
		t.Fatal(err)
	}
	got := parseMonitorMainFIT(raw, "user-1", time.UTC)
	if len(got.HRVSnapshots) != 1 || *got.HRVSnapshots[0].RmssdMS != 48 {
		t.Fatalf("snapshots: %+v", got.HRVSnapshots)
	}
	var extra map[string]any
	if err := json.Unmarshal([]byte(*got.HRVSnapshots[0].ExtraData), &extra); err != nil {
		t.Fatal(err)
	}
	if _, ok := extra["weekly_avg_ms"]; ok || extra["last_night_avg_ms"] != 48.0 {
		t.Errorf("extra data: %v", extra)
	}
}

// Message 281 describes heat and altitude acclimation.
func TestMetricsFIT_AcclimationIsNoHRV(t *testing.T) {
	at := time.Date(2026, 6, 15, 5, 0, 0, 0, time.UTC)
	raw, err := encodeSyntheticFIT([]proto.Message{
		syntheticFileID(typedef.File(44), at),
		syntheticMessage(281,
			syntheticField(253, basetype.Uint32, proto.Uint32(datetime.ToUint32(at))),
			syntheticField(0, basetype.Uint16, proto.Uint16(55*128))),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := parseMetricsFIT(raw, "user-1", time.UTC); got == nil || len(got.HRVNightValues) != 0 || len(got.HRVSnapshots) != 0 {
		t.Errorf("acclimation read as HRV: %+v", got)
	}
}

// archiveOnly records the files handed to the archive.
type archiveOnly struct {
	shadowfs.ShadowFS
	mu    sync.Mutex
	files []shadowfs.FileEntry
}

func (a *archiveOnly) Put(_ context.Context, entry shadowfs.FileEntry, _ io.Reader) (shadowfs.FileRecord, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.files = append(a.files, entry)
	return shadowfs.FileRecord{}, nil
}

func TestMonitorMain_StoresStatusWithoutWeeklyMean(t *testing.T) {
	p := healthJSONUser(t)
	at := time.Date(2026, 6, 15, 9, 0, 0, 0, time.UTC)
	status := mesgdef.NewHrvStatusSummary(nil)
	status.Timestamp, status.LastNightAverage = at, 48*128
	raw, err := encodeSyntheticFIT([]proto.Message{syntheticFileID(typedef.File(68), at), status.ToMesg(nil)})
	if err != nil {
		t.Fatal(err)
	}
	archive := &archiveOnly{}
	if _, err := processMonitorMainFIT(t.Context(), p.DB, archive, raw, p.UserID); err != nil {
		t.Fatal(err)
	}
	if len(archive.files) != 1 {
		t.Errorf("archived %d files, want 1", len(archive.files))
	}
	entries, err := p.DB.GetHealthHRV(t.Context(), p.UserID, "2026-06-15", "2026-06-15")
	if err != nil || len(entries) != 1 {
		t.Fatalf("%d entries, want the night mean only (%v)", len(entries), err)
	}
	if e := entries[0]; !e.IsDayValue || *e.RmssdMS != 48 || e.WeeklyAvgMS != nil {
		t.Errorf("entry %+v", e)
	}
}
