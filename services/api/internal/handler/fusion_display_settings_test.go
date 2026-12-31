package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// The merged activity shows no more than any of its sources, whichever of
// them supplies the metadata.
func TestApplyFusionDisplaySettings(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := t.Context()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	type source struct {
		visibility                                      string
		hideMap, virtual, excludeHeatmap, excludeTotals bool
		data                                            map[string]any
	}
	open := source{visibility: "public"}
	for name, tt := range map[string]struct {
		first, second source
		sport         *FusionSportSelection
		want          string
	}{
		"nothing limited": {first: open, second: open, want: `["public", false, {}, false, false]`},
		"second is stricter": {
			first:  open,
			second: source{visibility: "instanz", hideMap: true, excludeHeatmap: true, excludeTotals: true, data: map[string]any{"power": false}},
			want:   `["instanz", true, {"power": false}, true, true]`,
		},
		"each limits something else": {
			first:  source{visibility: "federation", data: map[string]any{"heart_rate": false, "power": true}},
			second: source{visibility: "bekannte", hideMap: true, data: map[string]any{"heart_rate": true, "power": false}},
			want:   `["bekannte", true, {"power": false, "heart_rate": false}, false, false]`,
		},
		"unknown visibility":    {first: open, second: source{visibility: "other"}, want: `["private", false, {}, false, false]`},
		"virtual second source": {first: open, second: source{visibility: "public", virtual: true}, want: `["public", false, {}, false, false]`},
		"virtual metadata source": {
			first: source{visibility: "public", virtual: true}, second: open,
			want: `["public", false, {}, true, false]`,
		},
		"virtual metadata source, sport chosen": {
			first: source{visibility: "public", virtual: true}, second: open,
			sport: &FusionSportSelection{SportType: "cycling"}, want: `["public", false, {}, true, false]`,
		},
		"excluded real source": {
			first: open, second: source{visibility: "public", excludeHeatmap: true},
			want: `["public", false, {}, true, false]`,
		},
		"excluded real source, sport chosen": {
			first: source{visibility: "public", virtual: true}, second: source{visibility: "public", excludeHeatmap: true},
			sport: &FusionSportSelection{SportType: "cycling"}, want: `["public", false, {}, true, false]`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			ids := make([]string, 0, 2)
			for _, s := range []source{tt.first, tt.second} {
				id := insertMinimalActivity(t, db, userID)
				if s.data == nil {
					s.data = map[string]any{}
				}
				if _, err := pool.Exec(ctx, `
					UPDATE activities SET visibility = $2, hide_map = $3, is_virtual = $4,
					       exclude_from_heatmap = $5, exclude_from_totals = $6, data_visibility = $7, manual_fields = $8, is_commute = $9
					WHERE id = $1`, id, s.visibility, s.hideMap, s.virtual, s.excludeHeatmap, s.excludeTotals, s.data,
					[][]string{{"exclude_from_totals", "hide_map"}, {"hide_map", "is_commute", "unknown_visibility"}}[len(ids)], len(ids) == 0); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, id)
			}
			metadataSource, err := db.GetActivity(ctx, ids[0])
			if err != nil {
				t.Fatal(err)
			}
			group := mergeTestGroup(t, db, userID, []string{insertMinimalActivity(t, db, userID), insertMinimalActivity(t, db, userID)})
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx) //nolint:errcheck
			merged, err := createMergedActivity(ctx, tx, metadataSource)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := applyFusionSportSelection(ctx, tx, db, userID, merged.ID, tt.sport, group); err != nil {
				t.Fatal(err)
			}
			if err := applyFusionDisplaySettings(ctx, tx, merged.ID, ids); err != nil {
				t.Fatal(err)
			}
			if err := database.CarryManualFieldsTx(ctx, tx, userID, merged.ID, ids); err != nil {
				t.Fatal(err)
			}
			var got string
			if err := tx.QueryRow(ctx, `
				SELECT jsonb_build_array(visibility, hide_map, data_visibility, exclude_from_heatmap, exclude_from_totals)::text
				FROM activities WHERE id = $1`, merged.ID).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("settings = %s, want %s", got, tt.want)
			}
			// What the user set by hand in a source whose value the result has,
			// and the chosen sport.
			manual := []string{"hide_map", "unknown_visibility"}
			if !tt.second.excludeTotals {
				manual = append(manual, "exclude_from_totals")
			}
			if tt.sport != nil {
				manual = append(manual, "is_electric", "is_indoor")
			}
			slices.Sort(manual)
			var marked []string
			if err := tx.QueryRow(ctx, `SELECT manual_fields FROM activities WHERE id = $1`, merged.ID).Scan(&marked); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(marked, manual) {
				t.Errorf("set by hand = %v, want %v", marked, manual)
			}
		})
	}
}

