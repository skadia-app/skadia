package strava

import (
	"context"
	"encoding/csv"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestActivitiesImportRepeatedMetricColumns(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	for _, tc := range []struct {
		name     string
		columns  []string
		metrics  [][]string
		distance []float64
		hr       []int
	}{
		{"German", []string{"Distanz", "Max. Herzfrequenz", " Distanz ", " Max. Herzfrequenz ", "Distanz", "Max. Herzfrequenz"}, [][]string{{"1", "110", "1234", "160", "9000", "190"}, {"2", "120", "--", "0", "4444", "180"}}, []float64{1234, 4444}, []int{160, 180}},
		{"English", []string{"Distance", "Max Heart Rate", " Distance ", " Max Heart Rate ", "Distance", "Max Heart Rate"}, [][]string{{"1", "110", "1234", "160", "9000", "190"}, {"2", "120", "--", "0", "4444", "180"}}, []float64{1234, 4444}, []int{160, 180}},
		{"Mixed aliases", []string{"Distanz", "Max. Herzfrequenz", "Distance", "Max Heart Rate", "Distanz", "Max. Herzfrequenz"}, [][]string{{"1", "110", "1234", "160", "9000", "190"}, {"2", "120", "--", "0", "4444", "180"}}, []float64{1234, 4444}, []int{160, 180}},
		{"Single occurrence", []string{"Distance", "Max Heart Rate"}, [][]string{{"1234", "160"}, {"4444", "180"}}, []float64{1234, 4444}, []int{160, 180}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			userID := uuid.NewString()
			if _, err := db.Pool.Exec(t.Context(), `INSERT INTO users (id, username, email, email_verified, registration_source) VALUES ($1,$2,$3,true,'test')`, userID, "csv-"+userID, userID+"@example.com"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, userID); err != nil {
					t.Error(err)
				}
			})
			dir := t.TempDir()
			f, err := os.Create(filepath.Join(dir, "activities.csv"))
			if err != nil {
				t.Fatal(err)
			}
			rows := [][]string{append([]string{"", "Activity ID", "Activity Date", "Activity Type", "Activity Name", "Filename", "Elapsed Time"}, tc.columns...)}
			rows = append(rows, append([]string{"", "101", "13.08.2019, 09:00:00", "Ride", "Synthetic first ride", "", "3600"}, tc.metrics[0]...))
			rows = append(rows, append([]string{"", "102", "14.08.2019, 09:00:00", "Ride", "Synthetic second ride", "", "3600"}, tc.metrics[1]...))
			w := csv.NewWriter(f)
			err = w.WriteAll(rows)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			storageDir := t.TempDir()
			fs := shadowfs.NewUnifiedShadowFS(db.Pool, shadowfs.NewLocalBackend(storageDir), nil, "local", storageDir, shadowfs.NewSchemaRenderer(), nil, 1, 1<<20, "", "", "")
			svc := importer.NewService(db, fs, nil)
			defer svc.Close()
			result, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{Source: NewDirSource(dir), DB: db, UserID: userID, ImportService: svc, ShadowFS: fs, Options: importer.ImportOptions{ConflictStrategy: importer.StrategySkip}})
			if err != nil || len(result.Errors) != 0 || result.Imported != 2 || result.Skipped != 0 {
				t.Fatalf("import result = %+v, error = %v", result, err)
			}
			stored, err := db.Pool.Query(t.Context(), `SELECT distance_m, max_heart_rate FROM activities WHERE user_id=$1 ORDER BY started_at`, userID)
			if err != nil {
				t.Fatal(err)
			}
			defer stored.Close()
			i := 0
			for stored.Next() {
				var distance float64
				var hr int
				if err := stored.Scan(&distance, &hr); err != nil {
					t.Fatal(err)
				}
				if i >= len(tc.distance) {
					t.Fatal("unexpected extra activity")
				}
				if distance != tc.distance[i] || hr != tc.hr[i] {
					t.Errorf("row %d: distance=%v HR=%d; want %v, %d", i, distance, hr, tc.distance[i], tc.hr[i])
				}
				i++
			}
			if err := stored.Err(); err != nil {
				t.Fatal(err)
			}
			if i != 2 {
				t.Fatalf("stored %d rows, want 2", i)
			}
		})
	}
}
