package geodata

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestAreaRequests_AdminListPages(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	user := requestTestUser(t, tx, false)
	gone := requestTestUser(t, tx, false)
	admin := requestTestUser(t, tx, true)
	regions := requestableRegions(t, 6)

	var pending, decided []string
	for i := range 3 {
		pending = append(pending, mustCreateRequest(t, tx, catalogRequest(user, regions[i])).ID)
	}
	for i := range 3 {
		r := mustCreateRequest(t, tx, catalogRequest(gone, regions[3+i]))
		if _, err := DeclineAreaRequest(ctx, tx, r.ID, admin, ""); err != nil {
			t.Fatal(err)
		}
		decided = append(decided, r.ID)
	}
	// Distinct times (one transaction has one now()): pending oldest first,
	// decided newest decision first.
	for i, id := range pending {
		if _, err := tx.Exec(ctx, `UPDATE geo_area_requests SET created_at = now() - make_interval(hours => $2)
			WHERE id = $1::uuid`, id, 10-i); err != nil {
			t.Fatal(err)
		}
	}
	for i, id := range decided {
		if _, err := tx.Exec(ctx, `UPDATE geo_area_requests SET decided_at = now() - make_interval(mins => $2)
			WHERE id = $1::uuid`, id, i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET deleted_at = now() WHERE id = $1`, gone); err != nil {
		t.Fatal(err)
	}

	mine := map[string]bool{}
	for _, id := range append(slices.Clone(pending), decided...) {
		mine[id] = true
	}
	var (
		got    []string
		cursor string
		pages  int
	)
	for {
		page, next, err := ListAreaRequests(ctx, tx, AreaRequestListOptions{Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		if len(page) > 2 {
			t.Fatalf("page of %d with limit 2", len(page))
		}
		pages++
		for _, r := range page {
			if !mine[r.ID] {
				continue
			}
			got = append(got, r.ID)
			if r.Requester.Deleted != (r.UserID == gone) {
				t.Fatalf("requester deleted = %v for %s", r.Requester.Deleted, r.Requester.Username)
			}
		}
		if next == "" {
			break
		}
		if pages > 100 {
			t.Fatal("the cursor does not advance")
		}
		cursor = next
	}
	want := append(slices.Clone(pending), decided...)
	if !slices.Equal(got, want) {
		t.Fatalf("paged order = %v, want %v", got, want)
	}

	// The status filter pages on its own.
	page, next, err := ListAreaRequests(ctx, tx, AreaRequestListOptions{Status: RequestDeclined, Limit: 1})
	if err != nil || len(page) != 1 || next == "" {
		t.Fatalf("first declined page = %+v, %q, %v", page, next, err)
	}
	for _, bad := range []string{"x", "eyJnIjo3fQ", "eyJnIjowLCJ0IjoiMjAyNi0wMS0wMVQwMDowMDowMFoiLCJpZCI6Im5vIn0"} {
		if _, _, err := ListAreaRequests(ctx, tx, AreaRequestListOptions{Cursor: bad}); !errors.Is(err, ErrRequestCursor) {
			t.Fatalf("cursor %q: %v", bad, err)
		}
	}
}
