package database

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// requireDependentIssue previews r and expects exactly one blocking issue
// naming the dependent operation; committing the preview stays refused.
func requireDependentIssue(t *testing.T, db *DB, owner string, r WorkshopRequest, operation, kind string, at time.Time, target workshop.Target) {
	t.Helper()
	preview, err := db.PreviewWorkshop(t.Context(), owner, r)
	if err != nil {
		t.Fatalf("preview failed instead of naming %s: %v", operation, err)
	}
	if len(preview.Issues) != 1 || preview.Digest == "" || len(preview.Operations) != len(r.Changes) {
		t.Fatalf("preview %+v", preview)
	}
	issue := preview.Issues[0]
	if issue.Code != "dependentOperation" || issue.Severity != "blocking" || issue.Scope != WorkshopIssueChange || issue.Target != target ||
		issue.Parameters["operationId"] != operation || issue.Parameters["reason"] == "" || issue.Key != "dependent:"+operation ||
		issue.Parameters["kind"] != kind || issue.Parameters["at"] != at.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("issue %+v", issue)
	}
	r.Digest = preview.Digest
	if _, err := db.CommitWorkshop(t.Context(), owner, r); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("committed past a dependent operation: %v", err)
	}
}

// Cancelling an opening that a recorded share splits leaves the share
// without its basis: the preview names the share instead of failing.
func TestWorkshopPreviewNamesShareOfCancelledOpening(t *testing.T) {
	db, owner := gearTestDB(t)
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	since := at.Add(-24 * time.Hour).Format(time.RFC3339Nano)
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0", Changes: []WorkshopChange{
		{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
		{Kind: "create", At: at, Order: 1, Target: WorkshopRef{Kind: "part", LocalRef: "chain"}, Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Chain"}}`)},
		{Kind: "opening", At: at, Order: 2, Target: WorkshopRef{Kind: "part", LocalRef: "chain"}, Data: json.RawMessage(`{"balances":{"distance_m":500000}}`)},
		{Kind: "share", At: at, Order: 3, Target: WorkshopRef{Kind: "part", LocalRef: "chain"}, Data: json.RawMessage(`{"since":"` + since + `","balances":{"distance_m":35000}}`)},
	}}
	result := commitWorkshopTest(t, db, owner, r)
	chain := result.References["chain"]
	opening, share := result.OperationIDs[2], result.OperationIDs[3]
	cancel := WorkshopRequest{RequestID: uuid.NewString(), Revision: result.Revision, Changes: []WorkshopChange{
		{Kind: "cancel", At: at.Add(time.Minute), Target: WorkshopRef{Kind: "part", ID: chain.ID}, Data: json.RawMessage(`{}`), Supersedes: opening},
	}}
	requireDependentIssue(t, db, owner, cancel, share, "share", at, chain)
	// Cancelling the share with the opening resolves it.
	cancel.Changes = append(cancel.Changes, WorkshopChange{Kind: "cancel", At: at.Add(time.Minute), Order: 1, Target: WorkshopRef{Kind: "part", ID: chain.ID}, Data: json.RawMessage(`{}`), Supersedes: share})
	commitWorkshopTest(t, db, owner, cancel)
}
