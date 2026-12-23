package importdiag

import (
	"encoding/xml"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestImportXMLSyntaxError(t *testing.T) {
	err := xml.Unmarshal([]byte("<synthetic></other>"), &struct{}{})
	if got := SafeErrorReason(fmt.Errorf("input: %w", err)); got != "invalid format" {
		t.Fatalf("reason %q", got)
	}
}

func TestJobErrorLegacyInterruption(t *testing.T) {
	if got := JobError("Import durch Server-Neustart unterbrochen. Bitte erneut starten."); got != "interrupted" {
		t.Fatalf("reason %q", got)
	}
}

func TestLogReasonKeepsOnlyTheDatabaseCode(t *testing.T) {
	err := fmt.Errorf("save: %w", &pgconn.PgError{Code: "23505", Message: "duplicate key", Detail: "Key (name)=(private)"})
	if got := LogReason(err); got != "database error (SQLSTATE 23505)" {
		t.Fatalf("reason %q", got)
	}
	if got := LogReason(SomeRecordsFailed(err)); got != "some records failed: database error (SQLSTATE 23505)" {
		t.Fatalf("reason %q", got)
	}
	if got := LogReason(errors.New("open private.fit")); got != "processing failed" {
		t.Fatalf("reason %q", got)
	}
}

func TestImportHistoryLegacyTimeout(t *testing.T) {
	msg := "processing timeout — server may have restarted"
	if got := HistoryReason(&msg); got == nil || *got != "timeout" {
		t.Fatal("legacy timeout lost")
	}
}
