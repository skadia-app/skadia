package geodata

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ---------------------------------------------------------------------------
// Artifacts
// ---------------------------------------------------------------------------

const artifactCols = `t.kind, t.cell, t.state, t.origin, t.input_version, t.built_at, t.size_bytes, t.error, t.updated_at, t.cleanup_requested_at`

func scanArtifact(row pgx.Row) (Artifact, error) {
	var (
		t      Artifact
		kind   string
		errRaw []byte
	)
	if err := row.Scan(&kind, &t.Cell, &t.State, &t.Origin, &t.InputVersion, &t.BuiltAt, &t.SizeBytes, &errRaw, &t.UpdatedAt, &t.CleanupRequestedAt); err != nil {
		return Artifact{}, err
	}
	t.Kind = CellKind(kind)
	if len(errRaw) > 0 && string(errRaw) != "null" {
		t.Error = &ErrorInfo{}
		if err := json.Unmarshal(errRaw, t.Error); err != nil {
			return Artifact{}, fmt.Errorf("artifact %s/%s error: %w", kind, t.Cell, err)
		}
	}
	return t, nil
}

// ListArtifacts returns the rows of kind for the given cell ids (every row
// of the kind for nil), keyed by cell id.
func ListArtifacts(ctx context.Context, q Querier, kind CellKind, cells []string) (map[string]Artifact, error) {
	rows, err := q.Query(ctx, `SELECT `+artifactCols+` FROM geo_artifacts t
		WHERE t.kind = $1 AND ($2::text[] IS NULL OR t.cell = ANY($2))`, string(kind), cells)
	if err != nil {
		return nil, fmt.Errorf("list %s artifacts: %w", kind, err)
	}
	defer rows.Close()
	out := map[string]Artifact{}
	for rows.Next() {
		t, err := scanArtifact(rows)
		if err != nil {
			return nil, err
		}
		out[t.Cell] = t
	}
	return out, rows.Err()
}

