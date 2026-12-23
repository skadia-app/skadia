package dataimport

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// workshopReplaySummary counts what a replay derives, independent of the
// record IDs a restore assigns.
func workshopReplaySummary(t *testing.T, ops []archivedOperation) map[string]int {
	t.Helper()
	history := make([]workshop.Operation, len(ops))
	for i, op := range ops {
		history[i] = op.operation()
	}
	p, err := workshop.Replay(history)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]int{
		"identities": len(p.Identities), "definitions": len(p.Definitions), "assemblyChanges": len(p.Assembly.Changes),
		"merges": len(p.Merges), "openings": len(p.Openings), "statuses": len(p.Statuses),
		"serviceTasks": len(p.Services.Tasks), "serviceEvents": len(p.Services.Events), "servicePoints": len(p.Services.Points),
		"costOperations": len(p.Costs.Operations), "receipts": len(p.Costs.Receipts()),
	}
}

// An archive in format version 1, exported by earlier code, restores with
// its complete journal, and the restored journal replays to the same
// projection as the archived one.
func TestWorkshopRestoreArchiveV1Fixture(t *testing.T) {
	dir := filepath.Join("testdata", "workshop_archive_v1")
	data, err := os.ReadFile(filepath.Join(dir, "data", "workshop_operations.json"))
	if err != nil {
		t.Fatal(err)
	}
	var archived []archivedOperation
	if err := json.Unmarshal(data, &archived); err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(archived, func(a, b archivedOperation) int { return int(a.Sequence - b.Sequence) })
	want := workshopReplaySummary(t, archived)

	pool := testDB(t)
	ctx := t.Context()
	owner := createTestUser(t, pool)
	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: NewDirSource(dir), TargetUserID: owner})
	if err != nil || result.WorkshopNotice != "" {
		var details string
		_ = pool.QueryRow(ctx, `SELECT coalesce(string_agg(details::text,' '),'') FROM workshop_restore_notices WHERE user_id=$1`, owner).Scan(&details)
		t.Fatalf("restore: %v %q %s", err, result.WorkshopNotice, details)
	}
	var restoredJSON []byte
	if err := pool.QueryRow(ctx, `SELECT coalesce(jsonb_agg(to_jsonb(o) ORDER BY sequence),'[]')::text FROM workshop_operations o WHERE user_id=$1`, owner).Scan(&restoredJSON); err != nil {
		t.Fatal(err)
	}
	var restored []archivedOperation
	if err := json.Unmarshal(restoredJSON, &restored); err != nil {
		t.Fatal(err)
	}
	kinds := func(ops []archivedOperation) []string {
		out := make([]string, len(ops))
		for i, op := range ops {
			out[i] = op.Kind
		}
		return out
	}
	if !slices.Equal(kinds(restored), kinds(archived)) {
		t.Fatalf("restored kinds %v, archived %v", kinds(restored), kinds(archived))
	}
	got := workshopReplaySummary(t, restored)
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: restored %d, archived %d", k, got[k], v)
		}
	}
	if want["identities"] == 0 || want["costOperations"] == 0 || want["merges"] == 0 {
		t.Fatalf("fixture lost its coverage: %v", want)
	}
}
