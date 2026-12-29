package database

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestParseSegmentVersionUpdateValues(t *testing.T) {
	tests := []struct {
		name      string
		update    model.SegmentVersionUpdate
		wantStart time.Time
		wantNote  *string
	}{
		{
			name: "local day and trimmed note",
			update: model.SegmentVersionUpdate{
				ValidFromDay: model.OptionalValue("2026-07-12"),
				TimeZone:     model.OptionalValue("Europe/Berlin"),
				Note:         model.OptionalValue("  Updated course  "),
			},
			wantStart: time.Date(2026, 7, 11, 22, 0, 0, 0, time.UTC),
			wantNote:  new("Updated course"),
		},
		{
			name: "day only",
			update: model.SegmentVersionUpdate{
				ValidFromDay: model.OptionalValue("2026-07-12"),
				TimeZone:     model.OptionalValue("UTC"),
			},
			wantStart: time.Date(2026, 7, 12, 0, 0, 0, 0, time.UTC),
		},
		{
			name:     "note only",
			update:   model.SegmentVersionUpdate{Note: model.OptionalValue("Revised note")},
			wantNote: new("Revised note"),
		},
		{
			name:   "clear note with null",
			update: model.SegmentVersionUpdate{Note: model.OptionalNull[string]()},
		},
		{
			name:   "clear note with whitespace",
			update: model.SegmentVersionUpdate{Note: model.OptionalValue(" \t ")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseSegmentVersionUpdate(&tt.update)
			if err != nil {
				t.Fatal(err)
			}
			if got.hasStart != !tt.wantStart.IsZero() || !got.startAt.Equal(tt.wantStart) {
				t.Errorf("start = (%v, %v), want %v", got.hasStart, got.startAt, tt.wantStart)
			}
			if got.noteSet != tt.update.Note.Set {
				t.Errorf("noteSet = %v, want %v", got.noteSet, tt.update.Note.Set)
			}
			if tt.wantNote == nil {
				if got.noteValue != nil {
					t.Errorf("note = %q, want nil", *got.noteValue)
				}
			} else if got.noteValue == nil || *got.noteValue != *tt.wantNote {
				t.Errorf("note = %v, want %q", got.noteValue, *tt.wantNote)
			}
		})
	}
}

func TestValidateSegmentVersionStartMoveWithinTimeline(t *testing.T) {
	first := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	oldStart := first.AddDate(0, 0, 10)
	end := first.AddDate(0, 0, 20)
	now := first.AddDate(0, 0, 30)
	target := segmentTimelineVersion{ValidFromAt: &oldStart, ValidUntilAt: &end}
	for _, previous := range []*segmentTimelineVersion{nil, {}, {ValidFromAt: &first}} {
		for _, newStart := range []time.Time{first.AddDate(0, 0, 5), oldStart, first.AddDate(0, 0, 15)} {
			if err := validateSegmentVersionStartMove(target, previous, newStart, now); err != nil {
				t.Errorf("valid start %v: %v", newStart, err)
			}
		}
	}
	if err := validateSegmentVersionStartMove(segmentTimelineVersion{ValidFromAt: &oldStart}, nil, now, now); err != nil {
		t.Errorf("open-ended version may start now: %v", err)
	}
}

func TestAffectedVersionStartChangeInterval(t *testing.T) {
	oldStart := time.Date(2026, 7, 12, 0, 0, 0, 0, time.UTC)
	earlier := oldStart.AddDate(0, 0, -2)
	later := oldStart.AddDate(0, 0, 2)
	previousEnd := oldStart.AddDate(0, 0, -4)
	interiorEnd := oldStart.AddDate(0, 0, -1)
	tests := []struct {
		name                string
		newStart            time.Time
		previous            *segmentTimelineVersion
		wantFrom, wantUntil time.Time
	}{
		{"earlier", earlier, nil, earlier, oldStart},
		{"later", later, nil, oldStart, later},
		{"unchanged", oldStart, nil, oldStart, oldStart},
		{"previous without end", later, &segmentTimelineVersion{}, oldStart, later},
		{"include previous gap", earlier, &segmentTimelineVersion{ValidUntilAt: &previousEnd}, previousEnd, oldStart},
		{"previous end at upper boundary", earlier, &segmentTimelineVersion{ValidUntilAt: &oldStart}, earlier, oldStart},
		{"previous end inside interval", earlier, &segmentTimelineVersion{ValidUntilAt: &interiorEnd}, earlier, oldStart},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			from, until := affectedVersionStartChangeInterval(oldStart, tt.newStart, tt.previous)
			if !from.Equal(tt.wantFrom) || !until.Equal(tt.wantUntil) {
				t.Errorf("interval = [%v, %v], want [%v, %v]", from, until, tt.wantFrom, tt.wantUntil)
			}
		})
	}
}

func TestFindSegmentVersionInTimeline(t *testing.T) {
	timeline := []segmentTimelineVersion{{ID: "version-one"}, {ID: "version-two"}, {ID: "version-three"}}
	for i := range timeline {
		t.Run(timeline[i].ID, func(t *testing.T) {
			target, previous, found := findSegmentVersionInTimeline(timeline, timeline[i].ID)
			if !found || target.ID != timeline[i].ID {
				t.Fatalf("target = %q, found = %v", target.ID, found)
			}
			if i == 0 {
				if previous != nil {
					t.Fatal("first version has a previous version")
				}
			} else if previous != &timeline[i-1] {
				t.Fatal("previous version does not reference the preceding timeline entry")
			}
		})
	}
}
