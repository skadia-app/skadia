package auth

import (
	"strings"
	"testing"
)

func TestValidatePasswordLengthAcceptsBounds(t *testing.T) {
	for _, n := range []int{PasswordMinLen, 32, PasswordMaxLen} {
		if errKey := ValidatePasswordLength(strings.Repeat("x", n)); errKey != "" {
			t.Errorf("length %d: unexpected validation error %q", n, errKey)
		}
	}
}
