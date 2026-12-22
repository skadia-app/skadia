package model_test

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

type ctxKey struct{}

func TestLayerAddressChecker_LooksUpOnceAndStopsWithoutDNS(t *testing.T) {
	calls := map[string]int{}
	lookup := func(ctx context.Context, host string) ([]net.IPAddr, error) {
		if ctx.Value(ctxKey{}) != "import" {
			t.Errorf("lookup of %s without the checker's context", host)
		}
		calls[host]++
		switch host {
		case "tiles.example.org":
			return []net.IPAddr{{IP: net.ParseIP("203.0.113.10")}}, nil
		case "inside.example.org":
			return []net.IPAddr{{IP: net.ParseIP("10.0.0.5")}}, nil
		case "gone.example.org":
			return nil, &net.DNSError{Err: "no such host", Name: host, Server: "192.0.2.53:53", IsNotFound: true}
		case "slow.example.org":
			return nil, &net.DNSError{Err: "i/o timeout", Name: host, Server: "192.0.2.53:53", IsTimeout: true}
		}
		return []net.IPAddr{{IP: net.ParseIP("203.0.113.20")}}, nil
	}
	c := model.NewLayerAddressChecker(context.WithValue(context.Background(), ctxKey{}, "import"), lookup)

	for range 3 {
		if err := c.URLTemplate("https://tiles.example.org/{z}/{x}/{y}.png"); err != nil {
			t.Fatalf("public host: %v", err)
		}
	}
	if err := c.StyleURL("https://TILES.example.org/style.json"); err != nil {
		t.Fatalf("public host, other case: %v", err)
	}
	if calls["tiles.example.org"] != 1 {
		t.Errorf("tiles.example.org looked up %d times, want 1", calls["tiles.example.org"])
	}
	for range 2 {
		if err := c.URLTemplate("https://inside.example.org/{z}/{x}/{y}.png"); !errors.Is(err, model.ErrPrivateIPBlocked) {
			t.Errorf("host with a private address: got %v", err)
		}
	}

	// An unknown name fails, but DNS still works for the next host.
	err := c.URLTemplate("https://gone.example.org/{z}/{x}/{y}.png")
	if !errors.Is(err, model.ErrHostResolutionFailed) {
		t.Fatalf("unknown host: got %v", err)
	}
	if strings.Contains(err.Error(), "192.0.2.53") {
		t.Errorf("error names the resolver: %q", err.Error())
	}
	if err := c.URLTemplate("https://next.example.org/{z}/{x}/{y}.png"); err != nil || calls["next.example.org"] != 1 {
		t.Errorf("after an unknown host: err=%v lookups=%d", err, calls["next.example.org"])
	}

	// A timeout ends the lookups of this run.
	if err := c.URLTemplate("https://slow.example.org/{z}/{x}/{y}.png"); !errors.Is(err, model.ErrHostResolutionFailed) {
		t.Fatalf("timed-out host: got %v", err)
	}
	err = c.StyleURL("https://later.example.org/style.json")
	if !errors.Is(err, model.ErrHostResolutionFailed) || calls["later.example.org"] != 0 {
		t.Errorf("after a timeout: err=%v lookups=%d", err, calls["later.example.org"])
	}
	// Literal checks still apply without DNS.
	if err := c.URLTemplate("https://127.0.0.1/{z}/{x}/{y}.png"); !errors.Is(err, model.ErrPrivateIPBlocked) {
		t.Errorf("private literal after a timeout: got %v", err)
	}
	if err := c.URLTemplate("http://later.example.org/{z}/{x}/{y}.png"); !errors.Is(err, model.ErrHTTPSRequired) {
		t.Errorf("plain http after a timeout: got %v", err)
	}
}

// Lookups that succeed slowly must not hold up a run over many layers.
func TestLayerAddressChecker_LimitsTheTimeOfAllLookups(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lookups := 0
		c := model.NewLayerAddressChecker(t.Context(), func(context.Context, string) ([]net.IPAddr, error) {
			lookups++
			time.Sleep(900 * time.Millisecond)
			return []net.IPAddr{{IP: net.ParseIP("203.0.113.10")}}, nil
		})
		started := time.Now()
		var err error
		for i := range 200 {
			err = c.URLTemplate("https://t" + strconv.Itoa(i) + ".example.org/{z}/{x}/{y}.png")
		}
		if !errors.Is(err, model.ErrHostResolutionFailed) {
			t.Errorf("last layer: got %v", err)
		}
		if took := time.Since(started); lookups < 30 || took > 31*time.Second {
			t.Errorf("%d lookups in %s", lookups, took)
		}
	})
}
