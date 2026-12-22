package fitimport

import (
	"bytes"
	"errors"
	"github.com/skadia-app/skadia/services/api/internal/activitytime"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// windowTestStart is a synthetic anchor time for the activity-window tests.
var windowTestStart = time.Date(2021, 3, 7, 9, 0, 0, 0, time.UTC)

// windowTestSession describes the session summary of a synthetic FIT file.
// Zero durations are written as zero; nil pointers are left invalid.
type windowTestSession struct {
	timestamp time.Time // zero = field missing
	elapsed   *time.Duration
	timer     *time.Duration
}

// encodeWindowTestFIT builds a single-session cycling FIT file. Records carry
// only a timestamp and a heart rate (no GPS, no speed), one every interval
// from windowTestStart up to and including recordSpan. When summaryFirst is
// true the session message precedes the records, as some recorders write it.
func encodeWindowTestFIT(t *testing.T, s windowTestSession, recordSpan, interval time.Duration, summaryFirst bool) []byte {
	t.Helper()

	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.Manufacturer = typedef.ManufacturerDevelopment
	fileID.TimeCreated = windowTestStart

	var records []proto.Message
	for off := time.Duration(0); off <= recordSpan; off += interval {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp = windowTestStart.Add(off)
		rec.HeartRate = 120
		records = append(records, rec.ToMesg(nil))
	}

	sess := mesgdef.NewSession(nil)
	sess.StartTime = windowTestStart
	sess.Timestamp = s.timestamp
	sess.Sport = typedef.SportCycling
	if s.elapsed != nil {
		sess.TotalElapsedTime = uint32(s.elapsed.Milliseconds())
	}
	if s.timer != nil {
		sess.TotalTimerTime = uint32(s.timer.Milliseconds())
	}

	messages := []proto.Message{fileID.ToMesg(nil)}
	if summaryFirst {
		messages = append(messages, sess.ToMesg(nil))
		messages = append(messages, records...)
	} else {
		messages = append(messages, records...)
		messages = append(messages, sess.ToMesg(nil))
	}

	buf := new(bytes.Buffer)
	if err := encoder.New(buf).Encode(&proto.FIT{Messages: messages}); err != nil {
		t.Fatalf("encode synthetic FIT: %v", err)
	}
	return buf.Bytes()
}

func parseWindowTestFIT(t *testing.T, raw []byte) (started, ended time.Time, elapsedS, movingS int) {
	t.Helper()
	data, err := ParseFIT(bytes.NewReader(raw), "window.fit")
	if err != nil {
		t.Fatalf("ParseFIT: %v", err)
	}
	return data.StartedAt, data.EndedAt, data.ElapsedTimeS, data.MovingTimeS
}

// A summary-first file stores session.timestamp == start_time. The end must
// come from start + total_elapsed_time instead of collapsing to the start.
func TestParseFIT_SummaryFirstSessionTimestampEqualsStart(t *testing.T) {
	raw := encodeWindowTestFIT(t, windowTestSession{
		timestamp: windowTestStart,
		elapsed:   new(40 * time.Minute),
		timer:     new(38 * time.Minute),
	}, 40*time.Minute, 10*time.Second, true)

	started, ended, elapsed, moving := parseWindowTestFIT(t, raw)

	if !started.Equal(windowTestStart) {
		t.Errorf("StartedAt = %v, want %v", started, windowTestStart)
	}
	if want := windowTestStart.Add(40 * time.Minute); !ended.Equal(want) {
		t.Errorf("EndedAt = %v, want %v", ended, want)
	}
	if elapsed != 2400 {
		t.Errorf("ElapsedTimeS = %d, want 2400", elapsed)
	}
	if moving != 2280 {
		t.Errorf("MovingTimeS = %d, want 2280", moving)
	}
}

// A broken exporter closes the session after two seconds although the timer
// ran for 36 minutes and the records span 43 minutes. Timer time above
// elapsed time violates the FIT semantics, so the records decide the window.
func TestParseFIT_BrokenShortSessionUsesRecordSpan(t *testing.T) {
	raw := encodeWindowTestFIT(t, windowTestSession{
		timestamp: windowTestStart.Add(2 * time.Second),
		elapsed:   new(2 * time.Second),
		timer:     new(36 * time.Minute),
	}, 43*time.Minute, 5*time.Second, false)

	_, ended, elapsed, moving := parseWindowTestFIT(t, raw)

	if want := windowTestStart.Add(43 * time.Minute); !ended.Equal(want) {
		t.Errorf("EndedAt = %v, want %v", ended, want)
	}
	if elapsed != 43*60 {
		t.Errorf("ElapsedTimeS = %d, want %d", elapsed, 43*60)
	}
	if moving != 36*60 {
		t.Errorf("MovingTimeS = %d, want %d", moving, 36*60)
	}
	if moving > elapsed {
		t.Errorf("MovingTimeS %d exceeds ElapsedTimeS %d", moving, elapsed)
	}
}

// A session without a timestamp must still get an end time: from
// start + total_elapsed_time when present, otherwise from the last record.
func TestParseFIT_MissingSessionTimestamp(t *testing.T) {
	t.Run("elapsed present", func(t *testing.T) {
		raw := encodeWindowTestFIT(t, windowTestSession{
			elapsed: new(30 * time.Minute),
			timer:   new(30 * time.Minute),
		}, 30*time.Minute, 10*time.Second, false)

		_, ended, elapsed, _ := parseWindowTestFIT(t, raw)
		if want := windowTestStart.Add(30 * time.Minute); !ended.Equal(want) {
			t.Errorf("EndedAt = %v, want %v", ended, want)
		}
		if elapsed != 1800 {
			t.Errorf("ElapsedTimeS = %d, want 1800", elapsed)
		}
	})
	t.Run("no session totals", func(t *testing.T) {
		raw := encodeWindowTestFIT(t, windowTestSession{}, 25*time.Minute, 10*time.Second, false)

		_, ended, elapsed, _ := parseWindowTestFIT(t, raw)
		if want := windowTestStart.Add(25 * time.Minute); !ended.Equal(want) {
			t.Errorf("EndedAt = %v, want %v", ended, want)
		}
		if elapsed != 1500 {
			t.Errorf("ElapsedTimeS = %d, want 1500", elapsed)
		}
	})
}

// The session timestamp marks the saving. A recording left on the summary screen
// ends with its reported duration.
func TestParseFIT_LateSavingDoesNotExtendTotal(t *testing.T) {
	raw := encodeWindowTestFIT(t, windowTestSession{
		timestamp: windowTestStart.Add(35 * time.Minute),
		elapsed:   new(30 * time.Minute),
		timer:     new(28 * time.Minute),
	}, 30*time.Minute, 10*time.Second, false)

	data, err := ParseFIT(bytes.NewReader(raw), "window.fit")
	if err != nil {
		t.Fatal(err)
	}
	if want := windowTestStart.Add(30 * time.Minute); !data.EndedAt.Equal(want) {
		t.Errorf("EndedAt = %v, want %v", data.EndedAt, want)
	}
	if data.ElapsedTimeS != 1800 || data.TimerTimeS == nil || *data.TimerTimeS != 1680 || data.MovingTimeS != 1680 {
		t.Errorf("elapsed=%d timer=%v moving=%d, want 1800, 1680, 1680", data.ElapsedTimeS, data.TimerTimeS, data.MovingTimeS)
	}
}

// File times count whole seconds, so records can run a second past the summary.
// That is no continuation and leaves the device timer valid.
func TestParseFIT_RoundedTailKeepsTimer(t *testing.T) {
	stopAt := func(at time.Duration) []proto.Message {
		return []proto.Message{windowTestTimerEvent(0, typedef.EventTypeStart), windowTestTimerEvent(at, typedef.EventTypeStopAll)}
	}
	for _, tc := range []struct {
		name           string
		elapsed, timer time.Duration
		last           time.Duration
		events         []proto.Message
		wantElapsed    int
		wantTimer      int
	}{
		{"no stop", 30 * time.Minute, 25 * time.Minute, 1801 * time.Second, nil, 1801, 1500},
		{"stop at the reported end", 30 * time.Minute, 30 * time.Minute, 1801 * time.Second, stopAt(30 * time.Minute), 1800, 1800},
		{"stop rounded up", 3600400 * time.Millisecond, 3600400 * time.Millisecond, 3601 * time.Second, stopAt(3601 * time.Second), 3601, 3600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := windowTestSessionMesg(typedef.SportCycling, 0, tc.elapsed, tc.elapsed, tc.timer)
			raw := encodeWindowTestMessages(t, tc.events, windowTestRecords(0, tc.last, time.Second), []proto.Message{session})
			data, err := ParseFIT(bytes.NewReader(raw), "tail.fit")
			if err != nil {
				t.Fatal(err)
			}
			if data.ElapsedTimeS != tc.wantElapsed || data.TimerTimeS == nil || *data.TimerTimeS != tc.wantTimer {
				t.Errorf("elapsed=%d timer=%v, want %d and %d", data.ElapsedTimeS, data.TimerTimeS, tc.wantElapsed, tc.wantTimer)
			}
		})
	}
}

