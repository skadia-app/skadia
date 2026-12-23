package database

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// A removed task or measurement series takes the entries that depend on it
// along in one request: either they stay without their reference, or they are
// cancelled as well. Leaving them behind is refused.
func TestWorkshopRemovedCareSettlesDependents(t *testing.T) {
	db, owner := gearTestDB(t)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	change := func(kind string, target WorkshopRef, ref, data string) WorkshopChange {
		return WorkshopChange{Kind: kind, Ref: ref, At: at, Target: target, Data: json.RawMessage(data)}
	}
	revision := "0"
	request := func(changes ...WorkshopChange) WorkshopRequest {
		for i := range changes {
			changes[i].Order = int64(i)
		}
		return WorkshopRequest{RequestID: uuid.NewString(), Revision: revision, Changes: changes}
	}
	commit := func(t *testing.T, changes ...WorkshopChange) WorkshopResult {
		t.Helper()
		result := commitWorkshopTest(t, db, owner, request(changes...))
		revision = result.Revision
		return result
	}
	local := func(kind, ref string) WorkshopRef { return WorkshopRef{Kind: kind, LocalRef: ref} }
	setup := commit(t,
		change("takeover", WorkshopRef{Kind: "account"}, "", `{"zone":"UTC"}`),
		change("create", local("gear", "bike"), "", `{"identity":{"typeKey":"bike.road","templateKey":"bike","name":"Road"}}`),
		change("create", local("part", "wheel"), "", `{"identity":{"typeKey":"bike.wheel","templateKey":"bike.wheel","name":"Wheel"}}`),
		change("create", local("part", "tire"), "", `{"identity":{"typeKey":"bike.tire","name":"Tire"}}`),
		change("create", local("part", "fill"), "", `{"identity":{"typeKey":"bike.tubeless_sealant","name":"Sealant"}}`),
		change("move", local("part", "wheel"), "", `{"moves":[{"partId":"wheel","gearId":"bike","slot":"wheel_front"},{"partId":"tire","parentId":"wheel","slot":"tire"},{"partId":"fill","parentId":"wheel","slot":"sealant"}],"actions":[{"partId":"fill","parentId":"wheel","kind":"initialFill","volume":80,"unit":"ml","confirmedClosed":true}]}`),
	)
	bike := WorkshopRef{Kind: "gear", ID: setup.References["bike"].ID}
	fill := WorkshopRef{Kind: "part", ID: setup.References["fill"].ID}
	wheel := setup.References["wheel"].ID
	refill := func(tasks string) string {
		return `{"actions":[{"partId":"` + fill.ID + `","parentId":"` + wheel + `","kind":"refill","volume":25,"unit":"ml"` + tasks + `}]}`
	}
	cancel := func(target WorkshopRef, id string) WorkshopChange {
		c := change("cancel", target, "", `{}`)
		c.Supersedes = id
		return c
	}
	correct := func(kind string, target WorkshopRef, id, data string) WorkshopChange {
		c := change(kind, target, "", data)
		c.Supersedes = id
		return c
	}
	record := func(t *testing.T) (check, renew, length, work, reading, refilled string) {
		t.Helper()
		task := func(name string) string {
			return `{"service":{"task":{"name":"` + name + `","zone":"UTC","start":"` + at.Format(time.RFC3339) + `","conditions":[{"metric":"distance_m","limit":500000}]}}}`
		}
		ids := commit(t,
			change("service", bike, "check", task("Check")),
			change("service", fill, "renew", task("Renew")),
			change("service", bike, "length", `{"service":{"series":{"name":"Length","key":"length","unit":"mm","direction":"increasing","limit":2}}}`),
			change("service", bike, "", `{"service":{"event":{"taskIds":["check"]}}}`),
			change("service", bike, "", `{"service":{"point":{"seriesId":"length","value":1.25}}}`),
		).OperationIDs
		// The work refers to a recorded task, as the page sends it.
		done := commit(t, change("work", fill, "", refill(`,"taskIds":["`+ids[1]+`"]`)))
		return ids[0], ids[1], ids[2], ids[3], ids[4], done.OperationIDs[0]
	}
	ledger := func(t *testing.T) workshop.ServiceLedger {
		t.Helper()
		s, err := loadWorkshopSnapshot(t.Context(), db.Pool, owner)
		if err != nil {
			t.Fatal(err)
		}
		return s.projection.Services
	}

	t.Run("left behind", func(t *testing.T) {
		check, renew, length, work, reading, refilled := record(t)
		for _, e := range ledger(t).Events {
			if want := map[string]string{refilled: workshop.Refill}[e.OperationID]; e.Work != want {
				t.Errorf("entry %s names the work %q, want %q", e.ID, e.Work, want)
			}
		}
		for name, c := range map[string]WorkshopChange{"work": cancel(bike, check), "assembly": cancel(fill, renew), "reading": cancel(bike, length)} {
			if _, err := db.PreviewWorkshop(t.Context(), owner, request(c)); err == nil {
				t.Errorf("%s: removal left a dependent entry behind", name)
			}
		}
		commit(t, cancel(bike, check), cancel(fill, renew), cancel(bike, length), cancel(bike, work), cancel(bike, reading), correct("work", fill, refilled, refill("")))
		if l := ledger(t); len(l.Tasks) != 0 || len(l.Series) != 0 || len(l.Points) != 0 {
			t.Fatalf("cancelled entries remain: %+v", l)
		}
	})
	t.Run("kept", func(t *testing.T) {
		before := len(ledger(t).Events)
		check, renew, length, work, reading, refilled := record(t)
		booking := func(target WorkshopRef, service string) WorkshopChange {
			return change("cost", target, "", `{"cost":{"posting":{"kind":"service","state":"booked","amount":"12","currency":"EUR","storage":true,"serviceId":"`+service+`"}}}`)
		}
		booked := commit(t, booking(bike, work), booking(fill, refilled+":"+fill.ID)).OperationIDs
		commit(t,
			cancel(bike, check), cancel(fill, renew), cancel(bike, length),
			// The corrected assembly work has a log entry of its own.
			change("cost", fill, "", `{"cost":{"decision":{"postingId":"`+booked[1]+`","action":"reverse"}}}`),
			correct("service", bike, work, `{"service":{"event":{"taskIds":[],"description":"Check"}}}`),
			correct("work", fill, refilled, refill("")),
			cancel(bike, reading),
			change("service", bike, "", `{"service":{"event":{"taskIds":[],"description":"Length: 1.25 mm"}}}`),
		)
		l := ledger(t)
		names := map[string]bool{}
		for _, event := range l.Events {
			names[event.Description] = true
			if len(event.TaskIDs) != 0 {
				t.Errorf("entry still refers to a removed task: %+v", event)
			}
		}
		if len(l.Tasks) != 0 || len(l.Series) != 0 || len(l.Points) != 0 || len(l.Events) < before+2 || !names["Check"] || !names["Length: 1.25 mm"] {
			t.Fatalf("kept entries: %+v", l)
		}
		view, err := db.WorkshopView(t.Context(), owner, WorkshopQuery{View: "costs"})
		if err != nil || len(view.Costs.Postings) != 1 || view.Costs.Postings[0].ServiceID != work {
			t.Fatalf("bookings: %v %+v", err, view.Costs)
		}
	})
}
