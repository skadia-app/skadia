package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
)

// ExternalSQLRows caps each page of free queries from connected programs.
const ExternalSQLRows = 2_000

var ErrSQLResultEncoding = errors.New("run_sql result cannot be encoded as JSON")

// ExternalResultChars limits the result text before the transport adds its notice.
const ExternalResultChars = 400_000

func SQLPage(rows []map[string]any, more bool) map[string]any {
	count := len(rows)
	return map[string]any{"rows": rows, "count": count, "visible_count": count, "has_more": more}
}

// Reserve the complete JSON envelope including both counts. false takes one
// more character than true, and we don't yet know if this is the last row.
func sqlPageOverhead(count int) int {
	return emptySQLPageChars + 2*(len(strconv.Itoa(count))-1)
}

var emptySQLPageChars = func() int {
	data, _ := json.Marshal(SQLPage([]map[string]any{}, false))
	return len(data)
}()

type sqlPageBudget struct {
	rowChars int
}

// Count encoded characters, including escapes, the separators between
// rows and the metadata surrounding the array.
func (b *sqlPageBudget) accept(fields []pgconn.FieldDescription, row map[string]any, previous int, external bool) (bool, error) {
	// Reject values without a JSON representation before auditing success.
	data, err := json.Marshal(row)
	if err != nil {
		return false, ErrSQLResultEncoding
	}
	if !external {
		return true, nil
	}
	b.rowChars += utf8.RuneCount(data)
	excess := b.rowChars + previous + sqlPageOverhead(previous+1) - ExternalResultChars
	if excess <= 0 {
		return true, nil
	}
	if previous == 0 {
		return false, wideSQLColumns(fields, row, excess)
	}
	return false, nil
}

// Report positions only. Both names and values can contain arbitrary text.
type wideSQLRow string

func (e wideSQLRow) Error() string {
	return fmt.Sprintf("The first row exceeds the result limit of %d characters. Omit or shorten values in the SELECT list, starting with %s.", ExternalResultChars, string(e))
}

func wideSQLColumns(fields []pgconn.FieldDescription, row map[string]any, excess int) wideSQLRow {
	type column struct{ position, size int }
	columns := make([]column, len(fields))
	for i, f := range fields {
		data, _ := json.Marshal(row[f.Name])
		columns[i] = column{i + 1, utf8.RuneCount(data)}
	}
	slices.SortStableFunc(columns, func(a, b column) int { return b.size - a.size })
	var hints []string
	for _, c := range columns {
		hints = append(hints, "column "+strconv.Itoa(c.position))
		excess -= c.size
		if excess <= 0 || len(hints) == 3 {
			break
		}
	}
	return wideSQLRow(strings.Join(hints, ", "))
}
