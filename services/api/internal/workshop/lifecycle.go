package workshop

import (
	"cmp"
	"time"
)

func compareBoundary(a time.Time, i int64, b time.Time, j int64) int {
	return cmp.Or(a.Compare(b), cmp.Compare(i, j))
}
