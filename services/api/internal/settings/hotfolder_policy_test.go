package settings

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"
)

type hotfolderPolicyQuerier struct {
	Querier
	reads int
}

func (q *hotfolderPolicyQuerier) QueryRow(context.Context, string, ...any) pgx.Row {
	q.reads++
	return hotfolderPolicyRow{}
}

type hotfolderPolicyRow struct{}

func (hotfolderPolicyRow) Scan(...any) error { return errors.New("unexpected database read") }

func TestStoredHotfolderModeHonorsConfiguredFile(t *testing.T) {
	for _, empty := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing", true: "empty"}[empty], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "mode")
			if empty {
				if err := os.WriteFile(path, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("HOTFOLDER_MODE_FILE", path)
			for _, direct := range []string{"", "invalid", "disabled", "self-service"} {
				t.Setenv("HOTFOLDER_MODE", direct)
				q := &hotfolderPolicyQuerier{}
				got, err := StoredHotfolderMode(t.Context(), q)
				valid := direct == "disabled" || direct == "self-service"
				if q.reads != 0 {
					t.Errorf("configured override consulted database")
				}
				if valid && (err != nil || got != direct) {
					t.Errorf("valid direct fallback: %q, %v", got, err)
				}
				if !valid && (err == nil || got != "disabled") {
					t.Errorf("unresolved policy must fail closed: %q, %v", got, err)
				}
			}
		})
	}
}
