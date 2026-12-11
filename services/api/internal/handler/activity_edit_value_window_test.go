package handler

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// valueFileState is what an edit and a reprocess write to the value
// decision rows of an activity: the file values with their origin and the
// decision.
type valueFileState map[string]string

func (f sportFlowFixture) valueFileState(t *testing.T, activityID string) valueFileState {
	t.Helper()
	rows, err := f.pool.Query(context.Background(), `
		SELECT metric,
		       COALESCE(round(file_value::numeric, 3)::text, '-'),
		       COALESCE(round(file_loss_value::numeric, 3)::text, '-'),
		       COALESCE(file_origin, '-'),
		       COALESCE(source, '-'), COALESCE(origin, '-')
		FROM activity_value_decisions WHERE activity_id = $1`, activityID)
	if err != nil {
		t.Fatalf("read value decisions: %v", err)
	}
	defer rows.Close()
	s := valueFileState{}
	for rows.Next() {
		var metric, value, loss, origin, source, decisionOrigin string
		if err := rows.Scan(&metric, &value, &loss, &origin, &source, &decisionOrigin); err != nil {
			t.Fatalf("scan value decision: %v", err)
		}
		s[metric] = fmt.Sprintf("file %s/%s origin %s decision %s/%s", value, loss, origin, source, decisionOrigin)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read value decisions: %v", err)
	}
	return s
}

// A trim or split stores the window's governed totals as file values with
// origin edited through the value decision write path. A reprocess replays
// the window and stores the same file values with the same origins, so it
// changes nothing; a user decision survives the edit and the reprocess.
func TestReprocessAfterEditKeepsWindowFileValues(t *testing.T) {
	f := newEditWindowFixture(t)
	from, to := editWindowBase.Add(5*time.Minute), editWindowBase.Add(15*time.Minute)
	for _, tc := range []struct {
		name string
		// edited lists the metrics whose file value the edit derives from
		// the window. Part 1 of the split starts at the recording's first
		// point, which carries no cumulative distance in this GPX; its
		// distance runs from the first window point that has one.
		edited []string
		edit   func(id string)
	}{
		{"trim", []string{"distance", "moving_time"}, func(id string) {
			f.postEdit(t, "trim", id, map[string]string{"trim_start": from.Format(time.RFC3339), "trim_end": to.Format(time.RFC3339)})
		}},
		{"split", []string{"distance", "moving_time"}, func(id string) {
			f.postEdit(t, "split", id, map[string]string{"split_at": to.Format(time.RFC3339)})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := f.importedFile(t, "gpx", buildEditWindowGPX(0))
			// The user keeps the imported distance: a decision the edit and
			// the reprocess must not drop.
			if _, err := f.h.DB.ApplyActivityTotals(context.Background(), id, database.TotalsOptions{
				UserDecision: &database.UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceFile},
			}); err != nil {
				t.Fatalf("user decision: %v", err)
			}
			tc.edit(id)
			edited := f.valueFileState(t, id)
			for _, m := range tc.edited {
				if want := "origin edited"; !strings.Contains(edited[m], want) {
					t.Fatalf("after the %s: %s = %q, want %s (rows %v)", tc.name, m, edited[m], want, edited)
				}
			}
			if want := "decision file/user"; !strings.Contains(edited["distance"], want) {
				t.Fatalf("after the %s: distance = %q, want the user's decision kept", tc.name, edited["distance"])
			}
			f.reprocess(t, id, "metrics")
			if got := f.valueFileState(t, id); fmt.Sprint(got) != fmt.Sprint(edited) {
				t.Errorf("reprocess changed the value rows of the edited activity:\n edited %v\n got    %v", edited, got)
			}
		})
	}
}
