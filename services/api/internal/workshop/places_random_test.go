package workshop

import (
	"testing"
)

// mountAccount records equipment with and without a layout of its own.
type mountAccount struct {
	t       *testing.T
	history []Operation
}
