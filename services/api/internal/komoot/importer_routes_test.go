package komoot

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/importer"
)

func TestRouteImportStopsWhenCancelled(t *testing.T) {
	ctx, p := strictTourImport(t, importer.StrategySkip)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	downloads := 0
	client := testTourClient(func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Has("page") {
			body := `{"_embedded":{"tours":[{"id":93,"type":"tour_planned"},{"id":94,"type":"tour_planned"}]},"page":{"totalPages":1}}`
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		downloads++
		cancel()
		return nil, ctx.Err()
	})
	result, err := (&RoutesImporter{Client: client}).Import(ctx, p)
	if !errors.Is(err, context.Canceled) || downloads != 1 || len(result.Errors) != 1 {
		t.Fatalf("downloads = %d, errors = %v, err = %v, want to stop after the first tour", downloads, result.Errors, err)
	}
}
