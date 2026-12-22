package outbound

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

var (
	errDialed  = errors.New("test: dial reached")
	errRefused = errors.New("test: refused")
)

// testDialer rejects private addresses and records what it is asked.
type testDialer struct {
	Dialer
	lookups, checked, dialed []string
}

func newTestDialer(answers ...[]string) *testDialer {
	d := &testDialer{}
	d.CheckAddr = func(_ context.Context, host string, port uint16, addr netip.Addr) error {
		d.checked = append(d.checked, net.JoinHostPort(host, "")+addr.String())
		if Private.Contain(addr) || port == 81 {
			return errRefused
		}
		return nil
	}
	d.Lookup = func(_ context.Context, host string) ([]string, error) {
		d.lookups = append(d.lookups, host)
		if len(answers) == 0 {
			return nil, errors.New("no such host")
		}
		next := answers[0]
		answers = answers[1:]
		return next, nil
	}
	d.Dial = func(_ context.Context, _, address string) (net.Conn, error) {
		d.dialed = append(d.dialed, address)
		return nil, errDialed
	}
	return d
}

func TestDialer_ConnectsToFirstCheckedAddress(t *testing.T) {
	d := newTestDialer([]string{"2a00:1450::1", "45.33.0.10"})
	if _, err := d.DialContext(t.Context(), "tcp", "Files.Example.:443"); !errors.Is(err, errDialed) {
		t.Fatal(err)
	}
	if want := []string{"Files.Example."}; !slices.Equal(d.lookups, want) {
		t.Errorf("lookups = %v, want %v", d.lookups, want)
	}
	if want := []string{"files.example:2a00:1450::1", "files.example:45.33.0.10"}; !slices.Equal(d.checked, want) {
		t.Errorf("checked = %v, want %v", d.checked, want)
	}
	if want := []string{"[2a00:1450::1]:443"}; !slices.Equal(d.dialed, want) {
		t.Errorf("dialed = %v, want %v", d.dialed, want)
	}
}

func TestDialer_OneRejectedAddressRejectsTheHost(t *testing.T) {
	d := newTestDialer([]string{"45.33.0.10", "10.0.0.5"})
	if _, err := d.DialContext(t.Context(), "tcp", "files.example:443"); !errors.Is(err, errRefused) {
		t.Errorf("err = %v, want errRefused", err)
	}
	if len(d.dialed) != 0 {
		t.Errorf("dialed %v", d.dialed)
	}
}

// Every connection resolves and checks again, so a name that is public first
// and private later is rejected.
func TestDialer_ChecksEveryConnection(t *testing.T) {
	d := newTestDialer([]string{"45.33.0.10"}, []string{"10.0.0.5"})
	if _, err := d.DialContext(t.Context(), "tcp", "files.example:443"); !errors.Is(err, errDialed) {
		t.Fatal(err)
	}
	if _, err := d.DialContext(t.Context(), "tcp", "files.example:443"); !errors.Is(err, errRefused) {
		t.Errorf("err = %v, want errRefused", err)
	}
	if want := []string{"45.33.0.10:443"}; !slices.Equal(d.dialed, want) {
		t.Errorf("dialed = %v, want %v", d.dialed, want)
	}
}

func TestDialer_IPAddressNeedsNoLookup(t *testing.T) {
	d := newTestDialer()
	if _, err := d.DialContext(t.Context(), "tcp", "45.33.0.10:80"); !errors.Is(err, errDialed) {
		t.Error(err)
	}
	if _, err := d.DialContext(t.Context(), "tcp", "45.33.0.10:81"); !errors.Is(err, errRefused) {
		t.Errorf("err = %v, want errRefused for the port", err)
	}
	if _, err := d.DialContext(t.Context(), "tcp", "10.0.0.5:80"); !errors.Is(err, errRefused) {
		t.Errorf("err = %v, want errRefused", err)
	}
	if len(d.lookups) != 0 {
		t.Errorf("lookups = %v", d.lookups)
	}
}

func TestDialer_RejectsBeforeDialing(t *testing.T) {
	for _, tc := range []struct {
		name, address, want string
		answer              []string
	}{
		{"no port", "files.example", "missing port", nil},
		{"port 0", "files.example:0", "invalid port", nil},
		{"named port", "files.example:http", "invalid port", nil},
		{"forbidden name", "DB.:443", "forbidden name", nil},
		{"no address", "files.example:443", "returned no addresses", []string{}},
		{"unreadable address", "files.example:443", "invalid address", []string{"45.33.0.10", "nonsense"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newTestDialer(tc.answer)
			d.CheckHost = func(host string, _ uint16) error {
				if host == "db" {
					return errors.New("forbidden name")
				}
				return nil
			}
			if _, err := d.DialContext(t.Context(), "tcp", tc.address); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			if len(d.dialed) != 0 {
				t.Errorf("dialed %v", d.dialed)
			}
		})
	}
}

func TestDialer_LookupError(t *testing.T) {
	d := newTestDialer()
	if _, err := d.DialContext(t.Context(), "tcp", "files.example:443"); err == nil || !strings.Contains(err.Error(), "no such host") {
		t.Errorf("err = %v", err)
	}
}

func TestDialer_WithoutRuleConnectsNowhere(t *testing.T) {
	d := newTestDialer([]string{"45.33.0.10"})
	d.CheckAddr = nil
	if _, err := d.DialContext(t.Context(), "tcp", "files.example:443"); err == nil || errors.Is(err, errDialed) {
		t.Errorf("err = %v, want the missing rule reported", err)
	}
}

func TestDialer_TransportIgnoresTheProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://proxy.example:3128")
	d := newTestDialer([]string{"45.33.0.10"})
	client := &http.Client{Transport: d.Transport()}
	if _, err := client.Get("http://files.example/a"); !errors.Is(err, errDialed) {
		t.Fatal(err)
	}
	if want := []string{"files.example"}; !slices.Equal(d.lookups, want) || d.Transport().Proxy != nil {
		t.Errorf("lookups = %v, want %v and no proxy", d.lookups, want)
	}
}

func TestDialer_PreservesLookupName(t *testing.T) {
	for _, name := range []string{"Files.Example.", "Files.Example"} {
		t.Run(name, func(t *testing.T) {
			d := newTestDialer()
			var lookups, hostChecks int
			d.CheckHost = func(host string, _ uint16) error {
				hostChecks++
				if host != "files.example" {
					t.Errorf("policy host = %q, want files.example", host)
				}
				return nil
			}
			d.Lookup = func(_ context.Context, host string) ([]string, error) {
				lookups++
				if host != name {
					return nil, errors.New("test: resolver received a different name")
				}
				return []string{"45.33.0.10"}, nil
			}
			if _, err := d.DialContext(t.Context(), "tcp", net.JoinHostPort(name, "443")); !errors.Is(err, errDialed) {
				t.Fatal(err)
			}
			if lookups != 1 || hostChecks != 1 {
				t.Errorf("lookups = %d, host checks = %d, want one each", lookups, hostChecks)
			}
			if want := []string{"files.example:45.33.0.10"}; !slices.Equal(d.checked, want) {
				t.Errorf("checked = %v, want %v", d.checked, want)
			}
			if want := []string{"45.33.0.10:443"}; !slices.Equal(d.dialed, want) {
				t.Errorf("dialed = %v, want %v", d.dialed, want)
			}
		})
	}
}
