package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type gdprAuditTestTx struct {
	pgx.Tx
	t               *testing.T
	userID          string
	failStep        int
	failure         error
	count, affected int64
	statements      []string
}

// The statement recorder has no physical connection or bound session.
func (*gdprAuditTestTx) Conn() *pgx.Conn { return nil }

func (tx *gdprAuditTestTx) record(sql string, args []any) error {
	tx.t.Helper()
	tx.statements = append(tx.statements, sql)
	if len(args) != 1 || args[0] != tx.userID {
		tx.t.Fatalf("statement %d args = %v, want only user ID %q", len(tx.statements), args, tx.userID)
	}
	if len(tx.statements) == tx.failStep {
		return tx.failure
	}
	return nil
}

func (tx *gdprAuditTestTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	err := tx.record(sql, args)
	return pgconn.NewCommandTag(fmt.Sprintf("UPDATE %d", tx.affected)), err
}

func (tx *gdprAuditTestTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	return gdprAuditTestRow{count: tx.count, err: tx.record(sql, args)}
}

type gdprAuditTestRow struct {
	count int64
	err   error
}

func (r gdprAuditTestRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*int64) = r.count
	return nil
}

func TestAnonymizeUserAgentAuditTx(t *testing.T) {
	for _, tt := range []struct {
		name            string
		failStep        int
		count, affected int64
		wantPhase       string
		wantStatements  int
	}{
		{"empty audit", 0, 0, 0, "", 3},
		{"matching count", 0, 2, 2, "", 3},
		{"context failure", 1, 0, 0, "phase2_agent_audit_rls_context", 1},
		{"count failure", 2, 0, 0, "phase2_agent_audit_count", 2},
		{"update failure", 3, 0, 0, "phase2_agent_audit_anonymize", 3},
		{"short count", 0, 2, 1, "phase2_agent_audit_anonymize_count", 3},
		{"excess count", 0, 1, 2, "phase2_agent_audit_anonymize_count", 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sentinel := errors.New("synthetic audit failure")
			tx := &gdprAuditTestTx{t: t, userID: "synthetic-user", failStep: tt.failStep, failure: sentinel, count: tt.count, affected: tt.affected}
			var phases []string
			err := anonymizeUserAgentAuditTx(t.Context(), tx, tx.userID, func(phase, message string) {
				phases = append(phases, phase)
				if message == "" {
					t.Error("failure message is empty")
				}
			})
			if tt.wantPhase == "" {
				if err != nil || len(phases) != 0 {
					t.Fatalf("got error %v and phases %v, want success", err, phases)
				}
			} else if err == nil || len(phases) != 1 || phases[0] != tt.wantPhase {
				t.Fatalf("got error %v and phases %v, want one failure in %s", err, phases, tt.wantPhase)
			}
			if tt.failStep > 0 && !errors.Is(err, sentinel) {
				t.Errorf("error %v does not wrap statement failure", err)
			}
			if len(tx.statements) != tt.wantStatements {
				t.Fatalf("executed %d statements, want %d", len(tx.statements), tt.wantStatements)
			}
			if !strings.Contains(tx.statements[0], "set_config('app.current_user_id', $1, true)") {
				t.Errorf("first statement does not set transaction-local user context: %q", tx.statements[0])
			}
			if len(tx.statements) > 1 && tx.statements[1] != "SELECT count(*) FROM agent_audit_log WHERE user_id = $1" {
				t.Errorf("second statement does not count this user's audit rows: %q", tx.statements[1])
			}
			if len(tx.statements) > 2 && (!strings.Contains(tx.statements[2], "UPDATE agent_audit_log") || !strings.Contains(tx.statements[2], "WHERE user_id = $1")) {
				t.Errorf("third statement does not update this user's audit rows: %q", tx.statements[2])
			}
		})
	}
}
