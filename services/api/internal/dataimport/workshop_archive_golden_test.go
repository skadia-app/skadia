package dataimport

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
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

// The summary of the switch returns with the history. It refers to nothing
// in the source account, and a damaged one never holds the history back.
func TestWorkshopRestoreTakeoverSummary(t *testing.T) {
	pool := testDB(t)
	ctx := t.Context()
	for name, tc := range map[string]struct {
		summary string
		want    bool
	}{
		"complete": {`[{"outcome":"activated","checked_at":"2025-03-01T10:00:00Z","zone":"Europe/Paris","zone_source":"profile",
 "reconciliation":{"at":"2025-03-01T10:00:00Z","before":{"gear":2},"after":{"gear":2},"conflicts":1,"readings":[{"reference":{"id":"source"}}]}}]`, true},
		"without comparison": {`[{"outcome":"activated","checked_at":"2025-03-01T10:00:00Z"}]`, false},
		"damaged":            {`[{"reconciliation":3}]`, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "workshop_archive_v1"))); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "data", "workshop_takeover_checks.json"), []byte(tc.summary), 0o600); err != nil {
				t.Fatal(err)
			}
			owner := createTestUser(t, pool)
			result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: NewDirSource(dir), TargetUserID: owner})
			if err != nil || result.WorkshopNotice != "" {
				t.Fatalf("restore: %v %+v", err, result)
			}
			view, err := (&database.DB{Pool: pool}).WorkshopView(ctx, owner, database.WorkshopQuery{})
			if err != nil || !view.Activated {
				t.Fatalf("history not restored: %v", err)
			}
			got := view.Takeover
			if !tc.want {
				if got.Reconciliation != nil || got.CheckedAt != nil {
					t.Fatalf("summary %+v", got)
				}
				return
			}
			if got.Reconciliation == nil || got.Reconciliation.Before.Gear != 2 || got.Reconciliation.Conflicts != 1 || got.Zone != "Europe/Paris" || got.ZoneSource != "profile" {
				t.Fatalf("summary %+v", got)
			}
			var stored string
			if err := pool.QueryRow(ctx, `SELECT reconciliation::text FROM workshop_takeover_checks WHERE user_id=$1`, owner).Scan(&stored); err != nil || strings.Contains(stored, "readings") {
				t.Fatalf("stored %s: %v", stored, err)
			}
		})
	}
}