// The streams of a multisport source come from its legs, so the settings of a
// leg count as well.
func TestFusionMerge_KeepsStrictestDisplaySettings(t *testing.T) {
	for _, multisport := range []bool{false, true} {
		t.Run(fmt.Sprintf("multisport %t", multisport), func(t *testing.T) {
			testFusionMergeStrictest(t, multisport)
		})
	}
}

func testFusionMergeStrictest(t *testing.T, multisport bool) {
	pool := fusionTestPool(t)
	ctx := t.Context()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	a := insertMinimalActivity(t, db, userID)
	b := insertMinimalActivity(t, db, userID)
	// The richer recording supplies the metadata, the other one is limited.
	if _, err := pool.Exec(ctx, `UPDATE activities SET visibility = 'public', title = 'Synthetic', exclude_from_records = true, exclude_from_places = true, avg_heart_rate = 120, max_heart_rate = 150 WHERE id = $1`, a); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activities SET visibility = 'private', hide_map = true, data_visibility = '{"power": false}', exclude_from_heatmap = true, exclude_from_gear = true, exclude_from_load = true WHERE id = $1`, b); err != nil {
		t.Fatal(err)
	}
	if multisport {
		// Turn b into the leg of an unlimited container.
		container := insertMinimalActivity(t, db, userID)
		if _, err := pool.Exec(ctx, `UPDATE activities SET sport_type = 'multisport', visibility = 'public' WHERE id = $1`, container); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE activities SET parent_id = $2 WHERE id = $1`, b, container); err != nil {
			t.Fatal(err)
		}
		b = container
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge",
		strings.NewReader(fmt.Sprintf(`{"group_id":%q,"sources":[%q,%q],"field_map":{"gps":%q}}`, mergeTestGroup(t, db, userID, []string{a, b}), a, b, a)))
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	(&Handler{DB: db}).FusionMerge(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("FusionMerge = %d, body: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := pool.QueryRow(ctx, `
		SELECT jsonb_build_array(title, visibility, hide_map, data_visibility,
		       exclude_from_totals, exclude_from_load, exclude_from_records, exclude_from_segments,
		       exclude_from_places, exclude_from_heatmap, exclude_from_gear)::text
		FROM activities WHERE id = $1`, resp.ID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := `["Synthetic", "private", true, {"power": false}, false, true, true, false, true, true, true]`; got != want {
		t.Errorf("merged settings = %s, want %s", got, want)
	}
}

// The tags of the sources can still set a flag of the merged activity. It
// counts as set by hand if a source has the same value set by hand.
func TestFusionMerge_TagsDecideWhatWasSetByHand(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := t.Context()
	db := &database.DB{Pool: pool}
	userID := insertTestUser(t, pool)
	ruleSafetyTag(t, pool, userID, "Pendeln", true)
	const merge, source = `"tags_merge":true`, `"tags_source":"%[1]s"`
	for name, tt := range map[string]struct {
		tags           string
		metadataByHand bool // Otherwise the commute of the other source.
		commute        bool
		want           []string
	}{
		"merged tags":               {merge, false, true, []string{"is_commute"}},
		"tags of the other source":  {source, false, true, []string{"is_commute"}},
		"tags of the metadata":      {`"tags_merge":false`, false, false, []string{}},
		"merged over a set value":   {merge, true, true, []string{}},
		"other tags over set value": {source, true, true, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			metadata, other := insertMinimalActivity(t, db, userID), insertMinimalActivity(t, db, userID)
			for id, set := range map[string]string{
				metadata: `title = 'Synthetic', avg_heart_rate = 120, max_heart_rate = 150`,
				other:    `is_commute = true`,
			} {
				if _, err := pool.Exec(ctx, `UPDATE activities SET `+set+`, manual_fields = CASE WHEN $2 THEN '{is_commute}'::text[] ELSE '{}' END WHERE id = $1`,
					id, tt.metadataByHand == (id == metadata)); err != nil {
					t.Fatal(err)
				}
			}
			tags := tt.tags
			if tags == source {
				tags = fmt.Sprintf(source, other)
			}
			body := fmt.Sprintf(`{"group_id":%q,"sources":[%q,%q],"field_map":{"gps":%q},%s}`,
				mergeTestGroup(t, db, userID, []string{metadata, other}), metadata, other, metadata, tags)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(body))
			rr := httptest.NewRecorder()
			(&Handler{DB: db}).FusionMerge(rr, req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID)))
			var resp struct {
				ID string `json:"id"`
			}
			if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil || rr.Code != http.StatusCreated {
				t.Fatalf("FusionMerge = %d, %v", rr.Code, err)
			}
			var commute bool
			var manual []string
			if err := pool.QueryRow(ctx, `SELECT is_commute, manual_fields FROM activities WHERE id = $1`, resp.ID).Scan(&commute, &manual); err != nil {
				t.Fatal(err)
			}
			if commute != tt.commute || !slices.Equal(manual, tt.want) {
				t.Errorf("commute %t, set by hand %v, want %t and %v", commute, manual, tt.commute, tt.want)
			}
		})
	}
}