// Records written after the session end belong to the stored stream, so the
// window must cover them.
func TestParseFIT_TrailingRecordsExtendWindow(t *testing.T) {
	raw := encodeWindowTestFIT(t, windowTestSession{
		timestamp: windowTestStart.Add(30 * time.Minute),
		elapsed:   new(30 * time.Minute),
		timer:     new(30 * time.Minute),
	}, 32*time.Minute, 10*time.Second, false)

	_, ended, elapsed, _ := parseWindowTestFIT(t, raw)
	if want := windowTestStart.Add(32 * time.Minute); !ended.Equal(want) {
		t.Errorf("EndedAt = %v, want %v", ended, want)
	}
	if elapsed != 32*60 {
		t.Errorf("ElapsedTimeS = %d, want %d", elapsed, 32*60)
	}
}

// Two same-sport sessions are merged into one activity. Session totals are
// summed by mergeSessionTotals, so the record span of the whole file must not
// be added on top. Both sessions are summary-first (timestamp == start_time).
func TestParseMultiSessionFIT_SameSportSummaryFirstWindow(t *testing.T) {
	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.Manufacturer = typedef.ManufacturerDevelopment
	fileID.TimeCreated = windowTestStart

	newSession := func(start time.Time, d time.Duration) proto.Message {
		s := mesgdef.NewSession(nil)
		s.StartTime = start
		s.Timestamp = start
		s.Sport = typedef.SportCycling
		s.TotalElapsedTime = uint32(d.Milliseconds())
		s.TotalTimerTime = uint32(d.Milliseconds())
		return s.ToMesg(nil)
	}

	messages := []proto.Message{
		fileID.ToMesg(nil),
		newSession(windowTestStart, 20*time.Minute),
		newSession(windowTestStart.Add(20*time.Minute), 20*time.Minute),
	}
	for off := time.Duration(0); off <= 40*time.Minute; off += 10 * time.Second {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp = windowTestStart.Add(off)
		rec.HeartRate = 120
		messages = append(messages, rec.ToMesg(nil))
	}
	buf := new(bytes.Buffer)
	if err := encoder.New(buf).Encode(&proto.FIT{Messages: messages}); err != nil {
		t.Fatalf("encode synthetic FIT: %v", err)
	}

	got, err := ParseMultiSessionFIT(buf.Bytes(), "merged.fit")
	if err != nil {
		t.Fatalf("ParseMultiSessionFIT: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("activities = %d, want 1", len(got))
	}
	ad := got[0]
	if want := windowTestStart.Add(40 * time.Minute); !ad.EndedAt.Equal(want) {
		t.Errorf("EndedAt = %v, want %v", ad.EndedAt, want)
	}
	if ad.ElapsedTimeS != 2400 {
		t.Errorf("ElapsedTimeS = %d, want 2400", ad.ElapsedTimeS)
	}
	if ad.MovingTimeS != 2400 {
		t.Errorf("MovingTimeS = %d, want 2400", ad.MovingTimeS)
	}
}

// encodeWindowTestMessages encodes a synthetic FIT file: a file id followed by
// the given messages in order.
func encodeWindowTestMessages(t *testing.T, messages ...[]proto.Message) []byte {
	t.Helper()
	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.Manufacturer = typedef.ManufacturerDevelopment
	fileID.TimeCreated = windowTestStart

	all := []proto.Message{fileID.ToMesg(nil)}
	for _, m := range messages {
		all = append(all, m...)
	}
	buf := new(bytes.Buffer)
	if err := encoder.New(buf).Encode(&proto.FIT{Messages: all}); err != nil {
		t.Fatalf("encode synthetic FIT: %v", err)
	}
	return buf.Bytes()
}

// windowTestRecords returns heart-rate-only records from windowTestStart+from
// up to and including windowTestStart+to, one every interval.
func windowTestRecords(from, to, interval time.Duration) []proto.Message {
	var records []proto.Message
	for off := from; off <= to; off += interval {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp = windowTestStart.Add(off)
		rec.HeartRate = 120
		records = append(records, rec.ToMesg(nil))
	}
	return records
}

// windowTestSessionMesg returns a session starting at windowTestStart+start.
// end is the session timestamp offset; elapsed and timer are left invalid
// when negative.
func windowTestSessionMesg(sport typedef.Sport, start, end, elapsed, timer time.Duration) proto.Message {
	s := mesgdef.NewSession(nil)
	s.StartTime = windowTestStart.Add(start)
	s.Timestamp = windowTestStart.Add(end)
	s.Sport = sport
	if elapsed >= 0 {
		s.TotalElapsedTime = uint32(elapsed.Milliseconds())
	}
	if timer >= 0 {
		s.TotalTimerTime = uint32(timer.Milliseconds())
	}
	return s.ToMesg(nil)
}

func windowTestTimerEvent(at time.Duration, eventType typedef.EventType) proto.Message {
	e := mesgdef.NewEvent(nil)
	e.Timestamp = windowTestStart.Add(at)
	e.Event = typedef.EventTimer
	e.EventType = eventType
	return e.ToMesg(nil)
}

// A record with a far-future clock (time jump before the clock is synced) is
// not contiguous with the recording, so it must not move the end or the
// elapsed time.
func TestParseFIT_FarFutureRecordDoesNotExtendWindow(t *testing.T) {
	session := windowTestSessionMesg(typedef.SportCycling, 0, 30*time.Minute, 30*time.Minute, 30*time.Minute)
	farFuture := windowTestRecords(72*time.Hour, 72*time.Hour, time.Second)

	t.Run("after a regular recording", func(t *testing.T) {
		raw := encodeWindowTestMessages(t, windowTestRecords(0, 30*time.Minute, 10*time.Second), farFuture, []proto.Message{session})
		_, ended, elapsed, _ := parseWindowTestFIT(t, raw)
		if want := windowTestStart.Add(30 * time.Minute); !ended.Equal(want) {
			t.Errorf("EndedAt = %v, want %v", ended, want)
		}
		if elapsed != 1800 {
			t.Errorf("ElapsedTimeS = %d, want 1800", elapsed)
		}
	})
	t.Run("only record", func(t *testing.T) {
		raw := encodeWindowTestMessages(t, farFuture, []proto.Message{session})
		_, ended, elapsed, _ := parseWindowTestFIT(t, raw)
		if want := windowTestStart.Add(30 * time.Minute); !ended.Equal(want) {
			t.Errorf("EndedAt = %v, want %v", ended, want)
		}
		if elapsed != 1800 {
			t.Errorf("ElapsedTimeS = %d, want 1800", elapsed)
		}
	})
}

// Records whose clock jumped two hours ahead form a chain of their own; it is
// separated from the session end by more than the recording-gap threshold.
func TestParseFIT_ClockJumpRecordsDoNotExtendWindow(t *testing.T) {
	raw := encodeWindowTestMessages(t,
		windowTestRecords(0, 30*time.Minute, 10*time.Second),
		windowTestRecords(2*time.Hour, 2*time.Hour+5*time.Minute, 10*time.Second),
		[]proto.Message{windowTestSessionMesg(typedef.SportCycling, 0, 30*time.Minute, 30*time.Minute, 30*time.Minute)},
	)
	_, ended, elapsed, _ := parseWindowTestFIT(t, raw)
	if want := windowTestStart.Add(30 * time.Minute); !ended.Equal(want) {
		t.Errorf("EndedAt = %v, want %v", ended, want)
	}
	if elapsed != 1800 {
		t.Errorf("ElapsedTimeS = %d, want 1800", elapsed)
	}
}

// Records written after the timer was stopped (recovery heart rate before the
// activity is saved) are not part of the activity window.
func TestParseFIT_RecordsAfterTimerStopDoNotExtendWindow(t *testing.T) {
	session := []proto.Message{windowTestSessionMesg(typedef.SportCycling, 0, 30*time.Minute, 30*time.Minute, 30*time.Minute)}
	records := windowTestRecords(0, 32*time.Minute, 10*time.Second)

	t.Run("stopped", func(t *testing.T) {
		raw := encodeWindowTestMessages(t,
			[]proto.Message{windowTestTimerEvent(0, typedef.EventTypeStart)},
			records,
			[]proto.Message{windowTestTimerEvent(30*time.Minute, typedef.EventTypeStopAll)},
			session,
		)
		_, ended, elapsed, _ := parseWindowTestFIT(t, raw)
		if want := windowTestStart.Add(30 * time.Minute); !ended.Equal(want) {
			t.Errorf("EndedAt = %v, want %v", ended, want)
		}
		if elapsed != 1800 {
			t.Errorf("ElapsedTimeS = %d, want 1800", elapsed)
		}
	})
	// A timer started again after the last stop was still running when the
	// file ended, so the stop does not bound the window.
	t.Run("restarted", func(t *testing.T) {
		raw := encodeWindowTestMessages(t,
			records,
			[]proto.Message{
				windowTestTimerEvent(10*time.Minute, typedef.EventTypeStopAll),
				windowTestTimerEvent(11*time.Minute, typedef.EventTypeStart),
			},
			session,
		)
		_, ended, elapsed, _ := parseWindowTestFIT(t, raw)
		if want := windowTestStart.Add(32 * time.Minute); !ended.Equal(want) {
			t.Errorf("EndedAt = %v, want %v", ended, want)
		}
		if elapsed != 32*60 {
			t.Errorf("ElapsedTimeS = %d, want %d", elapsed, 32*60)
		}
	})
}

// Identical record gaps can be pauses or sensor dropouts. The session
// timer tells them apart without ever changing the wall-clock total.
func TestParseFIT_GapDuringSession(t *testing.T) {
	t.Run("dropout while the timer runs", func(t *testing.T) {
		raw := encodeWindowTestMessages(t,
			windowTestRecords(0, 10*time.Minute, 10*time.Second),
			windowTestRecords(20*time.Minute, 40*time.Minute, 10*time.Second),
			[]proto.Message{windowTestSessionMesg(typedef.SportCycling, 0, 40*time.Minute, 40*time.Minute, 40*time.Minute)},
		)
		_, _, elapsed, moving := parseWindowTestFIT(t, raw)
		if elapsed != 2400 {
			t.Errorf("ElapsedTimeS = %d, want 2400", elapsed)
		}
		if moving != 2400 {
			t.Errorf("MovingTimeS = %d, want 2400", moving)
		}
	})
	t.Run("gap excluded by the timer", func(t *testing.T) {
		raw := encodeWindowTestMessages(t,
			windowTestRecords(0, 10*time.Minute, 10*time.Second),
			windowTestRecords(4*time.Hour+40*time.Minute, 5*time.Hour, 10*time.Second),
			[]proto.Message{windowTestSessionMesg(typedef.SportCycling, 0, 5*time.Hour, 5*time.Hour, 30*time.Minute)},
		)
		_, ended, elapsed, moving := parseWindowTestFIT(t, raw)
		if want := windowTestStart.Add(5 * time.Hour); !ended.Equal(want) {
			t.Errorf("EndedAt = %v, want %v", ended, want)
		}
		if elapsed != 5*3600 {
			t.Errorf("ElapsedTimeS = %d, want 18000", elapsed)
		}
		if moving != 1800 {
			t.Errorf("MovingTimeS = %d, want 1800", moving)
		}
	})
}

// The window covers the resolved elapsed time even when the records do not:
// a session closed after two seconds with a 36-minute timer and only one
// minute of records ends 36 minutes after the start.
func TestParseFIT_WindowCoversResolvedElapsedTime(t *testing.T) {
	raw := encodeWindowTestMessages(t,
		windowTestRecords(0, time.Minute, 5*time.Second),
		[]proto.Message{windowTestSessionMesg(typedef.SportCycling, 0, 2*time.Second, 2*time.Second, 36*time.Minute)},
	)
	_, ended, elapsed, moving := parseWindowTestFIT(t, raw)
	if elapsed != 36*60 {
		t.Errorf("ElapsedTimeS = %d, want %d", elapsed, 36*60)
	}
	if want := windowTestStart.Add(36 * time.Minute); !ended.Equal(want) {
		t.Errorf("EndedAt = %v, want %v", ended, want)
	}
	if moving > elapsed {
		t.Errorf("MovingTimeS %d exceeds ElapsedTimeS %d", moving, elapsed)
	}
}

func parseMergedWindowTestFIT(t *testing.T, raw []byte) *model.ActivityData {
	t.Helper()
	got, err := ParseMultiSessionFIT(raw, "merged.fit")
	if err != nil {
		t.Fatalf("ParseMultiSessionFIT: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("activities = %d, want 1", len(got))
	}
	return got[0]
}

// Merged same-sport file whose second session comes from an exporter that
// closes the session after two seconds while its timer ran 20 minutes: the
// timer raise applies per session, and moving time never exceeds elapsed.
func TestParseMultiSessionFIT_SameSportBrokenSecondSession(t *testing.T) {
	raw := encodeWindowTestMessages(t,
		windowTestRecords(0, 40*time.Minute, 10*time.Second),
		[]proto.Message{
			windowTestSessionMesg(typedef.SportCycling, 0, 20*time.Minute, 20*time.Minute, 20*time.Minute),
			windowTestSessionMesg(typedef.SportCycling, 20*time.Minute, 20*time.Minute+2*time.Second, 2*time.Second, 20*time.Minute),
		},
	)
	ad := parseMergedWindowTestFIT(t, raw)
	if ad.ElapsedTimeS != 2400 {
		t.Errorf("ElapsedTimeS = %d, want 2400", ad.ElapsedTimeS)
	}
	if ad.MovingTimeS != 2400 {
		t.Errorf("MovingTimeS = %d, want 2400", ad.MovingTimeS)
	}
	if want := windowTestStart.Add(40 * time.Minute); !ad.EndedAt.Equal(want) {
		t.Errorf("EndedAt = %v, want %v", ad.EndedAt, want)
	}
}

// The merged activity starts with its earliest session, whatever the order of
// the session messages in the file.
func TestParseMultiSessionFIT_SameSportStartIsEarliestSession(t *testing.T) {
	raw := encodeWindowTestMessages(t,
		windowTestRecords(0, 40*time.Minute, 10*time.Second),
		[]proto.Message{
			windowTestSessionMesg(typedef.SportCycling, 20*time.Minute, 40*time.Minute, 20*time.Minute, 20*time.Minute),
			windowTestSessionMesg(typedef.SportCycling, 0, 20*time.Minute, 20*time.Minute, 20*time.Minute),
		},
	)
	ad := parseMergedWindowTestFIT(t, raw)
	if !ad.StartedAt.Equal(windowTestStart) {
		t.Errorf("StartedAt = %v, want %v", ad.StartedAt, windowTestStart)
	}
	if want := windowTestStart.Add(40 * time.Minute); !ad.EndedAt.Equal(want) {
		t.Errorf("EndedAt = %v, want %v", ad.EndedAt, want)
	}
	if ad.ElapsedTimeS != 2400 {
		t.Errorf("ElapsedTimeS = %d, want 2400", ad.ElapsedTimeS)
	}
}

// A merged file must not extend its window to a far-future record either.
func TestParseMultiSessionFIT_SameSportFarFutureRecord(t *testing.T) {
	raw := encodeWindowTestMessages(t,
		windowTestRecords(0, 40*time.Minute, 10*time.Second),
		windowTestRecords(72*time.Hour, 72*time.Hour, time.Second),
		[]proto.Message{
			windowTestSessionMesg(typedef.SportCycling, 0, 20*time.Minute, 20*time.Minute, 20*time.Minute),
			windowTestSessionMesg(typedef.SportCycling, 20*time.Minute, 40*time.Minute, 20*time.Minute, 20*time.Minute),
		},
	)
	ad := parseMergedWindowTestFIT(t, raw)
	if want := windowTestStart.Add(40 * time.Minute); !ad.EndedAt.Equal(want) {
		t.Errorf("EndedAt = %v, want %v", ad.EndedAt, want)
	}
}

// Multisport file whose first discipline has no total_elapsed_time: its
// records end at the session timestamp (summary-last) or at the next
// discipline's start (summary-first, timestamp == start). The child must not
// take the records of later disciplines.
func TestParseMultiSessionFIT_MultisportSessionWithoutElapsed(t *testing.T) {
	const invalid = time.Duration(-1)
	bike := windowTestSessionMesg(typedef.SportCycling, 20*time.Minute, 50*time.Minute, 30*time.Minute, 30*time.Minute)
	records := windowTestRecords(0, 50*time.Minute, 10*time.Second)

	for _, tc := range []struct {
		name string
		run  proto.Message
	}{
		{"summary last", windowTestSessionMesg(typedef.SportRunning, 0, 20*time.Minute, invalid, invalid)},
		{"summary first", windowTestSessionMesg(typedef.SportRunning, 0, 0, invalid, invalid)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := encodeWindowTestMessages(t, records, []proto.Message{tc.run, bike})
			got, err := ParseMultiSessionFIT(raw, "multisport.fit")
			if err != nil {
				t.Fatalf("ParseMultiSessionFIT: %v", err)
			}
			if len(got) != 2 {
				t.Fatalf("activities = %d, want 2", len(got))
			}
			var run *model.ActivityData
			for _, ad := range got {
				if ad.SportType == "running" {
					run = ad
				}
			}
			if run == nil {
				t.Fatalf("no running child in %d activities", len(got))
			}
			if want := windowTestStart.Add(20 * time.Minute); !run.EndedAt.Equal(want) {
				t.Errorf("running EndedAt = %v, want %v", run.EndedAt, want)
			}
			if run.ElapsedTimeS != 1200 {
				t.Errorf("running ElapsedTimeS = %d, want 1200", run.ElapsedTimeS)
			}
		})
	}
}

// With speed records the stream moving time refines the device timer, and
// the result stays within elapsed time.
func TestParseFIT_StreamRefinedMovingTimeWithinElapsed(t *testing.T) {
	var records []proto.Message
	for off := time.Duration(0); off <= 30*time.Minute; off += 10 * time.Second {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp = windowTestStart.Add(off)
		rec.HeartRate = 120
		if off <= 20*time.Minute {
			rec.Speed = 5000 // 5 m/s
		} else {
			rec.Speed = 0
		}
		records = append(records, rec.ToMesg(nil))
	}
	raw := encodeWindowTestMessages(t, records,
		[]proto.Message{windowTestSessionMesg(typedef.SportCycling, 0, 30*time.Minute, 30*time.Minute, 30*time.Minute)})

	_, ended, elapsed, moving := parseWindowTestFIT(t, raw)
	if want := windowTestStart.Add(30 * time.Minute); !ended.Equal(want) {
		t.Errorf("EndedAt = %v, want %v", ended, want)
	}
	if elapsed != 1800 {
		t.Errorf("ElapsedTimeS = %d, want 1800", elapsed)
	}
	if moving != 1200 {
		t.Errorf("MovingTimeS = %d, want 1200", moving)
	}
}

// encodeFinalSportTestFIT builds a FIT file of the given sport with speed
// records every 10 s: 600 s at 3 m/s, then 600 s at 0.3 m/s. The device
// timer runs for all 1200 s. sessions splits it into that many same-sport
// sessions of equal length.
func encodeFinalSportTestFIT(t *testing.T, sport typedef.Sport, sessions int) []byte {
	t.Helper()
	var records []proto.Message
	for off := time.Duration(0); off <= 20*time.Minute; off += 10 * time.Second {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp = windowTestStart.Add(off)
		rec.HeartRate = 120
		rec.Speed = 3000 // 3 m/s
		if off > 10*time.Minute {
			rec.Speed = 300 // 0.3 m/s
		}
		records = append(records, rec.ToMesg(nil))
	}
	part := 20 * time.Minute / time.Duration(sessions)
	var sessionMsgs []proto.Message
	for i := range sessions {
		from := time.Duration(i) * part
		sessionMsgs = append(sessionMsgs, windowTestSessionMesg(sport, from, from+part, part, part))
	}
	return encodeWindowTestMessages(t, records, sessionMsgs)
}

// An untyped FIT file is parsed with the placeholder sport's threshold, which
// counts the 0.3 m/s stretch. When an importer or a reprocess applies the
// final sport (running), moving time follows that sport's threshold, still
// bounded by the device timer.
func TestParseFIT_UntypedMovingTimeFollowsFinalSport(t *testing.T) {
	data, err := ParseFIT(bytes.NewReader(encodeFinalSportTestFIT(t, typedef.SportGeneric, 1)), "untyped.fit")
	if err != nil {
		t.Fatalf("ParseFIT: %v", err)
	}
	if data.SportType != "generic" && data.SportType != "unknown" {
		t.Fatalf("SportType = %q, want a placeholder sport", data.SportType)
	}
	if data.ElapsedTimeS != 1200 || data.MovingTimeS != 1200 {
		t.Fatalf("parsed elapsed/moving = %d/%d, want 1200/1200", data.ElapsedTimeS, data.MovingTimeS)
	}

	activityutil.RecomputeMovingTimeForSport(data, "running", "")
	if data.MovingTimeS != 600 {
		t.Fatalf("running MovingTimeS = %d, want 600", data.MovingTimeS)
	}

	// Recomputing with the parsed tuple restores the import result.
	activityutil.RecomputeMovingTimeForSport(data, "generic", "")
	if data.MovingTimeS != 1200 {
		t.Fatalf("generic MovingTimeS = %d, want 1200", data.MovingTimeS)
	}
}

// A merged same-sport file applies the same rule to the summed device timer:
// the stream refinement covers all sessions, so recomputing with the parsed
// tuple reproduces the import result and the final sport refines it.
func TestParseMultiSessionFIT_SameSportMovingTimeFollowsFinalSport(t *testing.T) {
	data := parseMergedWindowTestFIT(t, encodeFinalSportTestFIT(t, typedef.SportGeneric, 2))
	if data.ElapsedTimeS != 1200 || data.MovingTimeS != 1200 {
		t.Fatalf("parsed elapsed/moving = %d/%d, want 1200/1200", data.ElapsedTimeS, data.MovingTimeS)
	}
	parsedSport := data.SportType

	activityutil.RecomputeMovingTimeForSport(data, "running", "")
	if data.MovingTimeS != 600 {
		t.Fatalf("running MovingTimeS = %d, want 600", data.MovingTimeS)
	}
	activityutil.RecomputeMovingTimeForSport(data, parsedSport, "")
	if data.MovingTimeS != 1200 {
		t.Fatalf("%s MovingTimeS = %d, want 1200", parsedSport, data.MovingTimeS)
	}
}

// The stream refinement of a merged same-sport file bounds the summed timer of
// all sessions, not only the first session's timer: the 0.3 m/s stretch in
// the second session is below the running threshold.
func TestParseMultiSessionFIT_SameSportStreamRefinesSummedTimer(t *testing.T) {
	data := parseMergedWindowTestFIT(t, encodeFinalSportTestFIT(t, typedef.SportRunning, 2))
	if data.SportType != "running" {
		t.Fatalf("SportType = %q, want running", data.SportType)
	}
	if data.ElapsedTimeS != 1200 {
		t.Fatalf("ElapsedTimeS = %d, want 1200", data.ElapsedTimeS)
	}
	if data.MovingTimeS != 600 || timerSeconds(data.TimerTimeS) != 1200 {
		t.Fatalf("moving/timer = %d/%v, want 600/1200", data.MovingTimeS, data.TimerTimeS)
	}
}

// windowTestDistanceRecords returns records from windowTestStart+from up to and
// including windowTestStart+to, one every interval, whose cumulative distance
// starts at startM and grows by speedMS metres per second.
func windowTestDistanceRecords(from, to, interval time.Duration, startM, speedMS float64) []proto.Message {
	var records []proto.Message
	for off := from; off <= to; off += interval {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp = windowTestStart.Add(off)
		rec.HeartRate = 120
		rec.Distance = uint32((startM + (off-from).Seconds()*speedMS) * 100)
		records = append(records, rec.ToMesg(nil))
	}
	return records
}

// windowTestSessionWithDistance returns a cycling session like
// windowTestSessionMesg with a total distance.
func windowTestSessionWithDistance(start, end, elapsed, timer time.Duration, distanceM float64) proto.Message {
	s := mesgdef.NewSession(nil)
	s.StartTime = windowTestStart.Add(start)
	s.Timestamp = windowTestStart.Add(end)
	s.Sport = typedef.SportCycling
	s.TotalElapsedTime = uint32(elapsed.Milliseconds())
	s.TotalTimerTime = uint32(timer.Milliseconds())
	s.TotalDistance = uint32(distanceM * 100)
	return s.ToMesg(nil)
}

// A session closed after 30 minutes while the records run on for an hour with
// a 6-minute pause at 40 minutes. The records after the pause continue the
// cumulative distance and the session total includes them, so they belong to
// the recording and the window ends at the last record. When the distance
// before the pause already reaches the session total, the pause ends the
// recording as before.
func TestParseFIT_PauseWithContinuingDistanceExtendsWindow(t *testing.T) {
	const speed = 4.0
	beforePause := windowTestDistanceRecords(0, 40*time.Minute, 10*time.Second, 0, speed)
	distAtPause := 40 * 60 * speed
	afterPause := windowTestDistanceRecords(46*time.Minute, 60*time.Minute, 10*time.Second, distAtPause+2, speed)
	distAtEnd := distAtPause + 2 + 14*60*speed

	t.Run("total includes the records after the pause", func(t *testing.T) {
		raw := encodeWindowTestMessages(t, beforePause, afterPause,
			[]proto.Message{windowTestSessionWithDistance(0, 30*time.Minute, 30*time.Minute, 30*time.Minute, distAtEnd)})
		_, ended, elapsed, moving := parseWindowTestFIT(t, raw)
		if want := windowTestStart.Add(60 * time.Minute); !ended.Equal(want) {
			t.Errorf("EndedAt = %v, want %v", ended, want)
		}
		if elapsed != 3600 {
			t.Errorf("ElapsedTimeS = %d, want 3600", elapsed)
		}
		if moving > elapsed {
			t.Errorf("MovingTimeS %d exceeds ElapsedTimeS %d", moving, elapsed)
		}
	})
	t.Run("total reached before the pause", func(t *testing.T) {
		raw := encodeWindowTestMessages(t, beforePause, afterPause,
			[]proto.Message{windowTestSessionWithDistance(0, 30*time.Minute, 30*time.Minute, 30*time.Minute, distAtPause)})
		_, ended, elapsed, _ := parseWindowTestFIT(t, raw)
		if want := windowTestStart.Add(40 * time.Minute); !ended.Equal(want) {
			t.Errorf("EndedAt = %v, want %v", ended, want)
		}
		if elapsed != 2400 {
			t.Errorf("ElapsedTimeS = %d, want 2400", elapsed)
		}
	})
	t.Run("timer stop bounds the window", func(t *testing.T) {
		raw := encodeWindowTestMessages(t,
			[]proto.Message{windowTestTimerEvent(0, typedef.EventTypeStart)},
			beforePause, afterPause,
			[]proto.Message{
				windowTestTimerEvent(50*time.Minute, typedef.EventTypeStopAll),
				windowTestSessionWithDistance(0, 30*time.Minute, 30*time.Minute, 30*time.Minute, distAtEnd),
			})
		_, ended, elapsed, _ := parseWindowTestFIT(t, raw)
		if want := windowTestStart.Add(50 * time.Minute); !ended.Equal(want) {
			t.Errorf("EndedAt = %v, want %v", ended, want)
		}
		if elapsed != 3000 {
			t.Errorf("ElapsedTimeS = %d, want 3000", elapsed)
		}
	})
	t.Run("far-future record after the recording", func(t *testing.T) {
		farFuture := windowTestDistanceRecords(72*time.Hour, 72*time.Hour, time.Second, distAtEnd, 0)
		raw := encodeWindowTestMessages(t, beforePause, afterPause, farFuture,
			[]proto.Message{windowTestSessionWithDistance(0, 30*time.Minute, 30*time.Minute, 30*time.Minute, distAtEnd)})
		_, ended, _, _ := parseWindowTestFIT(t, raw)
		if want := windowTestStart.Add(60 * time.Minute); !ended.Equal(want) {
			t.Errorf("EndedAt = %v, want %v", ended, want)
		}
	})
}

// A distance counter reset after the pause does not end the recording in the
// FIT import: FixDistanceResets adds the distance reached before the reset as
// an offset while the streams are extracted, so the records after the pause
// continue the cumulative distance and the window spans them while the
// session total is not reached.
func TestParseFIT_CounterResetAfterPauseIsBridged(t *testing.T) {
	const speed = 4.0
	beforePause := windowTestDistanceRecords(0, 40*time.Minute, 10*time.Second, 0, speed)
	distAtPause := 40 * 60 * speed
	afterReset := windowTestDistanceRecords(46*time.Minute, 60*time.Minute, 10*time.Second, 2, speed)
	distAtEnd := distAtPause + 2 + 14*60*speed

	raw := encodeWindowTestMessages(t, beforePause, afterReset,
		[]proto.Message{windowTestSessionWithDistance(0, 30*time.Minute, 30*time.Minute, 30*time.Minute, distAtEnd)})
	_, ended, _, _ := parseWindowTestFIT(t, raw)
	if want := windowTestStart.Add(60 * time.Minute); !ended.Equal(want) {
		t.Errorf("EndedAt = %v, want %v", ended, want)
	}
}

// The merged multi-session path extends its window over a pause after the
// last session end in the same way, bounded by the summed session distance.
func TestParseMultiSessionFIT_SameSportPauseWithContinuingDistance(t *testing.T) {
	const speed = 4.0
	beforePause := windowTestDistanceRecords(0, 40*time.Minute, 10*time.Second, 0, speed)
	distAtPause := 40 * 60 * speed
	afterPause := windowTestDistanceRecords(46*time.Minute, 60*time.Minute, 10*time.Second, distAtPause+2, speed)
	distAtEnd := distAtPause + 2 + 14*60*speed

	raw := encodeWindowTestMessages(t, beforePause, afterPause, []proto.Message{
		windowTestSessionWithDistance(0, 20*time.Minute, 20*time.Minute, 20*time.Minute, distAtEnd/2),
		windowTestSessionWithDistance(20*time.Minute, 30*time.Minute, 10*time.Minute, 10*time.Minute, distAtEnd/2),
	})
	ad := parseMergedWindowTestFIT(t, raw)
	if want := windowTestStart.Add(60 * time.Minute); !ad.EndedAt.Equal(want) {
		t.Errorf("EndedAt = %v, want %v", ad.EndedAt, want)
	}
}

func TestParseMultiSessionFIT_LapsAndTimerAtSharedBoundary(t *testing.T) {
	messages := windowTestRecords(0, 4*time.Minute, 10*time.Second)
	for i, profile := range []typedef.SubSport{typedef.SubSportMountain, typedef.SubSportEBikeFitness} {
		from := time.Duration(i) * 2 * time.Minute
		to := from + 2*time.Minute
		leg := mesgdef.NewSession(nil)
		leg.StartTime, leg.Timestamp = windowTestStart.Add(from), windowTestStart.Add(to)
		leg.Sport, leg.SubSport = typedef.SportCycling, profile
		leg.TotalElapsedTime, leg.TotalTimerTime = 120000, 120000
		leg.FirstLapIndex, leg.NumLaps = uint16(i), 1
		lap := mesgdef.NewLap(nil)
		lap.StartTime, lap.Timestamp = leg.StartTime, leg.Timestamp
		lap.TotalDistance = uint32(10000 * (i + 1))
		if i == 0 {
			lap.MessageIndex = 0
		}
		messages = append(messages, windowTestTimerEvent(from, typedef.EventTypeStart),
			windowTestTimerEvent(to, typedef.EventTypeStopAll), lap.ToMesg(nil), leg.ToMesg(nil))
	}
	legs, err := ParseMultiSessionFIT(encodeWindowTestMessages(t, messages), "profiles.fit")
	if err != nil || len(legs) != 2 {
		t.Fatalf("got %d legs: %v", len(legs), err)
	}
	for i, leg := range legs {
		if len(leg.Laps) != 1 || leg.Laps[0].TotalDistanceM != float64((i+1)*100) {
			t.Fatalf("leg %d: incorrect laps", i)
		}
		if len(leg.Events) != 2 || leg.Events[0].EventType != int16(typedef.EventTypeStart) || leg.Events[1].EventType != int16(typedef.EventTypeStopAll) ||
			!leg.Events[0].Timestamp.Equal(leg.StartedAt) || !leg.Events[1].Timestamp.Equal(leg.EndedAt) {
			t.Fatalf("leg %d timer events = %+v", i, leg.Events)
		}
	}
}

func TestParseMultiSessionFIT_CyclingProfiles(t *testing.T) {
	first := mesgdef.NewSession(nil)
	first.Sport, first.SubSport = typedef.SportCycling, typedef.SubSportMountain
	first.StartTime, first.Timestamp = windowTestStart, windowTestStart.Add(2*time.Minute)
	first.TotalElapsedTime, first.TotalTimerTime = 120000, 110000
	first.TotalDistance, first.TotalAscent = 60000, 25
	for _, tc := range []struct {
		profile  typedef.SubSport
		subType  string
		electric bool
	}{
		{typedef.SubSportMountain, "mountain", false},
		{typedef.SubSportRoad, "road", false},
		{typedef.SubSportEBikeFitness, "", true},
		{typedef.SubSportEBikeMountain, "mountain", true},
	} {
		t.Run(tc.profile.String(), func(t *testing.T) {
			second := mesgdef.NewSession(nil)
			second.Sport, second.SubSport = typedef.SportCycling, tc.profile
			second.StartTime, second.Timestamp = windowTestStart.Add(3*time.Minute), windowTestStart.Add(6*time.Minute)
			second.TotalElapsedTime, second.TotalTimerTime = 180000, 170000
			second.TotalDistance, second.TotalAscent = 90000, 55
			raw := encodeWindowTestMessages(t,
				windowTestRecords(0, 2*time.Minute, 10*time.Second),
				[]proto.Message{first.ToMesg(nil)},
				windowTestRecords(3*time.Minute, 6*time.Minute, 10*time.Second),
				[]proto.Message{second.ToMesg(nil)},
			)
			got, err := ParseMultiSessionFIT(raw, "profiles.fit")
			if err != nil {
				t.Fatal(err)
			}
			if first.SubSport == tc.profile {
				if len(got) != 1 || got[0].DistanceM != 1500 || got[0].ElevationGainM != 80 || got[0].ElapsedTimeS != 360 || timerSeconds(got[0].TimerTimeS) != 280 || got[0].MovingTimeS != 280 {
					t.Fatal("identical cycling profiles must merge and sum both sessions")
				}
				return
			}
			if len(got) != 2 {
				t.Fatalf("got %d legs, want 2", len(got))
			}
			for i, want := range []*mesgdef.Session{first, second} {
				leg := got[i]
				wantSub, wantElectric := "mountain", false
				if i == 1 {
					wantSub, wantElectric = tc.subType, tc.electric
				}
				if leg.SportType != "cycling" || leg.SubType != wantSub || leg.IsElectric != wantElectric || leg.FitSubSportID != int16(want.SubSport) {
					t.Errorf("leg %d sport = %s/%s electric=%v FIT sub-sport=%d", i, leg.SportType, leg.SubType, leg.IsElectric, leg.FitSubSportID)
				}
				if leg.DistanceM != float64(want.TotalDistance)/100 || leg.ElevationGainM != float64(want.TotalAscent) ||
					leg.ElapsedTimeS != int(want.TotalElapsedTime)/1000 || timerSeconds(leg.TimerTimeS) != int(want.TotalTimerTime)/1000 || leg.MovingTimeS != int(want.TotalTimerTime)/1000 ||
					!leg.StartedAt.Equal(want.StartTime) || !leg.EndedAt.Equal(want.Timestamp) || len(leg.Streams) != leg.ElapsedTimeS/10+1 {
					t.Errorf("leg %d distance=%v ascent=%v elapsed=%d moving=%d window=%v..%v records=%d", i, leg.DistanceM, leg.ElevationGainM, leg.ElapsedTimeS, leg.MovingTimeS, leg.StartedAt, leg.EndedAt, len(leg.Streams))
				}
			}
		})
	}
}

func TestParseMultiSessionFIT_RejectMissingLegStart(t *testing.T) {
	run := windowTestSessionMesg(typedef.SportRunning, 0, time.Minute, time.Minute, time.Minute)
	bike := mesgdef.NewSession(nil)
	bike.Sport = typedef.SportCycling
	bike.Timestamp = windowTestStart.Add(2 * time.Minute)
	raw := encodeWindowTestMessages(t, windowTestRecords(0, 2*time.Minute, time.Second), []proto.Message{run, bike.ToMesg(nil)})
	if got, err := ParseMultiSessionFIT(raw, "broken.fit"); !errors.Is(err, ErrInvalidMultisport) || got != nil {
		t.Fatalf("malformed leg returned %d sessions and %v", len(got), err)
	}
}

func TestParseFIT_SessionTimerIndependentOfRecordGaps(t *testing.T) {
	const part = 7 * time.Minute
	for _, tc := range []struct {
		name             string
		gap              time.Duration
		stop             typedef.EventType
		timer, wantTimer time.Duration
	}{
		{"short stop", 2 * time.Minute, typedef.EventTypeStop, 2 * part, 2 * part},
		{"resume at same distance", 3 * time.Hour, typedef.EventTypeStopAll, 2 * part, 2 * part},
		{"overnight", 17 * time.Hour, typedef.EventTypeStopAll, 2 * part, 2 * part},
		{"sensor dropout", 23 * time.Minute, typedef.EventTypeInvalid, 2*part + 23*time.Minute, 2*part + 23*time.Minute},
		{"no timer", 3 * time.Hour, typedef.EventTypeInvalid, -1, 0},
		{"explicit zero", 3 * time.Hour, typedef.EventTypeInvalid, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resume := part + tc.gap
			end := resume + part
			var events []proto.Message
			if tc.stop != typedef.EventTypeInvalid {
				events = []proto.Message{windowTestTimerEvent(part, tc.stop), windowTestTimerEvent(resume, typedef.EventTypeStart)}
			}
			raw := encodeWindowTestMessages(t,
				windowTestDistanceRecords(0, part, 10*time.Second, 0, 3),
				events,
				windowTestDistanceRecords(resume, end, 10*time.Second, part.Seconds()*3, 3),
				[]proto.Message{windowTestSessionMesg(typedef.SportCycling, 0, end, end, tc.timer)},
				windowTestRecords(end+48*time.Hour, end+48*time.Hour+part, time.Minute),
			)
			data, err := ParseFIT(bytes.NewReader(raw), "resume.fit")
			if err != nil {
				t.Fatal(err)
			}
			if !data.EndedAt.Equal(windowTestStart.Add(end)) || data.ElapsedTimeS != int(end.Seconds()) ||
				(data.TimerTimeS != nil) != (tc.timer >= 0) || timerSeconds(data.TimerTimeS) != int(tc.wantTimer.Seconds()) || data.MovingTimeS != max(0, int(tc.timer.Seconds())) || len(data.Events) != len(events) {
				t.Fatalf("end=%v total=%d timer=%v moving=%d events=%d", data.EndedAt, data.ElapsedTimeS, data.TimerTimeS, data.MovingTimeS, len(data.Events))
			}
		})
	}
}

