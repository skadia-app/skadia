package dataimport

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestLegacyFusionCollectsMappedChildrenAcrossArchiveOrder(t *testing.T) {
	pool := testdb.Open(t)
	ctx := t.Context()
	userID := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, display_name, timezone)
		VALUES ($1,$2,$3,'Fusion Test','UTC')`, userID, "fusion_"+userID, userID+"@example.com"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, userID); err != nil {
			t.Error(err)
		}
	})
	ids := NewIDMap(uuid.NewString(), userID)
	oldParent, oldBefore, oldAfter, oldUnrelated := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, oldID := range []string{oldParent, oldBefore, oldAfter, oldUnrelated} {
		if _, err := pool.Exec(ctx, `INSERT INTO activities (id,user_id,title,sport_type,started_at)
			VALUES ($1,$2,'Synthetic ride','cycling','2026-01-01T10:00:00Z')`, ids.Get(oldID), userID); err != nil {
			t.Fatal(err)
		}
	}
	unmappedParent := uuid.NewString()
	rows := []map[string]any{
		{"id": oldBefore, "parent_id": oldParent},
		{"id": oldParent, "fusion_sources": map[string]string{"gps": "fuse", "power": oldBefore}},
		{"id": oldAfter, "parent_id": oldParent},
		{"id": oldBefore, "parent_id": oldParent},        // Repeated rows remain harmless.
		{"id": uuid.NewString(), "parent_id": oldParent}, // Not successfully imported.
		{"id": oldUnrelated, "parent_id": unmappedParent},
		{"id": unmappedParent, "fusion_sources": map[string]string{"gps": "fuse"}},
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "data"), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "data", "activities.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	source := NewDirSource(root)
	want := []string{ids.Get(oldBefore) + "/gps", ids.Get(oldBefore) + "/power", ids.Get(oldAfter) + "/gps"}
	slices.Sort(want)
	for range 2 {
		if err := RunLegacyFusionMembershipsIfNeeded(ctx, pool, source, ids, userID, 300); err != nil {
			t.Fatal(err)
		}
		memberships, err := pool.Query(ctx, `SELECT merged_id::text,source_id::text,field_key
			FROM activity_fusion_memberships WHERE user_id=$1`, userID)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for memberships.Next() {
			var merged, child, field string
			if err := memberships.Scan(&merged, &child, &field); err != nil {
				memberships.Close()
				t.Fatal(err)
			}
			if merged != ids.Get(oldParent) {
				t.Errorf("unexpected merged activity %q", merged)
			}
			got = append(got, child+"/"+field)
		}
		memberships.Close()
		if err := memberships.Err(); err != nil {
			t.Fatal(err)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("memberships=%v, want %v", got, want)
		}
	}
}

func TestRemapLegacyFusionChildrenOnlyForFuseSources(t *testing.T) {
	ids := NewIDMap("source-user", "target-user")
	ids.Set("old-first", "new-first")
	ids.Set("old-second", "new-second")
	children := []string{"old-first", "unmapped", "old-second", "old-first"}
	for _, tc := range []struct {
		name    string
		sources map[string]string
		want    []string
	}{
		{"absent sources", nil, nil},
		{"empty sources", map[string]string{}, nil},
		{"direct IDs", map[string]string{"gps": "new-first", "power": "new-second"}, nil},
		{"unknown source", map[string]string{"gps": "not-imported"}, nil},
		{"empty source", map[string]string{"gps": ""}, nil},
		{"literal must match", map[string]string{"gps": "Fuse", "power": " fuse "}, nil},
		{"fuse", map[string]string{"gps": "fuse"}, []string{"new-first", "new-second", "new-first"}},
		{"mixed sources", map[string]string{"gps": "fuse", "power": "new-first"}, []string{"new-first", "new-second", "new-first"}},
		{"multiple fuse fields", map[string]string{"gps": "fuse", "power": "fuse"}, []string{"new-first", "new-second", "new-first"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := remapLegacyFusionChildren(tc.sources, children, ids)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("children=%v, want %v", got, tc.want)
			}
		})
	}
}