// ListAllArtifacts returns every geo_artifacts row, ordered by kind and cell.
func ListAllArtifacts(ctx context.Context, q Querier) ([]Artifact, error) {
	rows, err := q.Query(ctx, `SELECT `+artifactCols+` FROM geo_artifacts t ORDER BY t.kind, t.cell`)
	if err != nil {
		return nil, fmt.Errorf("list artifacts: %w", err)
	}
	defer rows.Close()
	var out []Artifact
	for rows.Next() {
		t, err := scanArtifact(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// checkCells validates cell ids against kind's pattern.
func checkCells(kind CellKind, cells []string) error {
	for _, c := range cells {
		if _, err := ParseCell(kind, c); err != nil {
			return err
		}
	}
	return nil
}

// RequestCleanup sets cleanup_requested_at on the rows of kind for cells
// (an existing request keeps its time) and returns how many rows it marked.
// It checks only the ids; whether a cell may be deleted is the caller's
// decision, and the cleanup phase checks it again.
func RequestCleanup(ctx context.Context, q Querier, kind CellKind, cells []string) (int, error) {
	if len(cells) == 0 {
		return 0, nil
	}
	if err := checkCells(kind, cells); err != nil {
		return 0, err
	}
	tag, err := q.Exec(ctx, `
		UPDATE geo_artifacts SET cleanup_requested_at = COALESCE(cleanup_requested_at, now()), updated_at = now()
		 WHERE kind = $1 AND cell = ANY($2::text[])`, string(kind), cells)
	if err != nil {
		return 0, fmt.Errorf("request cleanup of %s cells: %w", kind, err)
	}
	return int(tag.RowsAffected()), nil
}

// ClearCleanupRequest takes back the cleanup request of the rows of kind for
// cells (a cell that became desired again is kept).
func ClearCleanupRequest(ctx context.Context, q Querier, kind CellKind, cells []string) error {
	if len(cells) == 0 {
		return nil
	}
	if err := checkCells(kind, cells); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `
		UPDATE geo_artifacts SET cleanup_requested_at = NULL, updated_at = now()
		 WHERE kind = $1 AND cell = ANY($2::text[]) AND cleanup_requested_at IS NOT NULL`,
		string(kind), cells); err != nil {
		return fmt.Errorf("clear cleanup request of %s cells: %w", kind, err)
	}
	return nil
}

// DeleteArtifactRow removes the row of one cell (after its files were
// deleted). A missing row is not an error; the result says whether a row
// was removed.
func DeleteArtifactRow(ctx context.Context, q Querier, kind CellKind, cell string) (bool, error) {
	if _, err := ParseCell(kind, cell); err != nil {
		return false, err
	}
	tag, err := q.Exec(ctx, `DELETE FROM geo_artifacts WHERE kind = $1 AND cell = $2`, string(kind), cell)
	if err != nil {
		return false, fmt.Errorf("delete artifact %s/%s: %w", kind, cell, err)
	}
	return tag.RowsAffected() > 0, nil
}

// SetInputVersions stores the input version of each cell of kind (cell id →
// version) on its existing row, after the step that built or downloaded the
// cell wrote the row. A cell without a row or an empty version is an error:
// the version describes a file (or a confirmed empty cell) that exists.
func SetInputVersions(ctx context.Context, q Querier, kind CellKind, versions map[string]string) error {
	if len(versions) == 0 {
		return nil
	}
	cells := make([]string, 0, len(versions))
	for c := range versions {
		cells = append(cells, c)
	}
	slices.Sort(cells)
	vals := make([]string, len(cells))
	for i, c := range cells {
		if _, err := ParseCell(kind, c); err != nil {
			return err
		}
		if versions[c] == "" {
			return fmt.Errorf("artifact %s/%s: empty input version", kind, c)
		}
		vals[i] = versions[c]
	}
	rows, err := q.Query(ctx, `
		UPDATE geo_artifacts t SET input_version = u.v, updated_at = now()
		  FROM unnest($2::text[], $3::text[]) AS u(c, v)
		 WHERE t.kind = $1 AND t.cell = u.c
		RETURNING t.cell`, string(kind), cells, vals)
	if err != nil {
		return fmt.Errorf("set %s input versions: %w", kind, err)
	}
	defer rows.Close()
	seen := make(map[string]bool, len(cells))
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return fmt.Errorf("set %s input versions: %w", kind, err)
		}
		seen[c] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("set %s input versions: %w", kind, err)
	}
	var missing []string
	for _, c := range cells {
		if !seen[c] {
			missing = append(missing, c)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("set %s input versions: no row for %s", kind, strings.Join(missing, ", "))
	}
	return nil
}

// UpsertArtifacts writes artifact rows (UpdatedAt is set by the database).
// Every cell id is checked against its kind's pattern. A written row loses
// its cleanup request: a step wrote the cell because an area needs it.
func UpsertArtifacts(ctx context.Context, q Querier, arts []Artifact) error {
	if len(arts) == 0 {
		return nil
	}
	kinds := make([]string, len(arts))
	cells := make([]string, len(arts))
	states := make([]string, len(arts))
	origins := make([]*string, len(arts))
	inputs := make([]*string, len(arts))
	built := make([]*time.Time, len(arts))
	sizes := make([]*int64, len(arts))
	errs := make([]*string, len(arts))
	for i, t := range arts {
		if _, err := ParseCell(t.Kind, t.Cell); err != nil {
			return err
		}
		switch t.State {
		case ArtifactPresent, ArtifactEmpty, ArtifactFailed:
		default:
			return fmt.Errorf("artifact %s/%s: unknown state %q", t.Kind, t.Cell, t.State)
		}
		kinds[i], cells[i], states[i] = string(t.Kind), t.Cell, t.State
		origins[i], inputs[i], built[i], sizes[i] = t.Origin, t.InputVersion, t.BuiltAt, t.SizeBytes
		if t.Error != nil {
			b, err := json.Marshal(t.Error)
			if err != nil {
				return err
			}
			s := string(b)
			errs[i] = &s
		}
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO geo_artifacts (kind, cell, state, origin, input_version, built_at, size_bytes, error, updated_at)
		SELECT k, c, s, o, iv, b, sz, e::jsonb, now()
		  FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::timestamptz[], $7::bigint[], $8::text[])
		       AS u(k, c, s, o, iv, b, sz, e)
		ON CONFLICT (kind, cell) DO UPDATE SET
		    state = EXCLUDED.state, origin = EXCLUDED.origin, input_version = EXCLUDED.input_version,
		    built_at = EXCLUDED.built_at, size_bytes = EXCLUDED.size_bytes, error = EXCLUDED.error,
		    cleanup_requested_at = NULL, updated_at = now()`,
		kinds, cells, states, origins, inputs, built, sizes, errs); err != nil {
		return fmt.Errorf("upsert artifacts: %w", err)
	}
	return nil
}

// CellCounts are the states of the desired cells of one kind.
type CellCounts struct {
	Present int `json:"cells_present"`
	Empty   int `json:"cells_empty"`
	Failed  int `json:"cells_failed"`
	Total   int `json:"cells_total"`
}

// CountCells counts the states of cells (ids of one kind); cells without a
// row count only towards Total.
func CountCells(ctx context.Context, q Querier, kind CellKind, cells []string) (CellCounts, error) {
	c := CellCounts{Total: len(cells)}
	if len(cells) == 0 {
		return c, nil
	}
	err := q.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE state = 'present'), count(*) FILTER (WHERE state = 'empty'),
		       count(*) FILTER (WHERE state = 'failed')
		  FROM geo_artifacts WHERE kind = $1 AND cell = ANY($2)`, string(kind), cells).
		Scan(&c.Present, &c.Empty, &c.Failed)
	if err != nil {
		return CellCounts{}, fmt.Errorf("count %s cells: %w", kind, err)
	}
	return c, nil
}
