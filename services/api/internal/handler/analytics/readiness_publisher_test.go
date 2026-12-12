package analytics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func TestReadinessWithoutPublisher(t *testing.T) {
	var pub *event.Publisher
	h := NewHandlerWithML(nil, pub, nil)
	if h.Invalidator != nil {
		t.Fatal("missing publisher must not enable analytics invalidation")
	}
	t.Run("cache miss", func(t *testing.T) {
		h.DB = &database.DB{Pool: testdb.Open(t)}
		req := httptest.NewRequest(http.MethodGet, "/analytics/readiness", nil)
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, uuid.NewString()))
		rr := httptest.NewRecorder()
		h.GetReadiness(rr, req)
		var got readinessRefusal
		if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if rr.Code != http.StatusOK || !got.Refused || got.RefusalReason != "service_unavailable" {
			t.Fatalf("unexpected cache miss response %d: %s", rr.Code, rr.Body.String())
		}
	})
}
