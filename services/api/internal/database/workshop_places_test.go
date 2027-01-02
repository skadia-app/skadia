package database

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// places returns the places of a part or type with their states.
func (x mountTest) places(q WorkshopRead) *WorkshopPage {
	x.t.Helper()
	q.Collection, q.Gear, q.Limit = "places", workshopGear(x.bike), 200
	page, err := ReadWorkshop(x.ctx, x.strict.Pool, x.owner, q)
	if err != nil {
		x.t.Fatal(err)
	}
	return page
}

// The list and the installation judge every place alike.
func TestWorkshopPlacesMatchInstallations(t *testing.T) {
	x := newMountTest(t)
	wheel, tire := x.part(0, "bike.wheel", "Wheel", `,"templateKey":"bike.wheel"`), x.part(0, "bike.tire", "Mounted tire", "")
	x.move(x.start.AddDate(0, 0, 1), fmt.Sprintf(`{"moves":[{"partId":%[1]q,"gearId":%[2]q,"slot":"wheel_front"},{"partId":%[3]q,"parentId":%[1]q,"slot":"tire"}]}`, wheel, x.bike, tire))
	late := x.part(0, "bike.saddle", "Late saddle", "")
	x.move(x.start.AddDate(0, 0, 20), fmt.Sprintf(`{"moves":[{"partId":%q,"gearId":%q,"slot":"saddle"}]}`, late, x.bike))
	layouts := map[workshop.Target][]string{}
	p := x.projection()
	for _, holder := range []workshop.Target{workshopGear(x.bike), workshopPart(wheel)} {
		layout := p.DefinitionAt(holder, time.Now())
		for _, s := range layout.Template.Slots {
			layouts[holder] = append(layouts[holder], s.Key)
		}
		for _, s := range workshop.BikeSlots(gearpkg.Schema.WorkshopCatalog(), layout) {
			layouts[holder] = append(layouts[holder], s.Key)
		}
	}
	states := map[WorkshopPlaceState]int{}
	for _, typeKey := range []string{"bike.chain", "bike.tire", "bike.tube", "bike.wheel", "bike.cassette", "bike.saddle", "bike.trigger", "bike.crank_arms", "bike.bottom_bracket", "bike.handlebar", "bike.brake_pads", "bike.rim_tape", "bike.valve"} {
		part := x.part(0, typeKey, "Candidate", "")
		for _, n := range []int{10, 40} {
			page := x.places(WorkshopRead{Part: workshopPart(part), Day: x.day(n)})
			if page.NotMountable != "" {
				t.Fatalf("%s: %s", typeKey, page.NotMountable)
			}
			listed := map[workshop.Target][]string{}
			for _, place := range page.Places {
				states[place.State]++
				listed[place.Holder] = append(listed[place.Holder], place.Slot)
				m := WorkshopPlacement{Part: part, Holder: place.Holder, Slot: place.Slot, Day: x.day(n)}
				_, _, err := x.install(false, m)
				if mountable := errors.Is(err, ErrWorkshopPreviewOnly); mountable != (place.State == WorkshopPlaceFree || place.State == WorkshopPlaceUnclear) {
					t.Errorf("%s at %s on day %d is %s, but the installation says %v", typeKey, place.Slot, n, place.State, err)
				}
				if place.State != WorkshopPlaceOccupied {
					continue
				}
				for _, o := range place.Occupants {
					m.Replaces = append(m.Replaces, WorkshopReplacement{o.PartID, workshop.StatusStored})
				}
				if _, _, err := x.install(false, m); !errors.Is(err, ErrWorkshopPreviewOnly) {
					t.Errorf("%s replacing at %s on day %d: %v", typeKey, place.Slot, n, err)
				}
			}
			for holder, slots := range layouts {
				for _, slot := range slots {
					if slices.Contains(listed[holder], slot) {
						continue
					}
					_, _, err := x.install(false, WorkshopPlacement{Part: part, Holder: holder, Slot: slot, Day: x.day(n)})
					if e, ok := errors.AsType[*WorkshopMountError](err); !ok || e.Reason != WorkshopMountNoPlace {
						t.Errorf("%s at %s is not listed, but the installation says %v", typeKey, slot, err)
					}
				}
			}
		}
	}
	if states[WorkshopPlaceFree] < 5 || states[WorkshopPlaceOccupied] < 3 || states[WorkshopPlaceEditor] < 1 {
		t.Fatalf("too few cases: %v", states)
	}
	if page := x.places(WorkshopRead{Part: workshopPart(tire)}); page.NotMountable != WorkshopMountNotStored {
		t.Fatalf("mounted part: %q", page.NotMountable)
	}
	// The tire inside the wheel also takes the front place of the bike itself.
	page := x.places(WorkshopRead{TypeKey: "bike.tire"})
	got := map[string]WorkshopPlaceState{}
	for _, place := range page.Places {
		got[place.Holder.Kind+" "+place.Slot+" "+place.Side] = place.State
		if place.State == WorkshopPlaceOccupied && (len(place.Occupants) != 1 || place.Occupants[0].Name != "Mounted tire") {
			t.Errorf("occupants %+v", place.Occupants)
		}
	}
	if want := map[string]WorkshopPlaceState{"gear tire_front front": WorkshopPlaceOccupied, "gear tire_rear rear": WorkshopPlaceFree, "part tire front": WorkshopPlaceOccupied}; !maps.Equal(got, want) || page.Day != x.day(40) {
		t.Fatalf("places for a type: %v", got)
	}
}

func TestWorkshopPlacesUnclear(t *testing.T) {
	x, old, wheel := newVagueWheel(t)
	page := x.places(WorkshopRead{Part: workshopPart(wheel)})
	if len(page.Places) != 2 || page.Places[0].State != WorkshopPlaceUnclear || page.Places[1].State != WorkshopPlaceUnclear {
		t.Fatalf("places %+v", page)
	}
	if o := page.Places[0].Occupants; len(o) != 1 || o[0].PartID != old || !o[0].Unclear || !o[0].SinceUnknown {
		t.Fatalf("occupants %+v", o)
	}
}

// The wheel comes to the bike only after the day of the new tire.
func TestWorkshopMountUnclearNeighbourFromLaterAssembly(t *testing.T) {
	x, old, wheel := newVagueWheel(t)
	vague, next := x.part(0, "bike.tire", "Vague tire", ""), x.part(0, "bike.tire", "New tire", "")
	x.move(x.start.AddDate(0, 0, 1), fmt.Sprintf(`{"moves":[{"partId":%q,"gearId":%q}]}`, vague, x.bike))
	x.move(x.start.AddDate(0, 0, 2), fmt.Sprintf(`{"moves":[{"partId":%q}]}`, old))
	x.move(x.start.AddDate(0, 0, 5), fmt.Sprintf(`{"moves":[{"partId":%q,"gearId":%q,"slot":"wheel_front"}]}`, wheel, x.bike))
	page := x.places(WorkshopRead{Part: workshopPart(next), Day: x.day(3)})
	i := slices.IndexFunc(page.Places, func(p WorkshopPlace) bool { return p.Holder == workshopPart(wheel) })
	if i < 0 || page.Places[i].State != WorkshopPlaceUnclear {
		t.Fatalf("places %+v", page.Places)
	}
	d, _, err := x.install(false, WorkshopPlacement{Part: next, Holder: workshopPart(wheel), Day: x.day(3)})
	if !errors.Is(err, ErrWorkshopPreviewOnly) || d.Direct || len(d.Installations[0].Other) != 1 || d.Installations[0].Other[0].ID != vague {
		t.Fatalf("neighbour on the bike %+v %v", d, err)
	}
}
