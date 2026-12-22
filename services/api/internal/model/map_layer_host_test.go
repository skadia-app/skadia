package model

import (
	"errors"
	"testing"
)

func TestBrowserHost(t *testing.T) {
	cases := []struct {
		host, name, ip string
		err            error
	}{
		{host: "tiles.example.org", name: "tiles.example.org"},
		{host: "Tiles.Example.ORG.", name: "tiles.example.org"},
		{host: "localhost.", name: "localhost"},
		{host: "127.0.0.1", ip: "127.0.0.1"},
		{host: "127.0.0.1.", ip: "127.0.0.1"},
		{host: "127.1", ip: "127.0.0.1"},
		{host: "10.1", ip: "10.0.0.1"},
		{host: "192.168.1", ip: "192.168.0.1"},
		{host: "2130706433", ip: "127.0.0.1"},
		{host: "0x7f000001", ip: "127.0.0.1"},
		{host: "0X7F.1", ip: "127.0.0.1"},
		{host: "0177.0.0.1", ip: "127.0.0.1"},
		{host: "0x", ip: "0.0.0.0"},
		{host: "203.0.113.10", ip: "203.0.113.10"},
		{host: "::1", ip: "::1"},
		{host: "::ffff:127.0.0.1", ip: "127.0.0.1"},
		// Fullwidth digits and dots map to ASCII, as in browsers.
		{host: "１２７．０．０．１", ip: "127.0.0.1"},
		// Not a number in the last label: a name, as in browsers.
		{host: "0x1g", name: "0x1g"},
		{host: "1.2.3.example", name: "1.2.3.example"},
		// Ends in a number but no valid IPv4 address.
		{host: "1.2.3.4.5", err: ErrInvalidHost},
		{host: "256.1.1.1", err: ErrInvalidHost},
		{host: "1.2.3.256", err: ErrInvalidHost},
		{host: "4294967296", err: ErrInvalidHost},
		{host: "09.1.1.1", err: ErrInvalidHost},
		{host: "1..1", err: ErrInvalidHost},
		{host: "fe80::1%eth0", err: ErrInvalidHost},
		{host: ".", err: ErrInvalidHost},
		{host: "...", err: ErrInvalidHost},
		// Characters that no host name can contain, also after the mapping.
		{host: "tiles example.org", err: ErrInvalidHost},
		{host: "tiles\u00a0a.example.org", err: ErrInvalidHost},
		{host: "tiles\u3000a.example.org", err: ErrInvalidHost},
		{host: "tiles.example.org\uff0fpath", err: ErrInvalidHost},
		{host: "user\uff20example.org", err: ErrInvalidHost},
		{host: "a..example.org", name: "a..example.org"},
	}
	for _, c := range cases {
		name, ip, err := browserHost(c.host)
		if !errors.Is(err, c.err) {
			t.Errorf("%q: err = %v, want %v", c.host, err, c.err)
			continue
		}
		if c.err != nil {
			continue
		}
		gotIP := ""
		if ip != nil {
			gotIP = ip.String()
		}
		if name != c.name || gotIP != c.ip {
			t.Errorf("%q: got name %q ip %q, want name %q ip %q", c.host, name, gotIP, c.name, c.ip)
		}
	}
}