func TestParseFIT_StitchedSessionsAndTimerEvents(t *testing.T) {
	const firstEnd = 8 * time.Minute
	const secondStart = 11 * time.Hour
	const secondEnd = secondStart + 12*time.Minute
	for _, tc := range []struct {
		name                   string
		secondTimer, wantTimer time.Duration
	}{
		{"both sessions timed", 10 * time.Minute, 16 * time.Minute},
		{"second session missing timer", -1, 0},
		{"second session explicit zero", 0, 6 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := encodeWindowTestMessages(t,
				[]proto.Message{windowTestSessionMesg(typedef.SportMultisport, 0, secondEnd, secondEnd, 16*time.Minute)},
				windowTestRecords(0, firstEnd, time.Minute),
				[]proto.Message{
					windowTestTimerEvent(firstEnd, typedef.EventTypeStop),
					windowTestSessionMesg(typedef.SportRunning, 0, firstEnd, firstEnd, 6*time.Minute),
					windowTestTimerEvent(secondStart, typedef.EventTypeStart),
				},
				windowTestRecords(secondStart, secondEnd, time.Minute),
				[]proto.Message{windowTestSessionMesg(typedef.SportRunning, secondStart, secondEnd, secondEnd-secondStart, tc.secondTimer)},
			)
			single, err := ParseFIT(bytes.NewReader(raw), "joined.fit")
			if err != nil {
				t.Fatal(err)
			}
			for _, data := range []*model.ActivityData{single, parseMergedWindowTestFIT(t, raw)} {
				if data.ElapsedTimeS != int(secondEnd.Seconds()) || (data.TimerTimeS != nil) != (tc.secondTimer >= 0) || timerSeconds(data.TimerTimeS) != int(tc.wantTimer.Seconds()) || len(data.Events) != 2 {
					t.Fatalf("total=%d timer=%v events=%d", data.ElapsedTimeS, data.TimerTimeS, len(data.Events))
				}
			}
		})
	}
}

