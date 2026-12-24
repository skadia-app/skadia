package shadowfs

import (
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestReconcileRunReturnsErrorsOfChecks(t *testing.T) {
	pool := testdb.Open(t)
	done := 0
	job := NewReconcileJob(pool, nil, nil, t.TempDir(), nil, NewSchemaRenderer(), nil, 1)
	if _, err := job.Run(t.Context(), func(current int) { done = current }); err != nil {
		t.Fatal(err)
	}
	if done != ReconcileChecks {
		t.Errorf("%d checks done, want %d", done, ReconcileChecks)
	}
	pool.Close()
	done = 0
	_, err := job.Run(t.Context(), func(current int) { done = current })
	if err == nil || !strings.Contains(err.Error(), "archive_warnings: ") {
		t.Errorf("error %v, want that of the failed check", err)
	}
	if done != ReconcileChecks {
		t.Errorf("%d checks done after a failure, want %d", done, ReconcileChecks)
	}
}
