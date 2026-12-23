package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

var errNotificationReadScan = errors.New("synthetic notification timestamp scan failure")

// Faults stay in this test pool: real rows and pgx, no changed table/schema,
// malformed product data, replacement reader, or production injection hook.
type notificationReadFault struct {
	mu                    sync.Mutex
	mode, current, readOp string
	enabled, commitFailed bool
	completeRows          int
	readRows              int64
	readErr               error
	cancel                context.CancelFunc
}

func (f *notificationReadFault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	f.mu.Lock()
	defer f.mu.Unlock()
	sql := strings.Join(strings.Fields(data.SQL), " ")
	f.current = ""
	if strings.Contains(sql, "FROM notifications") {
		f.current = "list"
		if strings.HasPrefix(sql, "SELECT COUNT(*)") {
			f.current = "count"
		}
	}
	if f.enabled && sql == "commit" && f.mode == "commit-"+f.readOp && f.readErr == nil {
		f.commitFailed = true
		f.cancel()
	}
	return ctx
}

func (f *notificationReadFault) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.current != "" {
		f.readOp, f.readRows, f.readErr = f.current, data.CommandTag.RowsAffected(), data.Err
	}
}

func (f *notificationReadFault) arm(cancel context.CancelFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.enabled, f.cancel, f.commitFailed = true, cancel, false
	f.completeRows, f.readRows, f.readOp, f.readErr = 0, 0, "", nil
}

func (f *notificationReadFault) disarm() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.enabled, f.cancel = false, nil
}

type notificationReadTimeCodec struct {
	pgtype.Codec
	fault *notificationReadFault
}

func (c notificationReadTimeCodec) PlanScan(m *pgtype.Map, oid uint32, format int16, target any) pgtype.ScanPlan {
	plan := c.Codec.PlanScan(m, oid, format, target)
	if plan == nil {
		return nil
	}
	return notificationReadTimePlan{ScanPlan: plan, fault: c.fault}
}

type notificationReadTimePlan struct {
	pgtype.ScanPlan
	fault *notificationReadFault
}

func (p notificationReadTimePlan) Scan(src []byte, target any) error {
	if err := p.ScanPlan.Scan(src, target); err != nil {
		return err
	}
	f := p.fault
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.enabled && f.current == "list" {
		if f.mode == "scan" && f.completeRows == 1 {
			return errNotificationReadScan
		}
		// created_at is the final selected column, so the first row is fully
		// scanned before the second-row scan or protocol failure.
		f.completeRows++
	}
	return nil
}

func notificationReadFailureHandler(t *testing.T, fixture *pgxpool.Pool, mode string) (*Handler, *notificationReadFault) {
	t.Helper()
	f := &notificationReadFault{mode: mode}
	cfg := fixture.Config()
	cfg.MaxConns = 1
	cfg.ConnConfig.Tracer = f
	if mode == "rows" {
		// The second normal notification has a 2 KiB body. pgx accepts the
		// first DataRow, then Next/Err rejects the larger second wire message.
		cfg.ConnConfig.MaxProtocolMessageBodyLen = 1024
	}
	readonly := dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database)
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		original, ok := conn.TypeMap().TypeForOID(pgtype.TimestamptzOID)
		if !ok {
			return errors.New("pgx timestamptz codec is missing")
		}
		conn.TypeMap().RegisterType(&pgtype.Type{
			Name: original.Name, OID: original.OID,
			Codec: notificationReadTimeCodec{Codec: original.Codec, fault: f},
		})
		_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{readonly}.Sanitize())
		return err
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return newTestHandler(t, pool), f
}

func notificationReadFailureFixture(t *testing.T) (*pgxpool.Pool, string, []string) {
	t.Helper()
	pool := testdb.Open(t)
	user := insertTestUser(t, pool)
	var ids []string
	for i, body := range []string{"Synthetic first row", strings.Repeat("x", 2048)} {
		var id string
		err := pool.QueryRow(t.Context(), `INSERT INTO notifications
			(user_id, category, title, body, data, read, created_at)
			VALUES ($1, 'import', 'Synthetic completed import', $2, '{"key":"import.completed"}', false, $3)
			RETURNING id`, user, body, time.Date(2026, 3, 4, 12, 2-i, 0, 0, time.UTC)).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return pool, user, ids
}

func (f *notificationReadFault) check(t *testing.T, err error, completed int) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.completeRows != completed {
		t.Fatalf("completed row scans = %d, want %d before the failure", f.completeRows, completed)
	}
	switch f.mode {
	case "scan":
		if !errors.Is(err, errNotificationReadScan) || !errors.Is(f.readErr, errNotificationReadScan) {
			t.Fatalf("scan error = %v; traced read error = %v", err, f.readErr)
		}
	case "rows":
		var sizeErr *pgproto3.ExceededMaxBodyLenErr
		if !errors.As(err, &sizeErr) || sizeErr.MaxExpectedBodyLen != 1024 || sizeErr.ActualBodyLen <= 1024 || f.readErr == nil {
			t.Fatalf("iteration error = %v; traced read error = %v", err, f.readErr)
		}
	default:
		wantRows := int64(2)
		if f.readOp == "count" {
			wantRows = 1
		}
		if !errors.Is(err, context.Canceled) || !f.commitFailed || f.readErr != nil || f.readRows != wantRows {
			t.Fatalf("commit error = %v; injected=%v; read=%s/%d/%v", err, f.commitFailed, f.readOp, f.readRows, f.readErr)
		}
	}
}

