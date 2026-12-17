package osm

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestRetryRegionMerge(t *testing.T) {
	corruption := fmt.Errorf("merge: %w", &pgconn.PgError{Code: "XX001", Message: "synthetic corruption"})
	otherError := errors.New("synthetic merge failure")
	repairError := errors.New("synthetic repair failure")
	for _, tc := range []struct {
		name      string
		attempts  []error
		schema    string
		table     string
		repairErr error
		wantErr   error
		wantCalls []string
	}{
		{name: "first merge succeeds", attempts: []error{nil}, wantCalls: []string{"merge"}},
		{name: "ordinary failure", attempts: []error{otherError}, wantErr: otherError, wantCalls: []string{"merge"}},
		{name: "cancelled merge", attempts: []error{context.Canceled}, wantErr: context.Canceled, wantCalls: []string{"merge"}},
		{name: "unknown relation", attempts: []error{corruption}, wantErr: corruption, wantCalls: []string{"merge", "identify"}},
		{name: "staging relation", attempts: []error{corruption}, schema: "staging_area", table: "osm_ways", wantErr: corruption, wantCalls: []string{"merge", "identify"}},
		{name: "unknown schema", attempts: []error{corruption}, table: "osm_ways", wantErr: corruption, wantCalls: []string{"merge", "identify"}},
		{name: "repair failure preserves merge error", attempts: []error{corruption}, schema: "public", table: "osm_ways", repairErr: repairError, wantErr: corruption, wantCalls: []string{"merge", "identify", "repair"}},
		{name: "successful retry", attempts: []error{corruption, nil}, schema: "public", table: "osm_ways", wantCalls: []string{"merge", "identify", "repair", "merge"}},
		{name: "retry corruption stops after two attempts", attempts: []error{corruption, corruption}, schema: "public", table: "osm_ways", wantErr: corruption, wantCalls: []string{"merge", "identify", "repair", "merge"}},
		{name: "retry reports latest error", attempts: []error{corruption, otherError}, schema: "public", table: "osm_ways", wantErr: otherError, wantCalls: []string{"merge", "identify", "repair", "merge"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			attempt := 0
			got := retryRegionMerge("area", func() error {
				calls = append(calls, "merge")
				if attempt >= len(tc.attempts) {
					t.Fatal("unexpected merge attempt")
				}
				err := tc.attempts[attempt]
				attempt++
				return err
			}, func(err error) (string, string) {
				calls = append(calls, "identify")
				if err != corruption {
					t.Fatalf("identified error=%v, want %v", err, corruption)
				}
				return tc.schema, tc.table
			}, func(table string) (int, int, error) {
				calls = append(calls, "repair")
				if table != "osm_ways" {
					t.Fatalf("repair table=%q", table)
				}
				return 10, 9, tc.repairErr
			})
			if got != tc.wantErr || !reflect.DeepEqual(calls, tc.wantCalls) {
				t.Fatalf("err=%v, calls=%v; want err=%v, calls=%v", got, calls, tc.wantErr, tc.wantCalls)
			}
		})
	}
}