func TestParseFIT_SingleActivityFallbackDoesNotExtendAcrossDisciplines(t *testing.T) {
	raw := encodeWindowTestMessages(t, windowTestRecords(0, 12*time.Minute, time.Minute), []proto.Message{
		windowTestSessionMesg(typedef.SportRunning, 0, 4*time.Minute, 4*time.Minute, -1),
		windowTestSessionMesg(typedef.SportCycling, 4*time.Minute, 12*time.Minute, 8*time.Minute, 8*time.Minute),
	})
	data, err := ParseFIT(bytes.NewReader(raw), "mixed.fit")
	if err != nil {
		t.Fatal(err)
	}
	if data.ElapsedTimeS != 240 || data.TimerTimeS != nil {
		t.Fatalf("first discipline total=%d timer=%v", data.ElapsedTimeS, data.TimerTimeS)
	}
}

func TestParseMultiSessionFIT_EarlyLegSummary(t *testing.T) {
	const split = 14 * time.Minute
	const end = 32 * time.Minute
	raw := encodeWindowTestMessages(t, windowTestRecords(0, end, time.Minute), []proto.Message{
		windowTestSessionMesg(typedef.SportRunning, 0, 7*time.Minute, 7*time.Minute, -1),
		windowTestSessionMesg(typedef.SportCycling, split, split+4*time.Minute, 4*time.Minute, -1),
	})
	legs, err := ParseMultiSessionFIT(raw, "disciplines.fit")
	if err != nil || len(legs) != 2 {
		t.Fatalf("legs=%d err=%v", len(legs), err)
	}
	for i, duration := range []time.Duration{split, end - split} {
		if legs[i].ElapsedTimeS != int(duration.Seconds()) || legs[i].TimerTimeS != nil {
			t.Errorf("leg %d elapsed=%d timer=%v want %v", i, legs[i].ElapsedTimeS, legs[i].TimerTimeS, duration)
		}
	}
}