func TestNotificationReadersDiscardFailedResults(t *testing.T) {
	fixture, user, ids := notificationReadFailureFixture(t)
	for _, mode := range []string{"scan", "rows", "commit-list", "commit-count"} {
		t.Run(mode, func(t *testing.T) {
			h, fault := notificationReadFailureHandler(t, fixture, mode)
			recoverRead := func() {
				t.Helper()
				fault.disarm()
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				items, err := h.DB.ListNotifications(ctx, user, 1)
				if err != nil || len(items) != 1 || items[0].ID != ids[0] {
					t.Fatalf("positive list: %v, %v", items, err)
				}
				if count, err := h.DB.GetUnreadCount(ctx, user); err != nil || count != 2 {
					t.Fatalf("positive count: %d, %v", count, err)
				}
			}
			recoverRead()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			fault.arm(cancel)
			if mode == "commit-count" {
				count, err := h.DB.GetUnreadCount(ctx, user)
				if err == nil || count != 0 {
					t.Fatalf("failed count returned success data: %d, %v", count, err)
				}
				fault.check(t, err, 0)
			} else {
				items, err := h.DB.ListNotifications(ctx, user, 50)
				if err == nil || items != nil {
					t.Fatalf("failed list returned partial success data: %v, %v", items, err)
				}
				completed := 1
				if mode == "commit-list" {
					completed = 2
				}
				fault.check(t, err, completed)
			}
			cancel()
			recoverRead()

			// The actual HTTP handlers must not convert a failed reader to a
			// successful empty/partial response.
			ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			fault.arm(cancel)
			path, endpoint := "/api/v1/notifications", h.ListNotifications
			if mode == "commit-count" {
				path, endpoint = "/api/v1/notifications/unread-count", h.GetUnreadCount
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(context.WithValue(ctx, middleware.UserIDKey, user), http.MethodGet, path, nil)
			endpoint(rec, req)
			var body map[string]json.RawMessage
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if rec.Code != http.StatusInternalServerError || body["items"] != nil || body["unread_count"] != nil {
				t.Fatalf("failed HTTP read = %d: %s", rec.Code, rec.Body.String())
			}
			for _, id := range ids {
				if strings.Contains(rec.Body.String(), id) {
					t.Fatalf("error response published notification %s", id)
				}
			}
			fault.mu.Lock()
			err := fault.readErr
			fault.mu.Unlock()
			completed := 1
			switch mode {
			case "commit-list":
				err, completed = ctx.Err(), 2
			case "commit-count":
				err, completed = ctx.Err(), 0
			}
			fault.check(t, err, completed)
			recoverRead()
		})
	}
}

func TestNotificationCountFailureKeepsListAndSSEContracts(t *testing.T) {
	fixture, user, ids := notificationReadFailureFixture(t)
	h, fault := notificationReadFailureHandler(t, fixture, "commit-count")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	fault.arm(cancel)
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.WithValue(ctx, middleware.UserIDKey, user), http.MethodGet, "/api/v1/notifications", nil)
	h.ListNotifications(rec, req)
	var list struct {
		Items  []model.Notification `json:"items"`
		Unread *int                 `json:"unread_count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || len(list.Items) != 2 || list.Items[0].ID != ids[0] || list.Items[1].ID != ids[1] || list.Unread == nil || *list.Unread != 0 {
		t.Fatalf("list count-failure fallback = %d: %s", rec.Code, rec.Body.String())
	}
	fault.check(t, ctx.Err(), 2)
	fault.disarm()

	// Keep the real initial SSE event and its established missing-count
	// fallback. Canceling only at the count's commit ends the polling loop.
	ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	fault.arm(cancel)
	rec = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(context.WithValue(ctx, middleware.UserIDKey, user), http.MethodGet, "/api/v1/jobs/stream", nil)
	h.StreamJobProgress(rec, req)
	fault.check(t, ctx.Err(), 0)
	fault.disarm()
	event := rec.Body.String()
	if rec.Code != http.StatusOK || !rec.Flushed || !strings.HasPrefix(event, "event: init\ndata: ") || !strings.HasSuffix(event, "\n\n") || strings.Count(event, "event: init\n") != 1 {
		t.Fatalf("initial SSE event = %d: %q", rec.Code, event)
	}
	var payload map[string]json.RawMessage
	data := strings.TrimSuffix(strings.TrimPrefix(event, "event: init\ndata: "), "\n\n")
	if err := json.Unmarshal([]byte(data), &payload); err != nil {
		t.Fatal(err)
	}
	if _, ok := payload["unread_notifications"]; ok {
		t.Fatalf("failed count was published in SSE: %s", data)
	}
	if _, ok := payload["jobs"]; !ok {
		t.Fatalf("count failure removed the jobs payload: %s", data)
	}
}
