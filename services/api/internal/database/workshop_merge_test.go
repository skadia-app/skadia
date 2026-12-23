package database

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type workshopMergeTest struct {
	t     *testing.T
	db    *DB
	owner string
}

func (x workshopMergeTest) revision() string {
	x.t.Helper()
	var rev string
	err := x.db.Pool.QueryRow(x.t.Context(), `SELECT revision::text FROM workshop_accounts WHERE user_id=$1`, x.owner).Scan(&rev)
	if errors.Is(err, pgx.ErrNoRows) {
		return "0"
	}
	if err != nil {
		x.t.Fatal(err)
	}
	return rev
}

func (x workshopMergeTest) commit(changes ...WorkshopChange) WorkshopResult {
	x.t.Helper()
	r := WorkshopRequest{RequestID: uuid.NewString(), Revision: x.revision(), Changes: changes}
	p, err := x.db.PreviewWorkshop(x.t.Context(), x.owner, r)
	if err != nil {
		x.t.Fatal(err)
	}
	r.Digest = p.Digest
	result, err := x.db.CommitWorkshop(x.t.Context(), x.owner, r)
	if err != nil {
		x.t.Fatalf("commit: %v %+v", err, p.Issues)
	}
	return result
}