func TestParseMultiSessionFIT_EarlyLegRespectsTimerAndDetachedRecords(t *testing.T) {
	const split = 20 * time.Minute
	const stop = 13 * time.Minute
	const end = split + 9*time.Minute
	raw := encodeWindowTestMessages(t, windowTestRecords(0, end, time.Minute),
		windowTestRecords(4*time.Hour, 5*time.Hour, time.Minute),
		[]proto.Message{
			windowTestSessionMesg(typedef.SportRunning, 0, 5*time.Minute, 5*time.Minute, -1),
			windowTestTimerEvent(6*time.Minute, typedef.EventTypeStopAll),
			windowTestTimerEvent(9*time.Minute, typedef.EventTypeStart),
			windowTestTimerEvent(stop, typedef.EventTypeStopAll),
			windowTestTimerEvent(split, typedef.EventTypeStart),
			windowTestSessionMesg(typedef.SportCycling, split, split+4*time.Minute, 4*time.Minute, 8*time.Minute),
		})
	legs, err := ParseMultiSessionFIT(raw, "bounds.fit")
	if err != nil || len(legs) != 2 {
		t.Fatalf("legs=%d err=%v", len(legs), err)
	}
	first, second := legs[0], legs[1]
	if first.TimerTimeS != nil || first.ElapsedTimeS != int(stop.Seconds()) || len(first.Streams) != 14 || len(first.Events) != 3 || !first.Events[2].Timestamp.Equal(first.EndedAt) {
		t.Errorf("first elapsed=%d timer=%v points=%d events=%d", first.ElapsedTimeS, first.TimerTimeS, len(first.Streams), len(first.Events))
	}
	if second.TimerTimeS != nil || second.ElapsedTimeS != 540 || len(second.Streams) != 10 || len(second.Events) != 1 || !second.Events[0].Timestamp.Equal(second.StartedAt) {
		t.Errorf("second elapsed=%d timer=%v points=%d events=%d", second.ElapsedTimeS, second.TimerTimeS, len(second.Streams), len(second.Events))
	}
}

