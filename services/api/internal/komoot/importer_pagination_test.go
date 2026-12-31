package komoot

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
)

func TestRecordedTourPagination(t *testing.T) {
	pool := testdb.Open(t)
	user := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`, user, "rider-"+user[:8], user+"@example.com"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM activities WHERE user_id = $1`, user)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user)
	})
	if _, err := pool.Exec(t.Context(), `INSERT INTO activities (id, user_id, sport_type, started_at, komoot_tour_id)
		VALUES (gen_random_uuid(), $1, 'cycling', now(), 11), (gen_random_uuid(), $1, 'cycling', now(), 13)`, user); err != nil {
		t.Fatal(err)
	}
	transport := stubTransport(func(r *http.Request) (*http.Response, error) {
		page, err := strconv.Atoi(r.URL.Query().Get("page"))
		if err != nil {
			return nil, err
		}
		// A page of known tours lies between the newest and an unknown one.
		id := []string{"11", "13", "12"}[page]
		body := `{"_embedded":{"tours":[{"id":` + id + `,"type":"tour_recorded"}]},"page":{"totalPages":3}}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	changed, all := []int64{11, 12}, []int64{11, 13, 12}
	for name, tc := range map[string]struct {
		params KomootImportParams
		want   []int64
	}{
		"incremental": {KomootImportParams{}, changed},
		"skip":        {KomootImportParams{Options: importer.ImportOptions{ConflictStrategy: importer.StrategySkip}}, changed},
		"tour":        {KomootImportParams{TourIDs: []int64{12}}, all},
		"from":        {KomootImportParams{Options: importer.ImportOptions{DateFrom: new(time.Now())}}, all},
		"through":     {KomootImportParams{Options: importer.ImportOptions{DateUntil: new(time.Now())}}, all},
		"replace":     {KomootImportParams{Options: importer.ImportOptions{ConflictStrategy: importer.StrategyReplaceAll}}, all},
	} {
		tc.params.UserID, tc.params.DB = user, &database.DB{Pool: pool}
		i := ActivitiesImporter{Client: testTourClient(transport)}
		tours, err := i.listActivityTours(t.Context(), tc.params)
		ids := make([]int64, len(tours))
		for n, tour := range tours {
			ids[n] = tour.ID
		}
		if err != nil || !slices.Equal(ids, tc.want) {
			t.Errorf("%s: tours %v, error %v", name, ids, err)
		}
	}
}

// pagedTours answers with one tour per page, newest first. The tours have
// different days, so that none is taken for a duplicate of another.
func pagedTours(kind string, failing *string, downloads *[]string, ids ...string) stubTransport {
	return func(r *http.Request) (*http.Response, error) {
		answer := func(status int, body string) (*http.Response, error) {
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		if r.URL.Query().Has("page") {
			page, err := strconv.Atoi(r.URL.Query().Get("page"))
			if err != nil {
				return nil, err
			}
			if page >= len(ids) {
				return answer(http.StatusInternalServerError, "")
			}
			return answer(http.StatusOK, fmt.Sprintf(`{"_embedded":{"tours":[{"id":%s,"type":%q,"date":"2021-06-%02dT07:00:00Z","sport":"touringbicycle"}]},"page":{"totalPages":%d}}`,
				ids[page], kind, 20-page, len(ids)))
		}
		id := strings.TrimSuffix(path.Base(r.URL.Path), path.Ext(r.URL.Path))
		*downloads = append(*downloads, id)
		if id == *failing {
			return answer(http.StatusInternalServerError, "")
		}
		day := 20 - slices.Index(ids, id)
		return answer(http.StatusOK, strings.ReplaceAll(string(buildKomootMovingTimeTestGPX()), "2021-06-13", fmt.Sprintf("2021-06-%02d", day)))
	}
}

func TestNextSyncFetchesAFailedOlderTour(t *testing.T) {
	ctx, p := strictTourImport(t, importer.StrategyEnrichMissing)
	failing := "92"
	var downloads []string
	client := testTourClient(pagedTours("tour_recorded", &failing, &downloads, "91", "93", "92"))
	first, err := (&ActivitiesImporter{Client: client}).Import(ctx, p)
	if err != nil || first.Imported != 2 || len(first.Errors) != 1 {
		t.Fatalf("first run: %+v %v", first, err)
	}
	failing, downloads = "", nil
	second, err := (&ActivitiesImporter{Client: client}).Import(ctx, p)
	if err != nil || second.Imported != 1 || len(second.Errors) != 0 {
		t.Fatalf("second run: %+v %v", second, err)
	}
	// The newest page is read again, the known tour behind it is not.
	if slices.Contains(downloads, "93") || !slices.Contains(downloads, "92") {
		t.Errorf("second run downloaded %v", downloads)
	}
}

func TestNextSyncFetchesOnlyTheUnfinishedTour(t *testing.T) {
	ctx, p := strictTourImport(t, importer.StrategyEnrichMissing)
	var failing string
	var downloads []string
	client := testTourClient(pagedTours("tour_recorded", &failing, &downloads, "91", "93", "92"))
	first, err := (&ActivitiesImporter{Client: client}).Import(ctx, p)
	if err != nil || first.Imported != 3 {
		t.Fatalf("first run: %+v %v", first, err)
	}
	if _, err := p.DB.Pool.Exec(ctx, `UPDATE activities SET import_pending_hash = file_hash
		WHERE user_id = $1 AND komoot_tour_id = 92`, p.UserID); err != nil {
		t.Fatal(err)
	}
	downloads = nil
	second, err := (&ActivitiesImporter{Client: client}).Import(ctx, p)
	if err != nil || len(second.Errors) != 0 {
		t.Fatalf("second run: %+v %v", second, err)
	}
	if slices.Contains(downloads, "93") || !slices.Contains(downloads, "92") {
		t.Errorf("second run downloaded %v", downloads)
	}
	var pending int
	if err := p.DB.Pool.QueryRow(ctx, `SELECT count(*) FROM activities
		WHERE user_id = $1 AND import_pending_hash IS NOT NULL`, p.UserID).Scan(&pending); err != nil || pending != 0 {
		t.Errorf("unfinished imports = %d, %v", pending, err)
	}
}

func TestListedToursAreImportedWhenALaterPageFails(t *testing.T) {
	for kind, run := range map[string]func(*Client, context.Context, KomootImportParams) (*KomootImportResult, error){
		"tour_recorded": func(c *Client, ctx context.Context, p KomootImportParams) (*KomootImportResult, error) {
			return (&ActivitiesImporter{Client: c}).Import(ctx, p)
		},
		"tour_planned": func(c *Client, ctx context.Context, p KomootImportParams) (*KomootImportResult, error) {
			return (&RoutesImporter{Client: c}).Import(ctx, p)
		},
	} {
		t.Run(kind, func(t *testing.T) {
			ctx, p := strictTourImport(t, importer.StrategyEnrichMissing)
			var failing string
			var downloads []string
			pages := pagedTours(kind, &failing, &downloads, "91", "93")
			client := testTourClient(func(r *http.Request) (*http.Response, error) {
				if r.URL.Query().Get("page") == "1" {
					return &http.Response{StatusCode: http.StatusInternalServerError, Body: http.NoBody}, nil
				}
				return pages(r)
			})
			result, err := run(client, ctx, p)
			if err == nil || !strings.Contains(err.Error(), "list tours") || result.Imported != 1 {
				t.Fatalf("result %+v, error %v", result, err)
			}
		})
	}
}
