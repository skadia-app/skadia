package database

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// The first chain was on the bike from day 10 to 20. A mounting inside that
// time is refused because it changes nothing; one that ends at the recorded
// mounting names it with its period and place.
func TestWorkshopBackdatedMountingNamesRecordedOne(t *testing.T) {
	x := newWorkshopSwapTest(t)
	mount := func(day int) WorkshopPreview {
		return x.preview(WorkshopRequest{RequestID: uuid.NewString(), Revision: x.revision(), Changes: []WorkshopChange{
			{Kind: "move", At: x.day(day), Target: workshopPartRef(x.first), Data: json.RawMessage(`{"moves":[{"partId":"` + x.first + `","gearId":"` + x.bike + `","slot":"chain"}]}`)}}})
	}
	find := func(p WorkshopPreview, code string) *WorkshopIssue {
		for i := range p.Issues {
			if p.Issues[i].Code == code {
				return &p.Issues[i]
			}
		}
		return nil
	}
	p := mount(15)
	issue := find(p, workshop.MountingIneffective)
	if issue == nil || issue.Severity != WorkshopBlocking || issue.Parameters["gearId"] != x.bike ||
		issue.Parameters["start"] != x.day(10).Format(time.RFC3339Nano) || issue.Parameters["end"] != x.day(20).Format(time.RFC3339Nano) || p.Names[x.bike].Name != "Bike" {
		t.Fatalf("issues %+v names %+v", p.Issues, p.Names)
	}
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: x.revision(), Changes: []WorkshopChange{
		{Kind: "create", At: x.start, Target: WorkshopRef{Kind: "part", LocalRef: "third"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Third chain"}}`)},
		{Kind: "move", At: x.day(5), Order: 1, Target: WorkshopRef{Kind: "part", LocalRef: "third"}, Data: json.RawMessage(`{"moves":[{"partId":"third","gearId":"` + x.bike + `","slot":"chain"}]}`)},
	}}
	p = x.preview(r)
	if issue = find(p, workshop.MountingLimited); issue == nil || issue.Severity != WorkshopWarning || issue.Parameters["partId"] != x.first ||
		issue.Parameters["until"] != x.day(10).Format(time.RFC3339Nano) || p.Names[x.first].Name != "First chain" {
		t.Fatalf("issues %+v names %+v", p.Issues, p.Names)
	}
}
