package importer

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// processEnds is a tracer that lets no statement through any more once an import
// has been marked as complete for the nth time, as if the process had ended then.
type processEnds struct {
	after int

	mu    sync.Mutex
	seen  int
	ended bool
}

type completesImport struct{}

func (p *processEnds) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ended {
		stopped, cancel := context.WithCancel(ctx)
		cancel()
		return stopped
	}
	if strings.Contains(data.SQL, "SET import_pending_hash = NULL") {
		return context.WithValue(ctx, completesImport{}, true)
	}
	return ctx
}

func (p *processEnds) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(completesImport{}) == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen++
	p.ended = p.ended || p.seen == p.after
}

// An import is complete before its gear is settled. If the process ends between
// the two, settling can be made up for, for every part of the recording.
func TestSettleGearAfterProcessEnded(t *testing.T) {
	recording := func(gear string) []*model.ActivityData {
		legs := []*model.ActivityData{retryLeg(ivStart), retryLeg(ivStart.Add(time.Minute))}
		for _, leg := range legs {
			leg.SportType, leg.ImportGearIDs = "cycling", []string{gear}
		}
		return legs
	}
	// Each recording is imported by a service and resumed by the next one with
	// the same call, as after a restart.
	imports := map[string]func(ctx context.Context, e *ivEnv, svc *Service, gear string) (string, error){
		"single": func(ctx context.Context, e *ivEnv, svc *Service, gear string) (string, error) {
			data := recording(gear)[0]
			data.FileHash = "single"
			res, err := svc.ProcessActivity(ctx, e.user, data, nil, ImportMetadata{ConflictStrategy: StrategySkip})
			if err != nil || !res.ShouldPostProcess() {
				return "", err
			}
			return res.ActivityID, svc.PostProcess(ctx, e.user, res.ActivityID, data, "", "fit", "ride.fit", res.Origin())
		},
		"multisport": func(ctx context.Context, e *ivEnv, svc *Service, gear string) (string, error) {
			res, err := svc.ProcessMultisport(ctx, e.user, recording(gear), nil, "multi", "fit", "brick.fit", ImportMetadata{ConflictStrategy: StrategySkip})
			if err != nil {
				return "", err
			}
			return res.ParentID, nil
		},
	}
	for _, tt := range []struct {
		kind  string
		after int // the part after which the process ends, the whole recording is the last one
	}{{"single", 1}, {"multisport", 1}, {"multisport", 2}, {"multisport", 3}} {
		t.Run(fmt.Sprintf("%s, part %d", tt.kind, tt.after), func(t *testing.T) {
			usage := func(e *ivEnv, gear string) (s string) {
				if err := e.db.Pool.QueryRow(e.ctx, `SELECT row(total_distance_m, total_moving_time_s, total_time_s, total_activities)::text FROM gear WHERE id = $1`, gear).Scan(&s); err != nil {
					t.Fatal(err)
				}
				return s
			}
			setup := func() (*ivEnv, string) {
				e := newIVEnv(t)
				e.setSwitch(false)
				bike, err := e.db.CreateGear(e.ctx, e.user, &model.GearCreate{Name: "Test bike", Type: "bike"})
				if err != nil {
					t.Fatal(err)
				}
				return e, bike.ID
			}
			whole, bike := setup()
			if _, err := imports[tt.kind](dbaccount.As(t.Context(), whole.user), whole, whole.service(), bike); err != nil {
				t.Fatal(err)
			}
			want := usage(whole, bike)

			e, bike := setup()
			ctx := dbaccount.As(t.Context(), e.user)
			if _, err := imports[tt.kind](ctx, e, e.service(&processEnds{after: tt.after}), bike); err == nil {
				t.Fatal("the import did not notice that its process ended")
			}
			var id string
			var pending, unsettled, activities int
			read := func() {
				t.Helper()
				if err := e.db.Pool.QueryRow(e.ctx, `SELECT min(id::text) FILTER (WHERE parent_id IS NULL), count(import_pending_hash),
					count(*) FILTER (WHERE 'processing' = ANY(rule_unavailable_sources)), count(*) FROM activities WHERE user_id = $1`, e.user).Scan(&id, &pending, &unsettled, &activities); err != nil {
					t.Fatal(err)
				}
			}
			read()
			// The recording as a whole adds nothing to the totals of its parts.
			if complete := tt.kind == "multisport" && tt.after == 3; unsettled != 1 || (usage(e, bike) == want) != complete {
				t.Fatalf("%d unsettled, usage %s of %s", unsettled, usage(e, bike), want)
			}
			last := tt.kind == "single" || tt.after == 3
			if (pending == 0) != last {
				t.Fatalf("%d pending", pending)
			}
			next := e.service()
			if !last {
				if _, err := imports[tt.kind](ctx, e, next, bike); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 { // again after another interruption
				if err := next.SettleImportedGear(ctx, e.user, id); err != nil {
					t.Fatal(err)
				}
				read()
				if want := map[string]int{"single": 1, "multisport": 3}[tt.kind]; pending != 0 || unsettled != 0 || activities != want {
					t.Fatalf("%d pending, %d unsettled, %d activities", pending, unsettled, activities)
				}
				if got := usage(e, bike); got != want {
					t.Fatalf("usage = %s, want %s", got, want)
				}
			}

			// Another import took it up after it was found.
			e.exec(`UPDATE activities SET import_pending_hash = 'another file', rule_unavailable_sources = '{processing}' WHERE id = $1`, id)
			if err := e.db.RecoverImportGear(ctx, e.user, id); err != nil {
				t.Fatal(err)
			}
			if read(); unsettled != 1 || usage(e, bike) != want {
				t.Error("the gear of another import was settled")
			}
		})
	}
}
