package database

import (
	"slices"
	"testing"
)

func TestSQLColumnNames(t *testing.T) {
	got := sqlColumnNames("\n\tfirst, second,\n\tthird")
	if want := []string{"first", "second", "third"}; !slices.Equal(got, want) {
		t.Errorf("sqlColumnNames = %q, want %q", got, want)
	}
}

func TestSQLParameters(t *testing.T) {
	if got, want := sqlParameters(3, 3), "$3, $4, $5"; got != want {
		t.Errorf("sqlParameters(3, 3) = %q, want %q", got, want)
	}
}
