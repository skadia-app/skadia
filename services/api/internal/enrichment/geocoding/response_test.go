package geocoding

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReverse_OversizedResponse(t *testing.T) {
	withRelaxedLimiters(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"address":{"city":"Exampletown"},"features":[{"properties":{"city":"Exampletown"}}]`))
		_, _ = w.Write([]byte(strings.Repeat(" ", maxResponseBody) + "}"))
	}))
	defer srv.Close()
	for _, p := range providersAt(publicEndpoint(t, srv)) {
		if got, err := p.Reverse(t.Context(), OutsidePosition{47.1, 11.2, true}, ""); err == nil || !strings.Contains(err.Error(), "larger than") {
			t.Errorf("%s: result = %v, err = %v, want the response rejected", p.Name(), got, err)
		}
	}
}
