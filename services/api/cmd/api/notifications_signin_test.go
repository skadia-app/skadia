package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alexedwards/argon2id"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func TestNotificationReadsAfterWebSignInAndLiveStream(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	restricted, checkIdle := accountProfileReadTestPool(t, db.Pool)
	cfg := &config.Config{JWTSecret: strings.Repeat("ab", 32), JWTSecretBytes: []byte(strings.Repeat("a", 32)), AppURL: "https://skadia.test"}
	st := settings.NewStoreForTest(map[string]string{"auth.api_keys_enabled": "true", "app.url": cfg.AppURL})
	rl := middleware.NewRateLimiter(t.Context())
	login := auth.NewHandler(db, cfg, st, &auth.Mailer{}, rl, t.Context())
	server := func(pool *pgxpool.Pool) *httptest.Server {
		h := &handler.Handler{DB: &database.DB{Pool: pool}, Settings: st}
		srv := httptest.NewServer(buildRouter(cfg, db, st, rl, login, h,
			analyticshandler.NewHandler(db, nil), t.Context()))
		t.Cleanup(srv.Close)
		return srv
	}
	readServer := server(restricted)
	client := readServer.Client()
	t.Cleanup(client.CloseIdleConnections)
	var direct bool
	if err := restricted.QueryRow(t.Context(), `SELECT has_any_column_privilege(
		current_user,'public.notifications','SELECT')`).Scan(&direct); err != nil || direct {
		t.Fatalf("idle restricted pool has direct notification access: %v (%v)", direct, err)
	}
	requestAt := func(srv *httptest.Server, t *testing.T, method, path, token, key string, payload any, status int) []byte {
		t.Helper()
		var encoded []byte
		if payload != nil {
			var err error
			encoded, err = json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, method, srv.URL+path, bytes.NewReader(encoded))
		if err != nil {
			t.Fatal(err)
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if key != "" {
			req.Header.Set("X-API-Key", key)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		if err != nil || res.StatusCode != status {
			t.Fatalf("%s %s: HTTP %d, want %d (read: %v)", method, path, res.StatusCode, status, err)
		}
		if srv == readServer {
			checkIdle(t)
		}
		return body
	}
	request := bestEffortsWebRequest(func(t *testing.T, method, path, token, key string, payload any, status int) []byte {
		return requestAt(readServer, t, method, path, token, key, payload, status)
	})
	hash, err := argon2id.CreateHash(bestEffortsFixturePassword, auth.GetArgon2Params())
	if err != nil {
		t.Fatal(err)
	}
	a, tokenA := bestEffortsWebLogin(t, db, request, hash)
	b, tokenB := bestEffortsWebLogin(t, db, request, hash)
	_, tokenEmpty := bestEffortsWebLogin(t, db, request, hash)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	insert := func(user string, read bool, offset int) string {
		t.Helper()
		id := uuid.NewString()
		exec(`INSERT INTO public.notifications(id,user_id,category,title,read,created_at)
			VALUES($1,$2,'job','Synthetic notification',$3,
				TIMESTAMPTZ '2026-01-02 03:04:00+00' + $4::integer * INTERVAL '1 second')`,
			id, user, read, offset)
		return id
	}
	visible := insert(a, false, 0)
	hidden := insert(a, false, 1)
	insert(a, true, 2)
	insert(b, false, 3)
	exec("UPDATE public.notifications SET body=$2,data=$3::jsonb WHERE id=$1",
		visible, "Synthetic account A body", `{"key":"synthetic.a","params":{"count":2}}`)
	assertReads := func(token, account string, count, size int) {
		t.Helper()
		var list struct {
			Items  []model.Notification `json:"items"`
			Unread *int                 `json:"unread_count"`
		}
		body := request(t, http.MethodGet, "/api/v1/notifications", token, "", nil, http.StatusOK)
		if json.Unmarshal(body, &list) != nil || list.Items == nil || len(list.Items) != size ||
			list.Unread == nil || *list.Unread != count {
			t.Fatalf("authenticated notification list: %s", body)
		}
		for _, row := range list.Items {
			if row.UserID != account {
				t.Fatal("notification list contains a different account")
			}
		}
		var unread struct {
			Count *int `json:"unread_count"`
		}
		body = request(t, http.MethodGet, "/api/v1/notifications/unread-count", token, "", nil, http.StatusOK)
		if json.Unmarshal(body, &unread) != nil || unread.Count == nil || *unread.Count != count {
			t.Fatalf("authenticated unread count: %s", body)
		}
	}
	for _, tc := range []struct {
		account, token string
		count, size    int
	}{{a, tokenA, 2, 3}, {b, tokenB, 1, 1}, {a, tokenA, 2, 3}} {
		assertReads(tc.token, tc.account, tc.count, tc.size)
	}
	assertReads(tokenEmpty, "", 0, 0)

	// Preserve payload projection, omit NULL body/empty data, and order by
	// distinct timestamps rather than assigning a new tie-breaking rule.
	var payload struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	body := request(t, http.MethodGet, "/api/v1/notifications", tokenA, "", nil, http.StatusOK)
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Items) != 3 {
		t.Fatal("notification payload fixture is incomplete")
	}
	for i, row := range payload.Items {
		if i < 2 {
			if row["body"] != nil || row["data"] != nil {
				t.Fatalf("NULL body/empty data must stay omitted: %s", body)
			}
			continue
		}
		var id, text string
		var data struct {
			Key    string `json:"key"`
			Params struct {
				Count int `json:"count"`
			} `json:"params"`
		}
		if json.Unmarshal(row["id"], &id) != nil || id != visible ||
			json.Unmarshal(row["body"], &text) != nil || text != "Synthetic account A body" ||
			json.Unmarshal(row["data"], &data) != nil || data.Key != "synthetic.a" || data.Params.Count != 2 {
			t.Fatalf("body/structured data/descending order changed: %s", body)
		}
	}
	// More than the default page size makes invalid/nonpositive limits
	// observable through the actual authenticated HTTP parser.
	paged, tokenPaged := bestEffortsWebLogin(t, db, request, hash)
	exec(`INSERT INTO public.notifications(user_id,category,title,read,created_at)
		SELECT $1,'job','Synthetic page row',false,
			TIMESTAMPTZ '2026-01-02 04:00:00+00' + n * INTERVAL '1 second'
		FROM generate_series(1,53) n`, paged)
	for _, tc := range []struct {
		query string
		size  int
	}{{"", 50}, {"?limit=invalid", 50}, {"?limit=0", 50}, {"?limit=-1", 50},
		{"?limit=1", 1}, {"?limit=52", 52}, {"?limit=100", 53}} {
		var page struct {
			Items  []model.Notification `json:"items"`
			Unread int                  `json:"unread_count"`
		}
		body := request(t, http.MethodGet, "/api/v1/notifications"+tc.query, tokenPaged, "", nil, http.StatusOK)
		if json.Unmarshal(body, &page) != nil || len(page.Items) != tc.size || page.Unread != 53 {
			t.Fatalf("limit %q: %s", tc.query, body)
		}
		for i, row := range page.Items {
			if row.UserID != paged || row.Read || (i > 0 && !page.Items[i-1].CreatedAt.After(row.CreatedAt)) {
				t.Fatalf("limit %q changed account/read/order contract", tc.query)
			}
		}
	}

	// A genuine operator rule must narrow both readers. Migration lifecycle
	// tests separately check retaining a rule installed before the upgrade.
	var role string
	if err := db.Pool.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_request')").Scan(&role); err != nil {
		t.Fatal(err)
	}
	policy := pgx.Identifier{"synthetic_notification_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	exec("CREATE POLICY " + policy + " ON public.notifications AS RESTRICTIVE FOR SELECT TO " +
		pgx.Identifier{role}.Sanitize() + " USING(id <> '" + hidden + "'::uuid)")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := db.Pool.Exec(ctx, "DROP POLICY "+policy+" ON public.notifications"); err != nil {
			t.Error(err)
		}
	})
	assertReads(tokenA, a, 1, 2)
	assertReads(tokenB, b, 1, 1)

	// The stream needs the normal pool for job queries outside notification
	// scope. Keep its only connection available while the HTTP stream is open.
	ownerCfg := db.Pool.Config()
	ownerCfg.MaxConns = 1
	ownerPool, err := pgxpool.NewWithConfig(t.Context(), ownerCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ownerPool.Close)
	streamServer := server(ownerPool)
	exec("UPDATE public.users SET is_admin=true WHERE id=$1", a)
	systemJob := uuid.NewString()
	exec(`INSERT INTO public.background_jobs(id,user_id,job_type,status)
		VALUES($1,$2,'synthetic_notification_stream','running')`, systemJob, database.SystemJobUserID)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := db.Pool.Exec(ctx, "DELETE FROM public.background_jobs WHERE id=$1", systemJob); err != nil {
			t.Error(err)
		}
	})
	probe := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		var session, effective, binding, owner string
		if err := ownerPool.QueryRow(ctx, `SELECT session_user,current_user,
			COALESCE(current_setting('app.current_user_id',true),''),
			pg_get_userbyid(relowner) FROM pg_class WHERE oid='public.notifications'::regclass`).
			Scan(&session, &effective, &binding, &owner); err != nil {
			t.Fatalf("single stream connection is not available: %v", err)
		}
		if session != ownerCfg.ConnConfig.User || effective != session || effective != owner || binding != "" {
			t.Fatal("notification sampling left a role or account bound to the stream pool")
		}
	}
	probe()
	for i, tc := range []struct {
		token string
		count int
		admin bool
	}{{tokenA, 1, true}, {tokenB, 1, false}, {tokenA, 0, true}} {
		func() {
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, streamServer.URL+"/api/v1/jobs/stream", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+tc.token)
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
				t.Fatalf("live job stream: HTTP %d, type %q", res.StatusCode, res.Header.Get("Content-Type"))
			}
			scanner := bufio.NewScanner(res.Body)
			scanner.Buffer(make([]byte, 4096), 1<<20)
			nextCount := func(want int, requireFirst bool) {
				t.Helper()
				for scanner.Scan() {
					line := scanner.Text()
					if !strings.HasPrefix(line, "data: ") {
						continue
					}
					var event map[string]json.RawMessage
					if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event) != nil {
						t.Fatal("invalid live SSE payload")
					}
					raw, present := event["unread_notifications"]
					if !present {
						if requireFirst {
							t.Fatal("initial SSE data omitted the personal unread count")
						}
						continue // Normal intermediate polls intentionally omit counts.
					}
					var count *int
					if json.Unmarshal(raw, &count) != nil || count == nil || *count != want {
						t.Fatalf("live personal count = %s, want %d", raw, want)
					}
					var jobs []struct {
						ID string `json:"id"`
					}
					if json.Unmarshal(event["jobs"], &jobs) != nil {
						t.Fatal("live SSE jobs payload is missing")
					}
					hasSystem := false
					for _, job := range jobs {
						hasSystem = hasSystem || job.ID == systemJob
					}
					if hasSystem != tc.admin {
						t.Fatal("system-job visibility does not match the authenticated administrator")
					}
					return
				}
				t.Fatalf("stream ended before its count sample: %v", scanner.Err())
			}
			nextCount(tc.count, true)
			probe()
			if i == 0 {
				// This uses the same normal-owner single-connection pool while
				// SSE remains open. Wait for its unmodified 30-second count poll.
				requestAt(streamServer, t, http.MethodPost, "/api/v1/notifications/"+visible+"/read",
					tokenA, "", nil, http.StatusOK)
				nextCount(0, false)
			}
		}()
		probe()
	}

	issuedBody := request(t, http.MethodPost, "/api/v1/auth/api-keys", tokenA, "",
		map[string]any{"name": "Synthetic notification key", "scopes": []string{middleware.ScopeAdminFull}, "expires_in_days": 1}, http.StatusCreated)
	var issued struct {
		Key string `json:"key"`
	}
	if json.Unmarshal(issuedBody, &issued) != nil || issued.Key == "" {
		t.Fatal("admin API key was not issued")
	}
	for _, path := range []string{"/api/v1/notifications", "/api/v1/notifications/unread-count", "/api/v1/jobs/stream"} {
		request(t, http.MethodGet, path, "", "", nil, http.StatusUnauthorized)
		body := request(t, http.MethodGet, path, "", issued.Key, nil, http.StatusForbidden)
		var problem struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &problem) != nil || problem.Error != "scope_not_allowed" {
			t.Fatalf("API key unexpectedly reached notification reads: %s", body)
		}
	}
	checkIdle(t)
}
