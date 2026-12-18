package database

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestIsTransientPgError(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"ordinary error", errors.New("synthetic failure"), false},
		{"cancelled", context.Canceled, false},
		{"deadline", context.DeadlineExceeded, false},
		{"serialization", &pgconn.PgError{Code: "40001"}, true},
		{"deadlock", &pgconn.PgError{Code: "40P01"}, true},
		{"lock unavailable", &pgconn.PgError{Code: "55P03"}, true},
		{"wrapped transient", fmt.Errorf("statement: %w", &pgconn.PgError{Code: "40001"}), true},
		{"foreign key", &pgconn.PgError{Code: "23503"}, false},
		{"unique constraint", &pgconn.PgError{Code: "23505"}, false},
		{"undefined column", &pgconn.PgError{Code: "42703"}, false},
		{"syntax", &pgconn.PgError{Code: "42601"}, false},
		{"permission", &pgconn.PgError{Code: "42501"}, false},
		{"wrapped permanent", fmt.Errorf("statement: %w", &pgconn.PgError{Code: "42501"}), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := isTransientPgError(tt.err); got != tt.want {
				t.Errorf("isTransientPgError(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
