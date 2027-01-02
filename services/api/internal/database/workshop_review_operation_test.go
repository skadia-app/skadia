package database

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopDecisionMounts(t *testing.T) {
	today := time.Date(2026, 1, 1, 0, 30, 0, 0, time.UTC)
	part := workshopPart("wheel")
	for _, tc := range []struct {
		name                            string
		age                             time.Duration
		assembly, used, removed, direct bool
	}{
		{"new assembly", 48 * time.Hour, true, false, false, true},
		{"used tyre", 0, true, true, false, false},
		{"used wheel", 0, false, true, false, true},
		{"used wheel earlier local day", 2 * time.Hour, false, true, false, false},
		{"used wheel same local day", time.Hour, false, true, false, true},
		{"replacement", 0, false, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := workshopSnapshot{zone: "Europe/Paris"}
			at := today.Add(-tc.age)
			preview := WorkshopPreview{Operations: []workshop.Operation{{Kind: "move", At: at, Target: part, Version: 1, Data: json.RawMessage(`{"moves":[{"partId":"wheel","gearId":"bike"}]}`)}}}
			after := &preview.MountImpact.After
			after.Direct = []workshop.DirectSpan{{PartID: part.ID, GearID: "bike", Start: at}}
			after.Effective = []WorkshopMountUse{{PartID: part.ID, GearID: "bike", Start: at}}
			member := part.ID
			if tc.assembly {
				member = "tyre"
				after.Effective = append(after.Effective, WorkshopMountUse{PartID: member, GearID: "bike", Start: at})
			}
			if tc.used {
				s.projection.Timeline.Effective = []workshop.Span{{PartID: member, GearID: "old", Start: at.Add(-2 * time.Hour), End: at.Add(-time.Hour)}}
			}
			if tc.removed {
				preview.MountImpact.Before.Direct = []workshop.DirectSpan{{PartID: "other", GearID: "bike", Start: at.Add(-time.Hour)}}
			}
			d, err := s.workshopDecision(preview, workshop.Projection{}, today)
			if err != nil || d.Direct != tc.direct {
				t.Fatalf("direct=%v, error %v", d.Direct, err)
			}
		})
	}
}

func TestWorkshopDecisionLaterMove(t *testing.T) {
	at := time.Now()
	later := at.Add(time.Second)
	target := workshopPart("chain")
	var p workshop.Projection
	p.Timeline.Direct = []workshop.DirectSpan{{PartID: target.ID, GearID: "bike", Start: at, End: later}, {PartID: target.ID, GearID: "other", Start: later}}
	if !statusOvertaken(p, target, at) || statusOvertaken(p, target, later) {
		t.Fatal("transfer")
	}
	p.Timeline.Direct = p.Timeline.Direct[1:]
	if !statusOvertaken(p, target, at) {
		t.Fatal("new mount after submission")
	}
	p.Timeline.Direct = nil
	p.Timeline.Effective = []workshop.Span{{PartID: target.ID, Start: later}}
	if !statusOvertaken(p, target, at) {
		t.Fatal("parent mounted")
	}
	gear := workshopGear("bike")
	p.Statuses = []workshop.StatusChange{{Target: gear, At: later}}
	if !statusOvertaken(p, gear, at) || statusOvertaken(p, workshopGear("other"), at) {
		t.Fatal("gear status")
	}
}

func TestWorkshopDecisionUsageCertainty(t *testing.T) {
	for _, tc := range []struct {
		certainty         workshop.Certainty
		minimum, estimate bool
	}{
		{workshop.CertaintyExact, false, false}, {workshop.CertaintyMinimum, true, false}, {workshop.CertaintyEstimate, false, true},
	} {
		var s workshopSnapshot
		var impact WorkshopMountImpact
		m := WorkshopMountUse{PartID: "chain", GearID: "bike", Start: workshopViewDay(1, 1)}
		impact.Before.Effective = []WorkshopMountUse{m}
		m.End = workshopViewDay(2, 1)
		m.Totals = WorkshopTotals{workshop.DistanceM: {MetricCertainty: workshop.MetricCertainty{Certainty: tc.certainty}}}
		if tc.estimate {
			m.Totals[workshop.Uses] = workshop.Counter{Certainty: workshop.CertaintyMinimum}
		}
		impact.After.Effective = []WorkshopMountUse{m}
		got, err := s.reviewRemovals(impact, workshop.Projection{}, m.End)
		if err != nil || len(got) != 1 || got[0].AtLeast != tc.minimum || got[0].Estimated != tc.estimate {
			t.Errorf("%s: %+v %v", tc.certainty, got, err)
		}
	}
}
