package database

import (
	"fmt"
	"strings"
)

type setBuilder struct {
	sets  []string
	args  []any
	idx   int
	onSet func(string, any)
	// keeps leaves out an assignment, so the column stays as stored.
	keeps func(string, any) bool
}

func newSetBuilder(startIdx int) *setBuilder {
	return &setBuilder{idx: startIdx}
}

// Set adds a "col = $N" assignment. col MUST be a compile-time constant column
// name — never pass user-controlled input here, as it is interpolated directly
// into the SQL string without further validation.
func (b *setBuilder) Set(col string, val any) {
	if b.keeps != nil && b.keeps(col, val) {
		return
	}
	if b.onSet != nil {
		b.onSet(col, val)
	}
	b.sets = append(b.sets, fmt.Sprintf("%s = $%d", col, b.idx))
	b.args = append(b.args, val)
	b.idx++
}

// SetIfNull adds an assignment that only fills a column without a value. As it
// never replaces or clears one, onSet does not see it. The rules for col are
// those of Set.
func (b *setBuilder) SetIfNull(col string, val any) {
	b.sets = append(b.sets, fmt.Sprintf("%s = COALESCE(%s, $%d)", col, col, b.idx))
	b.args = append(b.args, val)
	b.idx++
}

func (b *setBuilder) SetExpr(expr string, vals ...any) {
	b.sets = append(b.sets, expr) // for complex expressions or literals
	b.args = append(b.args, vals...)
	// caller manages $N placeholders in expr
}

func (b *setBuilder) HasSets() bool  { return len(b.sets) > 0 }
func (b *setBuilder) Clause() string { return strings.Join(b.sets, ", ") }
func (b *setBuilder) Args() []any    { return b.args }
func (b *setBuilder) NextIdx() int   { return b.idx }
