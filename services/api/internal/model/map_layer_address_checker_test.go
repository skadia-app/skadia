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

// The lookups for layers that the Skadia server loads count towards the same time.
func TestLayerAddressChecker_LimitsTheTimeOfProxiedLookups(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := model.NewLayerAddressChecker(t.Context(), func(context.Context, string) ([]net.IPAddr, error) {
			time.Sleep(900 * time.Millisecond)
			return []net.IPAddr{{IP: net.ParseIP("203.0.113.10")}}, nil
		})
		c.ProxyTarget = func(ctx context.Context, _ model.TileServer) error {
			select {
			case <-ctx.Done():
				return model.ErrHostResolutionFailed
			case <-time.After(2 * time.Second):
				return nil
			}
		}
		started := time.Now()
		loaded := 0
		for i := range 100 {
			address := "https://t" + strconv.Itoa(i) + ".example.org/{z}/{x}/{y}.png"
			if c.ProxiedURLTemplate(address) == nil && c.URLTemplate(address) == nil {
				loaded++
			}
		}
		if took := time.Since(started); loaded < 9 || took > 31*time.Second {
			t.Errorf("%d layers in %s", loaded, took)
		}
	})
}

// Without DNS, addresses that need no lookup are still checked.
func TestLayerAddressChecker_ProxiedURLTemplate(t *testing.T) {
	const listed, other = "http://192.168.1.50:8080/{z}/{x}/{y}.png", "http://192.168.1.51/{z}/{x}/{y}.png"
	synctest.Test(t, func(t *testing.T) {
		c := model.NewLayerAddressChecker(t.Context(), func(context.Context, string) ([]net.IPAddr, error) {
			t.Error("lookup after the time is used up")
			return nil, context.DeadlineExceeded
		})
		if err := c.ProxiedURLTemplate(listed); !errors.Is(err, model.ErrProxyTargetNotAllowed) {
			t.Errorf("without a check: got %v", err)
		}
		c.ProxyTarget = func(ctx context.Context, server model.TileServer) error {
			switch server.Host {
			case "192.168.1.50":
				return nil
			case "192.168.1.51":
				return model.ErrProxyTargetNotAllowed
			}
			<-ctx.Done()
			return model.ErrHostResolutionFailed
		}
		started := time.Now()
		for i := range 20 {
			if err := c.ProxiedURLTemplate("http://t" + strconv.Itoa(i) + ".example.org/{z}/{x}/{y}.png"); !errors.Is(err, model.ErrHostResolutionFailed) {
				t.Errorf("without DNS: got %v", err)
			}
		}
		if took := time.Since(started); took > 4*time.Second {
			t.Errorf("20 layers without DNS took %s", took)
		}
		if err := c.ProxiedURLTemplate(listed); err != nil {
			t.Errorf("listed address: got %v", err)
		}
		if err := c.ProxiedURLTemplate(other); !errors.Is(err, model.ErrProxyTargetNotAllowed) {
			t.Errorf("other address: got %v", err)
		}
		if err := c.URLTemplate("https://tiles.example.org/{z}/{x}/{y}.png"); !errors.Is(err, model.ErrHostResolutionFailed) {
			t.Errorf("layer the browser loads: got %v", err)
		}
	})
}

// Only a server in a private network can be loaded through the Skadia server, so
// a name counts as one only if nothing else speaks against its addresses.
func TestLayerAddressChecker_TellsPrivateNetworksApart(t *testing.T) {
	for name, tc := range map[string]struct {
		addresses []string
		private   bool
	}{
		"private":              {[]string{"192.168.1.50"}, true},
		"private and public":   {[]string{"fd00::50", "203.0.113.7"}, true},
		"loopback":             {[]string{"127.0.0.1"}, false},
		"private and loopback": {[]string{"192.168.1.50", "127.0.0.1"}, false},
		"metadata":             {[]string{"169.254.169.254"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			c := model.NewLayerAddressChecker(t.Context(), func(context.Context, string) ([]net.IPAddr, error) {
				var found []net.IPAddr
				for _, address := range tc.addresses {
					found = append(found, net.IPAddr{IP: net.ParseIP(address)})
				}
				return found, nil
			})
			err := c.URLTemplate("https://maps.example.org/{z}/{x}/{y}.png")
			if !errors.Is(err, model.ErrPrivateIPBlocked) || errors.Is(err, model.ErrPrivateNetwork) != tc.private {
				t.Errorf("got %v, private network %v", err, tc.private)
			}
		})
	}
}

// The order of the servers must not decide which error is reported.
func TestLayerAddressChecker_PrivateNetworkAmongTheServers(t *testing.T) {
	addresses := map[string]string{"lan.example.org": "192.168.1.50", "self.example.org": "127.0.0.1", "open.example.org": "203.0.113.7"}
	c := model.NewLayerAddressChecker(t.Context(), func(_ context.Context, host string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP(addresses[host])}}, nil
	})
	for servers, private := range map[string]bool{"lan,self": false, "self,lan": false, "lan,open": true, "open,lan": true} {
		err := c.URLTemplate("https://{switch:" + servers + "}.example.org/{z}/{x}/{y}.png")
		if !errors.Is(err, model.ErrPrivateIPBlocked) || errors.Is(err, model.ErrPrivateNetwork) != private {
			t.Errorf("%s: got %v, private network %v", servers, err, private)
		}
	}
}

func TestNewLayerAddress_BlockedProxyTargetAmongTheServers(t *testing.T) {
	address := model.NewLayerAddress{Context: t.Context(), ProxyTarget: func(_ context.Context, server model.TileServer) error {
		if server.Host == "127.0.0.5" {
			return model.ErrProxyTargetBlocked
		}
		return model.ErrProxyTargetNotAllowed
	}}
	for _, servers := range []string{"10,127", "127,10"} {
		err := address.ProxiedURLTemplate("http://{switch:" + servers + "}.0.0.5/{z}/{x}/{y}.png")
		if !errors.Is(err, model.ErrProxyTargetBlocked) {
			t.Errorf("%s: got %v", servers, err)
		}
	}
}
