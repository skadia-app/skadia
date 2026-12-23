package database

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

// workshopWheelWithTire records a wheel whose tire is fitted at mounted;
// later, when set, records a repair of that tire in the wheel.
func workshopWheelWithTire(t *testing.T, db *DB, owner string, mounted, later time.Time) WorkshopResult {
	t.Helper()
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0"}
	add := func(kind, ref string, at time.Time, data string) {
		target := WorkshopRef{Kind: "part", LocalRef: ref}
		if kind == "takeover" {
			target = WorkshopRef{Kind: "account"}
		}
		r.Changes = append(r.Changes, WorkshopChange{Kind: kind, Target: target, At: at, Order: int64(len(r.Changes)), Data: json.RawMessage(data)})
	}
	start := mounted.Add(-24 * time.Hour)
	add("takeover", "", start, `{"zone":"UTC"}`)
	add("create", "wheel", start, `{"identity":{"typeKey":"bike.wheel","templateKey":"bike.wheel","name":"Wheel"}}`)
	add("create", "tire", start, `{"identity":{"typeKey":"bike.tire","name":"Old tire"}}`)
	add("create", "spare", start, `{"identity":{"typeKey":"bike.tire","name":"New tire","condition":"used"}}`)
	add("move", "tire", mounted, `{"moves":[{"partId":"tire","parentId":"wheel","slot":"tire"}]}`)
	if !later.IsZero() {
		add("work", "tire", later, `{"actions":[{"kind":"repair","partId":"tire","parentId":"wheel"}]}`)
	}
	return commitWorkshopTest(t, db, owner, r)
}

func workshopTireSwap(result WorkshopResult, at time.Time) WorkshopRequest {
	wheel, tire, spare := result.References["wheel"].ID, result.References["tire"].ID, result.References["spare"].ID
	return WorkshopRequest{RequestID: uuid.NewString(), Revision: result.Revision, Changes: []WorkshopChange{{
		Kind: "move", At: at, Target: WorkshopRef{Kind: "part", ID: spare},
		Data: json.RawMessage(`{"moves":[{"partId":"` + tire + `"},{"partId":"` + spare + `","parentId":"` + wheel + `","slot":"tire"}]}`),
	}}}
}

func workshopBlockers(p WorkshopPreview) []WorkshopIssue {
	return slices.DeleteFunc(slices.Clone(p.Issues), func(issue WorkshopIssue) bool { return issue.Severity != "blocking" })
}

// A swap dated before the old part was mounted takes off nothing: replay
// would keep the old part's mounting and only fit the new one for the gap.
// The preview blocks it; the same swap after the mount passes.
func TestWorkshopSwapBeforeMountIsBlocked(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	mounted := time.Now().UTC().Truncate(time.Microsecond).Add(-48 * time.Hour)
	result := workshopWheelWithTire(t, db, owner, mounted, time.Time{})
	tire := result.References["tire"]

	early := workshopTireSwap(result, mounted.Add(-time.Hour))
	preview, err := db.PreviewWorkshop(ctx, owner, early)
	if err != nil {
		t.Fatal(err)
	}
	blockers := workshopBlockers(preview)
	if len(blockers) != 1 {
		t.Fatalf("expected one blocking issue: %+v", preview.Issues)
	}
	issue := blockers[0]
	op := preview.Operations[0]
	if issue.Code != WorkshopIssueNotMounted || issue.Target != tire || issue.Scope != WorkshopIssueChange ||
		issue.Key != "notMounted:"+op.ID+":"+tire.ID || issue.Parameters["changeId"] != op.ID ||
		issue.Parameters["at"] != op.At.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("issue %+v", issue)
	}
	early.Digest = preview.Digest
	_, err = db.CommitWorkshop(ctx, owner, early)
	if condition, issues := WorkshopViolation(err); !errors.Is(err, ErrWorkshopInvalid) || condition != WorkshopInvalidUnsettled ||
		len(issues) != 1 || issues[0].Code != WorkshopIssueNotMounted {
		t.Fatalf("committed a swap before the mount: %v %+v", err, issues)
	}

	// Exactly at the mounting instant the swap follows the mount, so the
	// tire is attached and the removal is real.
	for _, at := range []time.Time{mounted, mounted.Add(time.Hour)} {
		ok := workshopTireSwap(result, at)
		preview, err = db.PreviewWorkshop(ctx, owner, ok)
		if err != nil {
			t.Fatal(err)
		}
		if blockers := workshopBlockers(preview); len(blockers) != 0 {
			t.Fatalf("swap at %s blocked: %+v", at, blockers)
		}
	}
	commitWorkshopTest(t, db, owner, workshopTireSwap(result, mounted.Add(time.Hour)))
}

// A swap dated before a later recorded repair of the old part in the same
// wheel leaves that repair without the part in the wheel. The preview names
// the repair's change as blocking; a swap after the repair passes. A later
// service of the old part alone stays with the part and blocks nothing.
func TestWorkshopSwapBeforeLaterWorkOnOldPartIsBlocked(t *testing.T) {
	db, owner := gearTestDB(t)
	ctx := t.Context()
	mounted := time.Now().UTC().Truncate(time.Microsecond).Add(-72 * time.Hour)
	repaired := mounted.Add(24 * time.Hour)
	result := workshopWheelWithTire(t, db, owner, mounted, repaired)
	tire := result.References["tire"]
	repair := result.OperationIDs[len(result.OperationIDs)-1]

	preview, err := db.PreviewWorkshop(ctx, owner, workshopTireSwap(result, mounted.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	blockers := workshopBlockers(preview)
	if len(blockers) != 1 || blockers[0].Code != "missingMount" || blockers[0].Target != tire ||
		blockers[0].Scope != WorkshopIssueChange || blockers[0].Parameters["changeId"] != repair {
		t.Fatalf("expected the later repair to block: %+v", preview.Issues)
	}
	preview, err = db.PreviewWorkshop(ctx, owner, workshopTireSwap(result, repaired.Add(time.Hour)))
	if err != nil || len(workshopBlockers(preview)) != 0 {
		t.Fatalf("swap after the repair: %v %+v", err, preview.Issues)
	}

	service := WorkshopRequest{RequestID: uuid.NewString(), Revision: result.Revision, Changes: []WorkshopChange{{
		Kind: "service", At: repaired.Add(2 * time.Hour), Target: WorkshopRef{Kind: "part", ID: tire.ID},
		Data: json.RawMessage(`{"service":{"event":{"description":"Checked"}}}`),
	}}}
	result.Revision = commitWorkshopTest(t, db, owner, service).Revision
	preview, err = db.PreviewWorkshop(ctx, owner, workshopTireSwap(result, repaired.Add(time.Hour)))
	if err != nil || len(workshopBlockers(preview)) != 0 {
		t.Fatalf("a later service blocked the swap: %v %+v", err, preview.Issues)
	}
}
