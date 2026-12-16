package handler

import (
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestFusionMergeTagChoices(t *testing.T) {
	pool := fusionTestPool(t)
	user := insertTestUser(t, pool)
	h := newTestHandler(t, pool)
	meta := insertMinimalActivity(t, h.DB, user)
	other := insertMinimalActivity(t, h.DB, user)
	for _, tc := range []struct {
		name   string
		source *string
		union  bool
		want   []string
	}{
		{"default", nil, false, []string{"alpha"}},
		{"selected", &other, false, []string{"beta"}},
		{"union", nil, true, []string{"alpha", "beta"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx) //nolint:errcheck
			for id, name := range map[string]string{meta: "alpha", other: "beta"} {
				if _, err := tx.Exec(ctx, `
					WITH tag AS (
						INSERT INTO tags (user_id, name, color, activity_count)
						VALUES ($1, $2, '#ffffff', 1) RETURNING id
					)
					INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
					SELECT $3, id, 'test' FROM tag`, user, name, id); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, `UPDATE activities SET tags = ARRAY[$2::text] WHERE id = $1`, id, name); err != nil {
					t.Fatal(err)
				}
			}
			merged, err := createMergedActivity(ctx, tx, &model.Activity{ID: meta})
			if err != nil {
				t.Fatal(err)
			}
			warnings, err := h.applyFusionSelections(ctx, tx, fusionFinalizeParams{
				merged: merged, metadataSourceID: meta, allSourceIDs: []string{meta, other},
				tagsSource: tc.source, tagsMerge: tc.union,
			})
			if err != nil || len(warnings) != 0 {
				t.Fatalf("applying tags returned %v, %v", warnings, err)
			}
			var cached, linked []string
			var countsOK bool
			if err := tx.QueryRow(ctx, `
				SELECT a.tags, array_agg(t.name ORDER BY t.name), bool_and(t.activity_count = 2)
				FROM activities a JOIN activity_tags atg ON atg.activity_id = a.id
				JOIN tags t ON t.id = atg.tag_id WHERE a.id = $1 GROUP BY a.id`,
				merged.ID).Scan(&cached, &linked, &countsOK); err != nil {
				t.Fatal(err)
			}
			slices.Sort(cached)
			if !countsOK || !slices.Equal(cached, tc.want) || !slices.Equal(linked, tc.want) {
				t.Fatalf("cached %v, linked %v, counts correct %t, want %v", cached, linked, countsOK, tc.want)
			}
		})
	}
}
