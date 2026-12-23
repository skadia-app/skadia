package database

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type workshopMergeTest struct {
	t     *testing.T
	db    *DB
	owner string
}

func (x workshopMergeTest) run(query string, args ...any) {
	x.t.Helper()
	if _, err := x.db.Pool.Exec(x.t.Context(), query, args...); err != nil {
		x.t.Fatal(err)
	}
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

func workshopIssueCodes(issues []WorkshopIssue) []string {
	var codes []string
	for _, issue := range issues {
		codes = append(codes, issue.Code)
	}
	slices.Sort(codes)
	return codes
}