func TestEarlySummaryRequiresCorroboratedRestartAfterLongGap(t *testing.T) {
	const part, resume = 9 * time.Minute, 13 * time.Hour
	const end = resume + part
	const speed = 3.0
	first := windowTestDistanceRecords(0, part, time.Minute, 0, speed)
	for _, tc := range []struct {
		name    string
		restart bool
		last    time.Duration
		dist    float64
		want    time.Duration
	}{
		{"restart", true, end, part.Seconds() * speed, end},
		{"detached sample", true, resume, part.Seconds() * speed, part},
		{"distance jump", true, end, 9000, part},
		{"unexplained", false, end, part.Seconds() * speed, part},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var events []proto.Message
			if tc.restart {
				events = []proto.Message{windowTestTimerEvent(part, typedef.EventTypeStopAll), windowTestTimerEvent(resume, typedef.EventTypeStart)}
			}
			summary := windowTestSessionWithDistance(0, part, part, part, part.Seconds()*speed*2)
			raw := encodeWindowTestMessages(t, first, events, windowTestDistanceRecords(resume, tc.last, time.Minute, tc.dist, speed), []proto.Message{summary})
			parsed := parseMergedWindowTestFIT(t, raw)
			if tc.want == end && (parsed.TimerTimeS != nil || parsed.MovingTimeS != 1080) {
				t.Fatalf("partial summary timer=%v moving=%d", parsed.TimerTimeS, parsed.MovingTimeS)
			}
			endAt, elapsed := parsed.EndedAt, parsed.ElapsedTimeS
			if elapsed != int(tc.want.Seconds()) || !endAt.Equal(windowTestStart.Add(tc.want)) {
				t.Fatalf("elapsed=%d end=%v", elapsed, endAt)
			}
		})
	}
}

