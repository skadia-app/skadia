package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// A failed sort request must not pass on what the database reports. The cause is
// logged instead.
func TestBulkSortLayers_DatabaseErrorsStayInTheLog(t *testing.T) {
	h := newUserMapLayerHandler(t)
	uid := insertTestUser(t, h.DB.Pool)
	name := "sort-error-" + strconv.FormatInt(time.Now().UnixNano(), 36)

	for _, layer := range []struct {
		table string
		id    int64
		serve http.HandlerFunc
	}{
		{"map_layers", insertTestMapLayer(t, h, name, name), h.BulkSortMapLayers},
		{"user_map_layers", insertTestUserMapLayer(t, h, uid, name), h.BulkSortUserMapLayers},
	} {
		for _, tc := range []struct {
			sqlState string
			status   int
			field    string // of the answer, with the value want
			want     string
			attempts int
		}{
			{"40001", http.StatusConflict, "error", "serialization_retry_exhausted", 3},
			{"XX000", http.StatusInternalServerError, "detail", "database error", 1},
		} {
			t.Run(layer.table+"/"+tc.sqlState, func(t *testing.T) {
				const secret = "internal database detail"
				failLayerUpdates(t, h, layer.table, layer.id, tc.sqlState, secret)
				var log bytes.Buffer
				previous := slog.Default()
				slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
				t.Cleanup(func() { slog.SetDefault(previous) })

				req := httptest.NewRequest(http.MethodPost, "/sort",
					strings.NewReader(fmt.Sprintf(`[{"id": %d, "sort_order": 7}]`, layer.id)))
				req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uid))
				rr := httptest.NewRecorder()
				layer.serve(rr, req)

				if rr.Code != tc.status {
					t.Errorf("status = %d, want %d", rr.Code, tc.status)
				}
				var answer map[string]any
				if err := json.Unmarshal(rr.Body.Bytes(), &answer); err != nil {
					t.Fatal(err)
				}
				if answer[tc.field] != tc.want {
					t.Errorf("%s = %v, want %q", tc.field, answer[tc.field], tc.want)
				}
				if body := rr.Body.String(); strings.Contains(body, secret) || strings.Contains(body, tc.sqlState) {
					t.Errorf("the answer contains the database error: %s", body)
				}
				if !strings.Contains(log.String(), secret) {
					t.Errorf("the log does not contain the database error: %s", log.String())
				}
				if attempts := layerUpdateAttempts(t, h, layer.table); attempts != tc.attempts {
					t.Errorf("attempts = %d, want %d", attempts, tc.attempts)
				}
			})
		}
	}
}

// failLayerUpdates makes every update of the layer fail with the error, and
// counts them in a sequence, which a rollback does not reset.
func failLayerUpdates(t *testing.T, h *Handler, table string, id int64, sqlState, message string) {
	t.Helper()
	fn := "test_fail_sort_" + table
	drop := `DROP TRIGGER IF EXISTS ` + fn + ` ON ` + table + `;
		DROP FUNCTION IF EXISTS ` + fn + `();
		DROP SEQUENCE IF EXISTS ` + fn + `_attempts`
	t.Cleanup(func() {
		if _, err := h.DB.Pool.Exec(context.Background(), drop); err != nil {
			t.Error(err)
		}
	})
	if _, err := h.DB.Pool.Exec(t.Context(), drop+fmt.Sprintf(`;
		CREATE SEQUENCE %[1]s_attempts;
		CREATE FUNCTION %[1]s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM nextval('%[1]s_attempts');
			RAISE EXCEPTION '%[4]s' USING ERRCODE = '%[5]s';
		END $$;
		CREATE TRIGGER %[1]s BEFORE UPDATE ON %[2]s FOR EACH ROW
			WHEN (OLD.id = %[3]d) EXECUTE FUNCTION %[1]s()`,
		fn, table, id, message, sqlState)); err != nil {
		t.Fatal(err)
	}
}

func layerUpdateAttempts(t *testing.T, h *Handler, table string) (attempts int) {
	t.Helper()
	if err := h.DB.Pool.QueryRow(t.Context(),
		`SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM test_fail_sort_`+table+`_attempts`).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	return attempts
}
