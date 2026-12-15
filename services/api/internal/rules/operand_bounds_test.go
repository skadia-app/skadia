package rules

import "testing"

func TestBoundedActivityOperands(t *testing.T) {
	for _, tc := range []struct {
		field, op string
		value     any
		valid     bool
	}{
		{"local_start_hour", "eq", 0, true}, {"local_start_hour", "lt", 24, false},
		{"local_start_hour", "between", "1.5,23", false}, {"local_start_hour", "between", "0,23", true},
		{"moving_ratio", "between", "0,100.1", false}, {"moving_ratio", "gte", 12.5, true},
	} {
		c := Condition{Field: tc.field, Op: tc.op, Value: tc.value}
		if valid := normalizeOperand(fieldIndex[tc.field], &c) == ""; valid != tc.valid {
			t.Errorf("%+v valid=%v", tc, valid)
		}
	}
}