func TestMissingTimerStaysUnknownDuringContinuousSampling(t *testing.T) {
	const part, resume = 6 * time.Minute, 11 * time.Hour
	const end = resume + part
	for _, tc := range []struct {
		name   string
		timer  time.Duration
		paired bool
		want   int
		known  bool
	}{
		{"paired events", -1, true, 0, false},
		{"incomplete timeline", -1, false, 0, false},
		{"zero overrides events", 0, true, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := []proto.Message{windowTestTimerEvent(part, typedef.EventTypeStop)}
			if tc.paired {
				events = append(events, windowTestTimerEvent(resume, typedef.EventTypeStart))
			}
			data := parseMergedWindowTestFIT(t, encodeWindowTestMessages(t, windowTestRecords(0, end, time.Minute), events, []proto.Message{windowTestSessionMesg(typedef.SportCycling, 0, end, end, tc.timer)}))
			if timerSeconds(data.TimerTimeS) != tc.want || (data.TimerTimeS != nil) != tc.known || data.ElapsedTimeS != int(end.Seconds()) {
				t.Fatalf("timer=%v known=%v elapsed=%d", data.TimerTimeS, (data.TimerTimeS != nil), data.ElapsedTimeS)
			}
		})
	}
}

func TestOverlappingSessionWindows(t *testing.T) {
	const firstEnd, secondStart, end = 42 * time.Minute, 28 * time.Minute, 70 * time.Minute
	first := windowTestSessionMesg(typedef.SportCycling, 0, firstEnd, firstEnd, firstEnd)
	for _, sport := range []typedef.Sport{typedef.SportCycling, typedef.SportRunning} {
		second := windowTestSessionMesg(sport, secondStart, end, end-secondStart, end-secondStart)
		raw := encodeWindowTestMessages(t, windowTestRecords(0, end, time.Minute), []proto.Message{first, second})
		data, err := ParseMultiSessionFIT(raw, "overlap.fit")
		if err != nil {
			t.Fatal(err)
		}
		want := []time.Duration{end}
		if sport == typedef.SportRunning {
			want = []time.Duration{secondStart, end - secondStart}
		}
		if len(data) != len(want) {
			t.Fatalf("got %d legs", len(data))
		}
		for i, span := range want {
			d := data[i]
			if d.ElapsedTimeS != int(span.Seconds()) || timerSeconds(d.TimerTimeS) != d.ElapsedTimeS || d.MovingTimeS != d.ElapsedTimeS || d.EndedAt.Sub(d.StartedAt) != span || !d.EndedAt.Equal(d.Streams[len(d.Streams)-1].Time) {
				t.Fatalf("leg=%d elapsed=%d timer=%v moving=%d end=%v", i, d.ElapsedTimeS, d.TimerTimeS, d.MovingTimeS, d.EndedAt)
			}
		}
	}
}

func TestOverlappingSessionsUnionActiveRanges(t *testing.T) {
	const end = 5 * time.Hour
	for _, start := range []time.Duration{0, 2 * time.Hour} {
		raw := encodeWindowTestMessages(t, []proto.Message{
			windowTestSessionMesg(typedef.SportRunning, 0, end, end, 2*time.Hour),
			windowTestTimerEvent(time.Hour, typedef.EventTypeStopAll),
			windowTestTimerEvent(4*time.Hour, typedef.EventTypeStart),
			windowTestSessionMesg(typedef.SportRunning, start, start+time.Hour, time.Hour, time.Hour),
		})
		d := parseMergedWindowTestFIT(t, raw)
		want := 7200
		if start != 0 {
			want += 3600
		}
		if start != 0 {
			cut := (activitytime.Window{Start: d.StartedAt, End: d.EndedAt, Timer: d.TimerTimeS}).Clip(d.StartedAt, d.StartedAt.Add(3*time.Hour), d.Events)
			if cut.Timer == nil || *cut.Timer != 7200 {
				t.Fatalf("cut across overlap: %+v", cut)
			}
		}
		if timerSeconds(d.TimerTimeS) != want || d.MovingTimeS != want {
			t.Fatalf("start=%v timer=%v moving=%d", start, d.TimerTimeS, d.MovingTimeS)
		}
	}
}

