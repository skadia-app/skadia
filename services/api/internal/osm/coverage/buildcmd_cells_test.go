package coverage

import (
	"slices"
	"testing"
)

func TestOnlyCells(t *testing.T) {
	ids := []uint32{10, 20, 30}
	if got := onlyCells(ids, nil); !slices.Equal(got, ids) {
		t.Fatalf("nil list: %v", got)
	}
	if got := onlyCells(ids, []uint32{30, 10, 99}); !slices.Equal(got, []uint32{10, 30}) {
		t.Fatalf("list: %v", got)
	}
	if got := onlyCells(ids, []uint32{}); len(got) != 0 {
		t.Fatalf("empty list: %v", got)
	}
}
