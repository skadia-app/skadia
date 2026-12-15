package database

import (
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// scanOptionalRow returns (nil, nil) when the query returned no row.
func scanOptionalRow[T any](row pgx.Row, scan func(*T, pgx.Row) error) (*T, error) {
	var item T
	if err := scan(&item, row); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &item, nil
}

// Label column scan failures at their source. Decoders already supply
// field-specific context for errors that occur after Scan succeeds.
type listRow struct {
	pgx.Row
	name string
}

func (r *listRow) Scan(dest ...any) error {
	if err := r.Row.Scan(dest...); err != nil {
		return fmt.Errorf("scan %s: %w", r.name, err)
	}
	return nil
}

func scanList[T any](rows pgx.Rows, scan func(*T, pgx.Row) error, itemName, listName string) ([]T, error) {
	row := &listRow{Row: rows, name: itemName}
	return collectList(rows, listName, func(item *T) error { return scan(item, row) })
}

// collectList closes rows and returns a non-nil slice even when the query is empty.
func collectList[T any](rows pgx.Rows, listName string, scan func(*T) error) ([]T, error) {
	defer rows.Close()
	items := []T{}
	for rows.Next() {
		var item T
		if err := scan(&item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list %s: %w", listName, err)
	}
	return items, nil
}