func TestSimultaneousStartAfterStopAllExtendsSession(t *testing.T) {
	const split, end = 4 * time.Minute, 8 * time.Minute
	raw := encodeWindowTestMessages(t, windowTestRecords(0, end, time.Minute), []proto.Message{
		windowTestTimerEvent(split, typedef.EventTypeStart), windowTestTimerEvent(split, typedef.EventTypeStopAll),
		windowTestSessionMesg(typedef.SportRunning, 0, split, split, end/2),
	})
	_, _, elapsed, _ := parseWindowTestFIT(t, raw)
	if elapsed != int(end.Seconds()) {
		t.Fatalf("shared boundary cut the session at %d", elapsed)
	}
}

func TestClippedPartialTimerRequiresTransitions(t *testing.T) {
	const split, end = 12 * time.Minute, 24 * time.Minute
	for _, known := range []bool{false, true} {
		messages := []proto.Message{
			windowTestSessionMesg(typedef.SportCycling, 0, end, end, 20*time.Minute),
			windowTestSessionMesg(typedef.SportRunning, split, end, end-split, end-split),
		}
		if known {
			messages = append(messages, windowTestTimerEvent(3*time.Minute, typedef.EventTypeStopAll), windowTestTimerEvent(7*time.Minute, typedef.EventTypeStart))
		}
		raw := encodeWindowTestMessages(t, windowTestRecords(0, end, time.Minute), messages)
		legs, err := ParseMultiSessionFIT(raw, "partial.fit")
		if err != nil || len(legs) != 2 {
			t.Fatalf("legs=%d err=%v", len(legs), err)
		}
		first := legs[0]
		if (first.TimerTimeS != nil) != known || first.ElapsedTimeS != 720 || (known && timerSeconds(first.TimerTimeS) != 480) {
			t.Fatalf("known=%v timer=%v elapsed=%d", (first.TimerTimeS != nil), first.TimerTimeS, first.ElapsedTimeS)
		}
	}
}

func timerSeconds(timer *int) int {
	if timer == nil {
		return 0
	}
	return *timer
}

// The final stop bounds a recording whose summary reports too little or no
// elapsed time. A stop repeated while saving does not extend it.
func TestParseFIT_FinalStopBoundsWindow(t *testing.T) {
	events := []proto.Message{
		windowTestTimerEvent(0, typedef.EventTypeStart), windowTestTimerEvent(10*time.Minute, typedef.EventTypeStopAll),
		windowTestTimerEvent(17*time.Minute, typedef.EventTypeStart), windowTestTimerEvent(35*time.Minute, typedef.EventTypeStopAll),
		windowTestTimerEvent(50*time.Minute, typedef.EventTypeStopAll),
	}
	for name, elapsed := range map[string]time.Duration{"too short": 28 * time.Minute, "missing": -1} {
		t.Run(name, func(t *testing.T) {
			session := windowTestSessionMesg(typedef.SportCycling, 0, 50*time.Minute, elapsed, 28*time.Minute)
			data, err := ParseFIT(bytes.NewReader(encodeWindowTestMessages(t, events, []proto.Message{session})), "stop.fit")
			if err != nil {
				t.Fatal(err)
			}
			if data.ElapsedTimeS != 2100 || data.TimerTimeS == nil || *data.TimerTimeS != 1680 {
				t.Errorf("elapsed=%d timer=%v, want 2100 and 1680", data.ElapsedTimeS, data.TimerTimeS)
			}
		})
	}
}

func TestParseMultiSessionFIT_PreservesRecoveredFirstStart(t *testing.T) {
	first := mesgdef.NewSession(nil)
	first.Sport = typedef.SportCycling
	first.Timestamp = windowTestStart.Add(time.Hour)
	first.TotalElapsedTime = uint32(time.Hour.Milliseconds())
	first.TotalTimerTime = uint32(time.Hour.Milliseconds())
	// The raw start is absent; the first record supplies the outer start.
	raw := encodeWindowTestMessages(t,
		windowTestRecords(0, time.Hour, 10*time.Minute),
		windowTestRecords(2*time.Hour, 3*time.Hour, 10*time.Minute),
		[]proto.Message{first.ToMesg(nil), windowTestSessionMesg(typedef.SportCycling, 2*time.Hour, 3*time.Hour, time.Hour, time.Hour)},
	)
	for name, parse := range map[string]func([]byte, string) ([]*model.ActivityData, error){
		"import":    ParseMultiSessionFIT,
		"reprocess": ParseMultiSessionFITForReprocess,
	} {
		t.Run(name, func(t *testing.T) {
			activities, err := parse(raw, "missing-start.fit")
			if err != nil || len(activities) != 1 {
				t.Fatalf("activities=%d err=%v", len(activities), err)
			}
			data := activities[0]
			if !data.StartedAt.Equal(windowTestStart) || !data.EndedAt.Equal(windowTestStart.Add(3*time.Hour)) || data.ElapsedTimeS != 10800 {
				t.Fatalf("start=%v end=%v elapsed=%d, want all three hours", data.StartedAt, data.EndedAt, data.ElapsedTimeS)
			}
			if data.TimerTimeS != nil {
				t.Fatalf("raw session start is unknown, timer must remain unknown: %d", *data.TimerTimeS)
			}
			if len(data.Streams) != 14 {
				t.Fatalf("streams=%d, want all 14 records", len(data.Streams))
			}
			for _, point := range data.Streams {
				if point.Time.Before(data.StartedAt) || point.Time.After(data.EndedAt) {
					t.Fatalf("record %v outside recovered window", point.Time)
				}
			}
		})
	}
}

func TestParseMultiSessionFIT_SumsTimerBeforeRounding(t *testing.T) {
	const timer = 600 * time.Millisecond
	raw := encodeWindowTestMessages(t, []proto.Message{
		windowTestSessionMesg(typedef.SportCycling, 0, time.Second, timer, timer),
		windowTestSessionMesg(typedef.SportCycling, 3*time.Second, 4*time.Second, timer, timer),
	})
	data := parseMergedWindowTestFIT(t, raw)
	if data.TimerTimeS == nil || *data.TimerTimeS != 1 {
		t.Fatalf("timer=%v, want rounded sum of 1.2 seconds", data.TimerTimeS)
	}
}

func TestParseMultiSessionFIT_KeepsOneSecondGap(t *testing.T) {
	const firstEnd, secondStart, end = time.Minute, time.Minute + time.Second, 2*time.Minute + time.Second
	data := parseMergedWindowTestFIT(t, encodeWindowTestMessages(t, []proto.Message{
		windowTestSessionMesg(typedef.SportCycling, 0, firstEnd, time.Minute, time.Minute),
		windowTestSessionMesg(typedef.SportCycling, secondStart, end, time.Minute, time.Minute),
	}))
	w := activitytime.Window{Start: data.StartedAt, End: data.EndedAt, Timer: data.TimerTimeS}
	if w.Elapsed() != 121 || w.Timer == nil || *w.Timer != 120 {
		t.Fatalf("elapsed=%d timer=%v, want 121 and 120", w.Elapsed(), w.Timer)
	}
	gap := w.Clip(windowTestStart.Add(firstEnd), windowTestStart.Add(secondStart), data.Events)
	if gap.Timer == nil || *gap.Timer != 0 {
		t.Fatalf("timer inside gap=%v, want 0", gap.Timer)
	}
}

func TestParseMultiSessionFIT_UnionsOneSecondOverlap(t *testing.T) {
	data := parseMergedWindowTestFIT(t, encodeWindowTestMessages(t, []proto.Message{
		windowTestSessionMesg(typedef.SportCycling, 0, time.Minute, time.Minute, time.Minute),
		windowTestSessionMesg(typedef.SportCycling, 59*time.Second, 119*time.Second, time.Minute, time.Minute),
		windowTestSessionMesg(typedef.SportCycling, 200*time.Second, 260*time.Second, time.Minute, time.Minute),
	}))
	if data.ElapsedTimeS != 260 || data.TimerTimeS == nil || *data.TimerTimeS != 179 {
		t.Fatalf("elapsed=%d timer=%v, want 260 and 179", data.ElapsedTimeS, data.TimerTimeS)
	}
}
