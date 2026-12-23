package database

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestWorkshopCancelSwapReviewsLaterServiceAcrossPages(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	at := time.Now().UTC().Add(-time.Hour)
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0"}
	add := func(kind, ref, data string) int {
		target := WorkshopRef{Kind: "part", LocalRef: ref}
		if kind == "takeover" {
			target = WorkshopRef{Kind: "account"}
		}
		index := len(r.Changes)
		r.Changes = append(r.Changes, WorkshopChange{Kind: kind, Target: target, At: at, Order: int64(index), Data: json.RawMessage(data)})
		return index
	}
	add("takeover", "", `{"zone":"UTC"}`)
	add("create", "wheel", `{"identity":{"typeKey":"bike.wheel","templateKey":"bike.wheel","name":"Wheel"}}`)
	add("create", "tire", `{"identity":{"typeKey":"bike.tire","name":"Tire"}}`)
	add("create", "tube", `{"identity":{"typeKey":"bike.tube","name":"Spare","condition":"used"}}`)
	add("create", "fill", `{"identity":{"typeKey":"bike.tubeless_sealant","name":"Sealant"}}`)
	add("move", "fill", `{"moves":[{"partId":"tire","parentId":"wheel","slot":"tire"},{"partId":"fill","parentId":"wheel","slot":"sealant"}],"actions":[{"partId":"fill","parentId":"wheel","kind":"initialFill","volume":80,"unit":"ml","confirmedClosed":true}]}`)
	add("service", "tube", `{"service":{"event":{"description":"Inspection in storage"}}}`)
	swap := add("move", "fill", `{"moves":[{"partId":"fill"},{"partId":"tube","parentId":"wheel","slot":"tube"}],"actions":[{"partId":"fill","parentId":"wheel","kind":"discardFill"}]}`)
	event := add("service", "tube", `{"service":{"event":{"description":"Patched tube"}}}`)
	at = at.Add(time.Minute)
	add("service", "wheel", `{"service":{"event":{"description":"Unrelated work"}}}`)
	series := add("service", "tube", `{"service":{"series":{"name":"Thickness","key":"thickness","unit":"mm","direction":"increasing"}}}`)
	r.Changes[series].Ref = "thickness"
	point := add("service", "tube", `{"service":{"point":{"seriesId":"thickness","value":2}}}`)
	preview, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Digest = preview.Digest
	result, err := db.CommitWorkshop(ctx, owner, r)
	if err != nil {
		t.Fatalf("record work: %v %+v", err, preview.Issues)
	}
	tube, fill := result.References["tube"], result.References["fill"]
	ids := result.OperationIDs
	page, err := db.WorkshopView(ctx, owner, WorkshopQuery{Section: "operations", Limit: swap + 1})
	if err != nil || len(page.Operations) != swap+1 || page.Operations[swap].ID != ids[swap] || page.NextCursor == "" {
		t.Fatalf("expected swap at page boundary: %v %+v", err, page.Counts)
	}

	original := r.Changes
	blockers := func(p WorkshopPreview) []WorkshopIssue {
		return slices.DeleteFunc(slices.Clone(p.Issues), func(issue WorkshopIssue) bool { return issue.Severity != "blocking" })
	}
	r = WorkshopRequest{RequestID: uuid.NewString(), Revision: result.Revision, Changes: []WorkshopChange{
		{Kind: "cancel", Target: WorkshopRef{Kind: fill.Kind, ID: fill.ID}, At: at, Supersedes: ids[swap], Data: json.RawMessage(`{}`)},
	}}
	preview, err = db.PreviewWorkshop(ctx, owner, r)
	issues := blockers(preview)
	if err != nil || len(issues) != 2 {
		t.Fatalf("expected two decisions: %v %+v", err, preview.Issues)
	}
	for i, op := range []int{event, point} {
		issue := issues[i]
		if issue.Key != "replacement:"+ids[swap]+":"+ids[op] || issue.Code != "replacement_follower" ||
			issue.Target != tube || !slices.Equal(issue.Choices, []string{"retain"}) ||
			issue.Parameters["changeId"] != ids[swap] || issue.Parameters["kind"] != "service" ||
			issue.Parameters["operationId"] != ids[op] || issue.Parameters["at"] != original[op].At {
			t.Fatalf("unexpected dependency: %+v", issue)
		}
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, owner, r); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("unresolved cancellation: %v", err)
	}
	before, err := loadWorkshopSnapshot(ctx, db.Pool, owner)
	if err != nil || before.revision != result.Revision || len(before.history) != len(ids) ||
		before.projection.Lifecycle.At(fill, at).State != workshop.StatusConsumed {
		t.Fatalf("blocked commit changed the inventory: %v", err)
	}
	key := issues[1].Key
	r.Decisions = map[string]string{key: "transfer"}
	if _, err := db.PreviewWorkshop(ctx, owner, r); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("invalid decision: %v", err)
	}
	r.Decisions[key] = "retain"
	partial, err := db.PreviewWorkshop(ctx, owner, r)
	if pending := blockers(partial); err != nil || len(pending) != 1 || pending[0].Key != issues[0].Key {
		t.Fatalf("retaining one entry must not approve both: %v %+v", err, partial.Issues)
	}
	r.Changes = append(r.Changes, WorkshopChange{
		Kind: "service", Target: WorkshopRef{Kind: tube.Kind, ID: tube.ID}, At: at, Order: 1, Supersedes: ids[event],
		Data: json.RawMessage(`{"service":{"event":{"description":"Patched in storage"}}}`),
	})
	corrected, err := db.PreviewWorkshop(ctx, owner, r)
	if err != nil || len(blockers(corrected)) != 0 {
		t.Fatalf("corrected service: %v %+v", err, corrected.Issues)
	}
	r.Changes[1].Kind, r.Changes[1].Data = "cancel", json.RawMessage(`{}`)
	r.Decisions[issues[0].Key] = "retain"
	if _, err := db.PreviewWorkshop(ctx, owner, r); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("stale decision on cancelled entry: %v", err)
	}
	delete(r.Decisions, issues[0].Key)
	preview, err = db.PreviewWorkshop(ctx, owner, r)
	if err != nil || len(blockers(preview)) != 0 {
		t.Fatalf("resolved cancellation: %v %+v", err, preview.Issues)
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(ctx, owner, r); err != nil {
		t.Fatal(err)
	}
	after, err := loadWorkshopSnapshot(ctx, db.Pool, owner)
	if err != nil {
		t.Fatal(err)
	}
	p := after.projection
	if p.Lifecycle.At(tube, at).State != workshop.StatusStored || p.Lifecycle.At(fill, at).ParentID != result.References["wheel"].ID ||
		p.Assembly.Fills[fill.ID].InitialML == nil || *p.Assembly.Fills[fill.ID].InitialML != 80 || len(p.Services.Points) != 1 || p.Services.Points[0].OperationID != ids[point] ||
		len(p.Services.Events) != 2 || slices.ContainsFunc(p.Services.Events, func(e workshop.ServiceEvent) bool { return e.OperationID == ids[event] }) {
		t.Fatalf("wrong retained work or restored mounts: %+v %+v", p.Services, p.Timeline.Direct)
	}
}
