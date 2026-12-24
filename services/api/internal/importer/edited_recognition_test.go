package importer

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// checkRecognised looks for the activity a file without a known hash or ID belongs to.
func (e *ivEnv) checkRecognised(name string, data *model.ActivityData, want string) {
	e.t.Helper()
	match, err := CheckTier1(e.ctx, e.db, e.user, nil, data, 0, 0, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	got := ""
	if match != nil {
		got = match.ExistingActivityID
	}
	if got != want {
		e.t.Errorf("%s belongs to %q, want %q", name, got, want)
	}
}

// The time range of the points is stored since a later version only, so
// activities without it must be found from the points.
func (e *ivEnv) forgetTimeRange(id string) {
	e.exec(`UPDATE activities SET stream_time_rev = NULL, stream_time_min = NULL, stream_time_max = NULL WHERE id = $1`, id)
}

func TestTrimmedActivityIsRecognised(t *testing.T) {
	for _, rangeStored := range []bool{true, false} {
		t.Run(fmt.Sprintf("time range stored=%v", rangeStored), func(t *testing.T) {
			e := newIVEnv(t)
			id := e.editedActivity() // Shown from 10 minutes after the start.
			if !rangeStored {
				e.forgetTimeRange(id)
			}
			before := e.editedState(id)

			later := e.wholeRecording("later")
			for i := range later.Streams {
				later.Streams[i].Time = later.Streams[i].Time.Add(editedFrom.Sub(ivStart))
			}
			later.StartedAt, later.EndedAt = editedFrom, editedFrom.Add(ivDurationS*time.Second)
			e.checkRecognised("a later hike on the same route", later, "")

			for i := range later.Streams {
				later.Streams[i].Time = later.Streams[i].Time.Add(-15 * time.Minute)
			}
			later.StartedAt, later.EndedAt = later.StartedAt.Add(-15*time.Minute), later.EndedAt.Add(-15*time.Minute)
			e.checkRecognised("an earlier hike on the same route", later, "")

			export := e.wholeRecording("export")
			export.FileFormat = "gpx"
			export.StartedAt = ivStart.Add(-3 * time.Minute) // Started before the first position.
			if again, status := e.importNew(export, StrategySkip); again != id || status == "created" {
				t.Errorf("export = %s %s, want the trimmed activity %s", again, status, id)
			}
			if after := e.editedState(id); after != before {
				t.Errorf("the import changed the part:\n%s\n\nwant\n%s", after, before)
			}

			// The stored recording has points before its first position, which
			// the export leaves out although it names the same start.
			e.exec(`UPDATE activity_streams SET lat = NULL, lng = NULL WHERE activity_id = $1 AND time < $2`, id, ivStart.Add(3*time.Minute))
			positions := e.wholeRecording("export of the positions")
			positions.Streams = slices.DeleteFunc(positions.Streams, func(p model.StreamPoint) bool { return p.Time.Before(ivStart.Add(3 * time.Minute)) })
			e.checkRecognised("an export without the points before the first position", positions, id)
		})
	}
}

func TestTrimmedMultisportLegIsRecognised(t *testing.T) {
	for _, rangeStored := range []bool{true, false} {
		t.Run(fmt.Sprintf("time range stored=%v", rangeStored), func(t *testing.T) {
			e := newIVEnv(t)
			e.setSwitch(false)
			end := ivStart.Add(ivDurationS * time.Second)
			indoor := &model.ActivityData{FileFormat: "fit", SportType: "strength_training", StartedAt: end, EndedAt: end.Add(time.Hour), ElapsedTimeS: 3600}
			for at := end.Add(5 * time.Second); !at.After(indoor.EndedAt); at = at.Add(5 * time.Second) {
				indoor.Streams = append(indoor.Streams, model.StreamPoint{Time: at, HeartRate: new(int16(110))})
			}
			res, err := e.svc.ProcessMultisport(e.ctx, e.user, []*model.ActivityData{e.wholeRecording(""), indoor}, nil,
				"recording", "", "fit", "legs.fit", ImportMetadata{ConflictStrategy: StrategySkip})
			if err != nil || len(res.Children) != 2 {
				t.Fatalf("import: %+v, %v", res, err)
			}
			leg := res.Children[0].ActivityID
			e.trim(leg)
			if !rangeStored {
				e.forgetTimeRange(leg)
			}

			export := e.wholeRecording("export")
			e.checkRecognised("the export of the leg", export, leg)
			if same, err := MatchesActivityRecording(e.ctx, e.db, e.user, leg, []byte("export"), export); err != nil || !same {
				t.Errorf("the export is the recording of the leg = %v, %v", same, err)
			}

			// The second leg has no GPS, so the route is the same.
			all := e.wholeRecording("export of all legs")
			all.Streams = append(all.Streams, indoor.Streams...)
			all.EndedAt = indoor.EndedAt
			all.ElapsedTimeS += indoor.ElapsedTimeS
			e.checkRecognised("the export of all legs", all, "")
			if same, err := MatchesActivityRecording(e.ctx, e.db, e.user, leg, []byte("all"), all); err != nil || same {
				t.Errorf("the export of all legs is the recording of the leg = %v, %v", same, err)
			}
		})
	}
}
