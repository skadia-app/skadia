package httpcache

import (
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestPrivateMaxAge(t *testing.T) {
	for d, want := range map[time.Duration]string{
		time.Hour:               "private, max-age=3600",
		1500 * time.Millisecond: "private, max-age=1",
		0:                       "private, max-age=0",
		-time.Minute:            "private, max-age=0",
	} {
		if got := PrivateMaxAge(d).String(); got != want {
			t.Errorf("PrivateMaxAge(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestSetReplacesAnEarlierValue(t *testing.T) {
	h := http.Header{}
	if IsSet(h) {
		t.Fatal("IsSet on an empty header")
	}
	h.Add("Cache-Control", "public, max-age=600")
	Set(h, NoStore)
	if got := h.Values("Cache-Control"); !slices.Equal(got, []string{"no-store"}) || !IsSet(h) {
		t.Fatalf("Cache-Control = %q", got)
	}
}

func TestSetWithoutAPolicyStoresNothing(t *testing.T) {
	h := http.Header{}
	Set(h, Policy{})
	if got := h.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
}
