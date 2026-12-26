package komoot

import (
	"context"
	"io"
	"net/http"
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
		VALUES (gen_random_uuid(), $1, 'cycling', now(), 11)`, user); err != nil {
		t.Fatal(err)
	}
	transport := stubTransport(func(r *http.Request) (*http.Response, error) {
		id := "11"
		if r.URL.Query().Get("page") == "1" {
			id = "12"
		}
		body := `{"_embedded":{"tours":[{"id":` + id + `,"type":"tour_recorded"}]},"page":{"totalPages":2}}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	for name, tc := range map[string]struct {
		params KomootImportParams
		want   int
	}{
		"incremental": {KomootImportParams{}, 1},
		"skip":        {KomootImportParams{Options: importer.ImportOptions{ConflictStrategy: importer.StrategySkip}}, 1},
		"tour":        {KomootImportParams{TourIDs: []int64{12}}, 2},
		"from":        {KomootImportParams{Options: importer.ImportOptions{DateFrom: new(time.Now())}}, 2},
		"through":     {KomootImportParams{Options: importer.ImportOptions{DateUntil: new(time.Now())}}, 2},
		"replace":     {KomootImportParams{Options: importer.ImportOptions{ConflictStrategy: importer.StrategyReplaceAll}}, 2},
	} {
		tc.params.UserID, tc.params.DB = user, &database.DB{Pool: pool}
		i := ActivitiesImporter{Client: &Client{http: &http.Client{Transport: transport}, auth: &basicAuth{}}}
		tours, err := i.listActivityTours(t.Context(), tc.params)
		if err != nil || len(tours) != tc.want || tours[tc.want-1].ID != int64(10+tc.want) {
			t.Errorf("%s: tours %v, error %v", name, tours, err)
		}
	}
}
