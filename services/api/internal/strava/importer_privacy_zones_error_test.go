package strava

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

type zoneStoreFailureImporter struct {
	fail func(context.Context) error
}

func (*zoneStoreFailureImporter) Name() string        { return "privacy_zones" }
func (*zoneStoreFailureImporter) Description() string { return "privacy zones" }
func (*zoneStoreFailureImporter) Priority() int       { return 25 }
func (*zoneStoreFailureImporter) Detect(ExportSource) (bool, int, error) {
	return true, 1, nil
}
func (p *zoneStoreFailureImporter) Import(ctx context.Context, _ ImportParams) (*ImportResult, error) {
	return &ImportResult{}, p.fail(ctx)
}

func TestPrivacyZoneStoreErrorPreservesCancellation(t *testing.T) {
	for _, step := range []string{"import", "recompute"} {
		for _, tc := range []struct {
			name, reason, logReason string
			err, contextErr         error
			want                    error
		}{
			{"wrapped canceled", "canceled", "canceled", fmt.Errorf("synthetic driver detail: %w", context.Canceled), nil, context.Canceled},
			{"wrapped deadline", "timeout", "timeout", fmt.Errorf("synthetic driver detail: %w", context.DeadlineExceeded), nil, context.DeadlineExceeded},
			{"driver joined canceled", "canceled", "canceled", errors.Join(&pgconn.PgError{Code: "57014", Message: "synthetic driver detail"}, context.Canceled), nil, context.Canceled},
			{"context canceled", "canceled", "canceled", &pgconn.PgError{Code: "57014", Message: "synthetic driver detail"}, context.Canceled, context.Canceled},
			{"context deadline", "timeout", "timeout", &pgconn.PgError{Code: "57014", Message: "synthetic driver detail"}, context.DeadlineExceeded, context.DeadlineExceeded},
			{"database failure", "database error", "database error (SQLSTATE 23514)", &pgconn.PgError{Code: "23514", Message: "synthetic driver detail"}, nil, nil},
			{"SQLSTATE alone", "database error", "database error (SQLSTATE 57014)", &pgconn.PgError{Code: "57014", Message: "synthetic driver detail"}, nil, nil},
		} {
			t.Run(step+"/"+tc.name, func(t *testing.T) {
				logs := captureStructuredLogs(t)
				reg := NewRegistry()
				reg.Register(&zoneStoreFailureImporter{fail: func(ctx context.Context) error {
					switch tc.contextErr {
					case context.Canceled:
						child, cancel := context.WithCancel(ctx)
						cancel()
						ctx = child
					case context.DeadlineExceeded:
						child, cancel := context.WithDeadline(ctx, time.Unix(0, 0))
						defer cancel()
						ctx = child
					}
					return zoneStoreError(ctx, "synthetic-job", step, tc.err)
				}})
				probe := &zoneImportActivityProbe{}
				reg.Register(probe)
				report, err := reg.RunModules(t.Context(), []string{"privacy_zones", "activities"}, ImportParams{Source: memorySource{}})
				diagnostics := report.Errors
				if !errors.Is(err, importutil.ErrFatalImport) || probe.called {
					t.Fatalf("fatal privacy failure did not stop modules: err=%v activities=%v", err, probe.called)
				}
				if tc.want != nil {
					if !errors.Is(err, tc.want) {
						t.Fatalf("lost canonical cancellation: %v", err)
					}
				} else if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("database failure became cancellation: %v", err)
				}
				if len(diagnostics) != 1 || diagnostics[0] != "privacy_zones: "+tc.reason || err.Error() != "privacy_zones: "+tc.reason {
					t.Fatalf("diagnostics=%v err=%v", diagnostics, err)
				}
				records := logs.snapshot()
				if len(records) != 1 || records[0].msg != "strava privacy zones: database step failed" || records[0].attrs["reason"] != tc.logReason {
					t.Fatalf("zone failure logs = %#v", records)
				}
				assertLogsFreeOf(t, records, []string{"error", "path", "filename"}, []string{"synthetic driver detail"})
				if strings.Contains(strings.Join(diagnostics, " ")+err.Error(), "SQLSTATE") {
					t.Fatal("operator SQLSTATE reached the public diagnostic")
				}
			})
		}
	}
}
