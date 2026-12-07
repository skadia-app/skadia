package editor

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestDraftTrim(t *testing.T) {
	base := time.Date(2021, 6, 13, 7, 0, 0, 0, time.UTC)
	// Points every 10 s with a sub-millisecond fraction the editor's
	// millisecond timestamps cut off.
	var points []model.StreamPoint
	for i := range 10 {
		points = append(points, model.StreamPoint{Time: base.Add(time.Duration(i)*10*time.Second + 500*time.Millisecond + 250*time.Microsecond)})
	}
	str := func(s string) *string { return &s }
	at := func(i int) time.Time { return points[i].Time }

	tests := []struct {
		name       string
		edits      []Edit
		ok         bool
		start, end *time.Time
	}{
		{name: "no trim", edits: []Edit{{Type: EditTypeHRSpikeSmooth, Timestamps: []string{"2021-06-13T07:00:10Z"}}}},
		{name: "open bounds are skipped", edits: []Edit{{Type: "trim_start"}, {Type: "trim_end"}}},
		{
			name:  "millisecond bounds snap to the picked points",
			edits: []Edit{{Type: "trim_start", Timestamp: str("2021-06-13T07:00:20.500Z")}, {Type: "trim_end", Timestamp: str("2021-06-13T07:01:10.500Z")}},
			ok:    true, start: new(at(2)), end: new(at(7)),
		},
		{
			name:  "later entry wins",
			edits: []Edit{{Type: "trim_end", Timestamp: str("2021-06-13T07:01:10.500Z")}, {Type: "trim_end", Timestamp: str("2021-06-13T07:00:50.500Z")}},
			ok:    true, end: new(at(5)),
		},
		{
			name: "crop narrows a trim",
			edits: []Edit{
				{Type: "trim_start", Timestamp: str("2021-06-13T07:00:20.500Z")},
				{Type: "crop", FromUTC: str("2021-06-13T07:00:10Z"), ToUTC: str("2021-06-13T07:01:00.500Z")},
			},
			ok: true, start: new(at(2)), end: new(at(6)),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start, end, ok, err := DraftTrim(tt.edits, points)
			if err != nil {
				t.Fatalf("DraftTrim: %v", err)
			}
			if ok != tt.ok || !sameBound(start, tt.start) || !sameBound(end, tt.end) {
				t.Errorf("DraftTrim = (%v, %v, %v), want (%v, %v, %v)", start, end, ok, tt.start, tt.end, tt.ok)
			}
		})
	}

	if _, _, _, err := DraftTrim([]Edit{{Type: "trim_start", Timestamp: str("soon")}}, points); err == nil {
		t.Error("invalid timestamp accepted")
	}
}
