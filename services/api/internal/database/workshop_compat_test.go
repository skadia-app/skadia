package database

import (
	"testing"
)

func (f takeoverFixture) sources(t *testing.T) map[string]int {
	t.Helper()
	rows, err := f.db.Pool.Query(t.Context(), `SELECT kind||'/'||source FROM workshop_operations WHERE user_id=$1`, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		out[k]++
	}
	return out
}
