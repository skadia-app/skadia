package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestBackfillMetaSkipsClaimedFiles(t *testing.T) {
	cfg := fusionTestPool(t).Config()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	// Both backfills scan all accounts. Keep the candidate set local to this test.
	if _, err := pool.Exec(t.Context(), `CREATE TEMP TABLE users AS SELECT gen_random_uuid() id, now() purge_started_at;
 CREATE TEMP TABLE user_files (LIKE public.user_files INCLUDING ALL);
 INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes)
 SELECT id,'local',kind,kind,'sample','application/octet-stream',1 FROM users CROSS JOIN unnest(ARRAY['activity','media']) kind;
 CREATE TEMP VIEW activities AS SELECT id file_id, gen_random_uuid() id, now() started_at FROM user_files WHERE file_type='activity';
 CREATE TEMP VIEW activity_photos AS SELECT id file_id, 0.0 lat, 0.0 lng, now() taken_at, 'manual' location_source FROM user_files WHERE file_type='media';
 CREATE TEMP TABLE background_jobs (LIKE public.background_jobs INCLUDING ALL)`); err != nil {
		t.Fatal(err)
	}
	h := newTestHandler(t, pool)
	h.ShadowFS = &shadowfs.UnifiedShadowFS{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/storage/backfill-meta", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, "00000000-0000-4000-8000-000000000123"))
	w := httptest.NewRecorder()
	h.BackfillMetaSidecars(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"processed":0`) {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}
