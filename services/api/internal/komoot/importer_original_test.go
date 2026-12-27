package komoot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type offlineTour struct{}

func (offlineTour) FetchReadings(context.Context, []enrichment.WeatherRequest) ([]model.WeatherReading, error) {
	return nil, nil
}

func (offlineTour) Reverse(context.Context, *database.DB, string, float64, float64) (*enrichment.GeoResult, error) {
	return nil, nil
}

func testTourImport(t *testing.T, target string, strategy importer.ConflictStrategy) KomootImportParams {
	t.Helper()
	ctx := t.Context()
	pool := testdb.Open(t)
	user := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, email_verified, registration_source)
        VALUES ($1, $2, $3, true, 'test')`, user, "tour-"+user, user+"@example.invalid"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DELETE FROM users WHERE id=$1", user) })
	db := &database.DB{Pool: pool}
	dir := t.TempDir()
	files := shadowfs.NewLocalBackend(dir)
	fs := shadowfs.NewUnifiedShadowFS(pool, files, files, target, dir, shadowfs.NewSchemaRenderer(), nil, 1, 0, "originals", "", "")
	svc := importer.NewService(db, fs, nil)
	svc.Stage1Deps = &enrichment.Stage1Deps{Weather: offlineTour{}, Geocoder: offlineTour{}}
	t.Cleanup(svc.Close)
	return KomootImportParams{DB: db, ShadowFS: fs, UserID: user, ImportService: svc, Options: importer.ImportOptions{ConflictStrategy: strategy}}
}

func runTourImport(ctx context.Context, p KomootImportParams, raw []byte) (*KomootImportResult, error) {
	transport := stubTransport(func(r *http.Request) (*http.Response, error) {
		body := `{"_embedded":{"tours":[{"id":91,"type":"tour_recorded","name":"Training","date":"2021-06-13T07:00:00Z","sport":"touringbicycle","status":"private"}]},"page":{"totalPages":1}}`
		if strings.HasSuffix(r.URL.Path, ".fit") {
			body = string(raw)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	client := &Client{http: &http.Client{Transport: transport}, auth: &basicAuth{}}
	return (&ActivitiesImporter{Client: client}).Import(ctx, p)
}

func TestTourReplacementOriginal(t *testing.T) {
	for _, target := range []string{"local", "s3"} {
		for _, strategy := range []importer.ConflictStrategy{importer.StrategyEnrichMissing, importer.StrategyReplaceAll} {
			t.Run(target+"/"+string(strategy), func(t *testing.T) {
				ctx := t.Context()
				p := testTourImport(t, target, strategy)
				pool, user, db, fs := p.DB.Pool, p.UserID, p.DB, p.ShadowFS
				reader := importutil.RecordingReader{DB: db, ShadowFS: fs}
				rich := buildKomootMovingTimeTestGPX()
				var first string
				for i, raw := range [][]byte{bytes.ReplaceAll(rich, []byte("<ele>10</ele>"), nil), rich} {
					result, err := runTourImport(ctx, p, raw)
					if err != nil || len(result.Errors) > 0 || result.Imported != 1-i || result.Skipped != i {
						t.Fatalf("import %d: %+v %v", i, result, err)
					}
					id := result.TourActivityMap[91]
					if i == 0 {
						first = id
					}
					var hash string
					var active, archived int
					if err := pool.QueryRow(ctx, `SELECT a.file_hash,count(*) FILTER(WHERE f.status='active'),count(*) FILTER(WHERE f.status='archived')
     FROM activities a JOIN user_files f ON f.parent_id=a.id AND f.user_id=a.user_id AND f.file_type='activity'
     WHERE a.id=$1 AND a.user_id=$2 AND a.import_pending_hash IS NULL GROUP BY a.file_hash`, id, user).Scan(&hash, &active, &archived); err != nil {
						t.Fatal(err)
					}
					info, got, err := reader.LoadOriginalActivityFile(ctx, id)
					if err != nil || id != first || !bytes.Equal(raw, got) || hash != fmt.Sprintf("%x", sha256.Sum256(raw)) || active != 1 || archived != i {
						t.Fatalf("original %d: active=%d archived=%d hash=%s err=%v", i, active, archived, hash, err)
					}
					if _, err = importutil.ParseRecording(info, got); err != nil {
						t.Fatal(err)
					}
				}
			})
		}
	}
}

type failedTourStorage struct{ shadowfs.ShadowFS }

func (failedTourStorage) Put(context.Context, shadowfs.FileEntry, io.Reader) (shadowfs.FileRecord, error) {
	return shadowfs.FileRecord{}, io.ErrUnexpectedEOF
}

func TestTourOriginalFailures(t *testing.T) {
	ctx := t.Context()
	p := testTourImport(t, "local", importer.StrategyReplaceAll)
	raw := buildKomootMovingTimeTestGPX()
	fail := p
	fail.ShadowFS = failedTourStorage{p.ShadowFS}
	result, err := runTourImport(ctx, fail, raw)
	if err != nil || len(result.Errors) != 1 || result.TourActivityMap[91] == "" {
		t.Errorf("storage failure lost photo target: %+v %v", result, err)
	}
	fn := "reject_title_" + p.UserID[:8]
	_, err = p.DB.Pool.Exec(ctx, `CREATE FUNCTION `+fn+`() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'title rejected'; END $$;
	CREATE TRIGGER `+fn+` BEFORE UPDATE OF title ON activities FOR EACH ROW WHEN (NEW.user_id='`+p.UserID+`'::uuid AND NEW.title='Training') EXECUTE FUNCTION `+fn+`()`)
	if err != nil {
		t.Fatal(err)
	}
	result, err = runTourImport(ctx, p, raw)
	if _, dropErr := p.DB.Pool.Exec(ctx, "DROP TRIGGER "+fn+" ON activities; DROP FUNCTION "+fn+"()"); dropErr != nil {
		t.Fatal(dropErr)
	}
	if err != nil || len(result.Errors) != 1 {
		t.Errorf("title failure lost: %+v %v", result, err)
	}
	result, err = runTourImport(ctx, p, raw)
	if err != nil || len(result.Errors) != 0 {
		t.Fatal(result, err)
	}
	id := result.TourActivityMap[91]
	a, err := p.DB.GetActivity(ctx, id)
	if err != nil || a.ImportPendingHash != nil || a.Title == nil || *a.Title != "Training" {
		t.Errorf("retry lost title: %v", err)
	}
	result, err = runTourImport(ctx, p, []byte("unreadable"))
	if err != nil || len(result.Errors) > 0 || result.TourActivityMap[91] != id {
		t.Errorf("unreadable file: %+v %v", result, err)
	}
	b, err := p.DB.GetActivity(ctx, id)
	if err != nil || b.FileID == nil || *a.FileID != *b.FileID {
		t.Fatal("unreadable file displaced stored recording")
	}
}
