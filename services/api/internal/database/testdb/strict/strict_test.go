package strict

import (
	"errors"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// Capture the one expected cleanup failure without suppressing any other.
type missingIdentityProbe struct {
	testing.TB
	failed bool
}

func (p *missingIdentityProbe) Errorf(format string, args ...any) {
	if format == "database identity checks: %v" && !p.failed {
		p.failed = true
		return
	}
	p.TB.Errorf(format, args...)
}

func TestUnmarkedWorkFails(t *testing.T) {
	p := &missingIdentityProbe{TB: t}
	t.Cleanup(func() {
		if !p.failed {
			t.Error("missing identity was not reported on cleanup")
		}
	})
	pool, sw := Open(p)
	if _, err := pool.Exec(t.Context(), "SELECT 1"); !errors.Is(err, dbaccount.ErrMissing) || sw.Reports() != 1 {
		t.Fatalf("%v %v", err, sw.ReportCounts())
	}
}
