package garmin

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/muktihari/fit/kit/datetime"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func sleepNightFIT(t *testing.T, start, end time.Time, score uint8, extra ...proto.Message) []byte {
	t.Helper()
	assessment := mesgdef.NewSleepAssessment(nil)
	assessment.OverallSleepScore = score
	raw, err := encodeSyntheticFIT(append([]proto.Message{
		syntheticFileID(typedef.File(49), end), syntheticSleepEvent(start, 0), syntheticSleepEvent(end, 1), assessment.ToMesg(nil),
	}, extra...))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A night belongs to the day of waking in the zone of the device.
func TestSleepCalendarDate(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	end := time.Date(2026, 6, 14, 22, 30, 0, 0, time.UTC)
	offset := func(seconds int32) proto.Message {
		return syntheticMessage(mesgNumSleepMetadata,
			syntheticField(253, basetype.Uint32, proto.Uint32(datetime.ToUint32(end))),
			syntheticField(2, basetype.Sint32, proto.Int32(seconds)))
	}
	for name, tc := range map[string]struct {
		extra []proto.Message
		want  string
	}{
		"account zone":       {nil, "2026-06-15"},
		"offset in the file": {[]proto.Message{offset(-4 * 3600)}, "2026-06-14"},
	} {
		parsed, err := decodeSleep(sleepNightFIT(t, end.Add(-8*time.Hour), end, 80, tc.extra...), "user-1")
		if err != nil {
			t.Fatal(err)
		}
		if got := parsed.calendarDate(berlin); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}

// The platform export and the device files of the same nights supplement each
// other, whichever is imported first.
func TestSleepExportAndDevice(t *testing.T) {
	const export = `[
	 {"calendarDate":"2026-06-15","sleepStartTimestampGMT":"2026-06-15T03:00:00.0","sleepEndTimestampGMT":"2026-06-15T11:00:00.0","deepSleepSeconds":4001},
	 {"calendarDate":"2026-06-16","sleepStartTimestampGMT":"2026-06-16T03:00:00.0","sleepEndTimestampGMT":"2026-06-16T11:00:00.0","deepSleepSeconds":4002},
	 {"calendarDate":"2026-06-16","sleepStartTimestampGMT":"2026-06-16T17:00:00.0","sleepEndTimestampGMT":"2026-06-16T18:00:00.0","deepSleepSeconds":900},
	 {"calendarDate":"2026-06-17","sleepStartTimestampGMT":"2026-06-17T03:00:00.0","sleepEndTimestampGMT":"2026-06-17T11:00:00.0","deepSleepSeconds":4003}]`
	for _, exportFirst := range []bool{true, false} {
		p := healthJSONUser(t)
		steps := []func(){
			func() {
				if errs := runJSONArchive(t, p, map[string]string{"DI-Connect-Wellness/2026_sleepData.json": export}); len(errs) > 0 {
					t.Errorf("export: %v", errs)
				}
			},
			func() {
				for i := range 3 {
					start := time.Date(2026, 6, 15+i, 3, 0, 0, 0, time.UTC)
					raw := sleepNightFIT(t, start, start.Add(8*time.Hour), uint8(81+i))
					if _, err := processSleepFIT(t.Context(), p.DB, &archiveOnly{}, raw, p.UserID, &monitoringWindow{}); err != nil {
						t.Errorf("device night %d: %v", i, err)
					}
				}
			},
		}
		if !exportFirst {
			slices.Reverse(steps)
		}
		for _, step := range steps {
			step()
		}
		nights, err := p.DB.GetHealthSleep(t.Context(), p.UserID, "2026-06-01", "2026-06-30")
		if err != nil || len(nights) != 3 {
			t.Fatalf("export first %v: %d nights, %v", exportFirst, len(nights), err)
		}
		for i, n := range nights {
			if n.CalendarDate != time.Date(2026, 6, 15+i, 0, 0, 0, 0, time.UTC).Format(time.DateOnly) || *n.DeepSeconds != 4001+i || *n.ScoreOverall != 81+i {
				t.Errorf("export first %v: %s deep %d score %d", exportFirst, n.CalendarDate, *n.DeepSeconds, *n.ScoreOverall)
			}
		}
	}
}

// The account zone is far from the zone of the nights and the device files
// have no offset, so they name the day before. One import still keeps every
// night and its score, whichever source comes first.
func TestSleepExportAndDeviceInAnotherZone(t *testing.T) {
	hours := []float64{8, 7, 8.5, 7.5, 9}
	night := func(i int) (start, end time.Time) {
		end = time.Date(2026, 6, 14+i, 22, 0, 0, 0, time.UTC)
		return end.Add(-time.Duration(hours[i] * float64(time.Hour))), end
	}
	var records []string
	for i := range hours {
		start, end := night(i)
		records = append(records, fmt.Sprintf(`{"calendarDate":"2026-06-%d","sleepStartTimestampGMT":"%s","sleepEndTimestampGMT":"%s","deepSleepSeconds":%d}`,
			15+i, start.Format("2006-01-02T15:04:05.0"), end.Format("2006-01-02T15:04:05.0"), 4001+i))
	}
	export := "[" + strings.Join(records, ",") + "]"
	for _, exportFirst := range []bool{true, false} {
		p := healthJSONUser(t)
		importExport := func() {
			if errs := runJSONArchive(t, p, map[string]string{"DI-Connect-Wellness/2026_sleepData.json": export}); len(errs) > 0 {
				t.Errorf("export: %v", errs)
			}
		}
		if exportFirst {
			importExport()
		}
		for i := range hours {
			start, end := night(i)
			if _, err := processSleepFIT(t.Context(), p.DB, &archiveOnly{}, sleepNightFIT(t, start, end, uint8(81+i)), p.UserID, &monitoringWindow{}); err != nil {
				t.Errorf("device night %d: %v", i, err)
			}
		}
		if !exportFirst {
			importExport()
		}
		nights, err := p.DB.GetHealthSleep(t.Context(), p.UserID, "2026-06-01", "2026-06-30")
		if err != nil || len(nights) != len(hours) {
			t.Fatalf("export first %v: %d nights, %v", exportFirst, len(nights), err)
		}
		for i, n := range nights {
			if want := fmt.Sprintf("2026-06-%d", 15+i); n.CalendarDate != want || n.ScoreOverall == nil || *n.ScoreOverall != 81+i || *n.DeepSeconds != 4001+i {
				t.Errorf("export first %v: %s deep %d score %v, want %s", exportFirst, n.CalendarDate, *n.DeepSeconds, n.ScoreOverall, want)
			}
		}
	}
}

// Without the end of the night its day is unknown, so nothing is stored.
func TestSleepWithoutEnd(t *testing.T) {
	p := healthJSONUser(t)
	assessment := mesgdef.NewSleepAssessment(nil)
	assessment.OverallSleepScore = 33
	start := time.Date(2024, 6, 15, 3, 0, 0, 0, time.UTC)
	raw, err := encodeSyntheticFIT([]proto.Message{syntheticFileID(typedef.File(49), start), syntheticSleepEvent(start, 0), assessment.ToMesg(nil)})
	if err != nil {
		t.Fatal(err)
	}
	today := time.Now().UTC()
	if err := p.DB.UpsertHealthSleep(t.Context(), &model.HealthSleep{
		UserID: p.UserID, CalendarDate: today.Format(time.DateOnly), SleepStartUTC: new(today.Add(-8 * time.Hour)), SleepEndUTC: &today, SourceType: "garmin",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := processSleepFIT(t.Context(), p.DB, &archiveOnly{}, raw, p.UserID, &monitoringWindow{}); !errors.Is(err, database.ErrIncompleteSleep) {
		t.Errorf("error %v, want ErrIncompleteSleep", err)
	}
	nights, err := p.DB.GetHealthSleep(t.Context(), p.UserID, "2024-01-01", today.AddDate(0, 0, 1).Format(time.DateOnly))
	if err != nil || len(nights) != 1 || nights[0].ScoreOverall != nil {
		t.Errorf("nights %+v, %v", nights, err)
	}
}
