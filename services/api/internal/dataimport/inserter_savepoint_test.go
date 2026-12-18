package dataimport

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type importRowSavepointTestTx struct {
	pgx.Tx
	statements []string
	failOn     string
	err        error
}

func (tx *importRowSavepointTestTx) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	tx.statements = append(tx.statements, sql)
	if sql == tx.failOn {
		return pgconn.CommandTag{}, tx.err
	}
	return pgconn.CommandTag{}, nil
}

func TestFinishImportRowSavepoint(t *testing.T) {
	const rollback = "ROLLBACK TO SAVEPOINT import_row"
	const release = "RELEASE SAVEPOINT import_row"
	insertErr := errors.New("insert failed")
	txErr := errors.New("transaction command failed")

	for _, tc := range []struct {
		name      string
		result    insertResult
		failOn    string
		wantSQL   []string
		wantError string
	}{
		{name: "inserted", result: inserted, wantSQL: []string{release}},
		{name: "skipped", result: skipped, wantSQL: []string{release}},
		{name: "failed insert", result: failed, wantSQL: []string{rollback, release}},
		{
			name: "rollback fails", result: failed, failOn: rollback,
			wantSQL:   []string{rollback},
			wantError: "importTable tags row 2: rollback savepoint after insert failed: transaction command failed",
		},
		{
			name: "release after rollback fails", result: failed, failOn: release,
			wantSQL:   []string{rollback, release},
			wantError: "importTable tags row 2: release failed savepoint: transaction command failed",
		},
		{
			name: "release after success fails", result: inserted, failOn: release,
			wantSQL:   []string{release},
			wantError: "importTable tags row 2: release savepoint: transaction command failed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := &importRowSavepointTestTx{failOn: tc.failOn, err: txErr}
			err := finishImportRowSavepoint(t.Context(), tx, "tags", 2, tc.result, insertErr)
			if !slices.Equal(tx.statements, tc.wantSQL) {
				t.Fatalf("SQL statement order = %q, want %q", tx.statements, tc.wantSQL)
			}
			if tc.wantError == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if !errors.Is(err, txErr) || err.Error() != tc.wantError {
				t.Fatalf("error = %v, want %q wrapping the transaction error", err, tc.wantError)
			}
		})
	}
}
