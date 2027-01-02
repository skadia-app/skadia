package geocoding

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The zero position, which stands for a hidden one, never leads to a request.
func TestReverse_NoPositionSendsNothing(t *testing.T) {
	withRelaxedLimiters(t)
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked++ }))
	defer srv.Close()
	for _, p := range providersAt(publicEndpoint(t, srv)) {
		if got, err := p.Reverse(t.Context(), OutsidePosition{}, ""); got != nil || err == nil {
			t.Errorf("%s: %+v, %v, want an error", p.Name(), got, err)
		}
		if got := NewCache(nil).Reverse(t.Context(), p, OutsidePosition{}); got != nil {
			t.Errorf("%s through the cache: %+v", p.Name(), got)
		}
	}
	if asked != 0 {
		t.Errorf("%d requests without a position", asked)
	}
}
