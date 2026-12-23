package database

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
)

// A request with more changes than one preview may replay is refused before
// any work; the largest allowed request passes the check.
func TestWorkshopRequestChangeLimit(t *testing.T) {
	db, owner := gearTestDB(t)
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	request := func(n int) WorkshopRequest {
		r := WorkshopRequest{RequestID: uuid.NewString(), Revision: "0", Changes: []WorkshopChange{
			{Kind: "takeover", At: at, Target: WorkshopRef{Kind: "account"}, Data: json.RawMessage(`{"zone":"UTC"}`)},
		}}
		for i := 1; i < n; i++ {
			r.Changes = append(r.Changes, WorkshopChange{Kind: "create", At: at, Order: int64(i), Target: WorkshopRef{Kind: "part", LocalRef: fmt.Sprintf("p%d", i)},
				Data: json.RawMessage(`{"identity":{"typeKey":"bike.chain","name":"Spare"}}`)})
		}
		return r
	}
	if _, err := db.PreviewWorkshop(t.Context(), owner, request(MaxWorkshopChanges+1)); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("oversized preview: %v", err)
	}
	over := request(MaxWorkshopChanges + 1)
	over.Digest = "x"
	if _, err := db.CommitWorkshop(t.Context(), owner, over); !errors.Is(err, ErrWorkshopInvalid) {
		t.Fatalf("oversized commit: %v", err)
	}
	if _, err := request(MaxWorkshopChanges).hash(owner); err != nil {
		t.Fatalf("largest request: %v", err)
	}
}
