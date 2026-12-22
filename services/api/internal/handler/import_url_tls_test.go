package handler

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestImportURLClient_HTTPSRedirectKeepsTargetIdentity(t *testing.T) {
	good, trusted := importURLTLSCertificate(t, "download.example", nil)
	wrong, _ := importURLTLSCertificate(t, "other.example", &good)
	for _, tc := range []struct {
		name  string
		cert  tls.Certificate
		valid bool
	}{
		{"target certificate", good, true},
		{"wrong certificate", wrong, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type observed struct {
				target    bool
				host, sni string
				err       error
			}
			results := make(chan observed, 2)
			var mu sync.Mutex
			var lookups, peers []string
			client := newImportURLClient(
				func(_ context.Context, host string) ([]string, error) {
					mu.Lock()
					lookups = append(lookups, host)
					mu.Unlock()
					switch host {
					case "redirect.example":
						return []string{"192.0.2.10"}, nil
					case "download.example":
						return []string{"198.51.100.20"}, nil
					default:
						return nil, fmt.Errorf("unexpected lookup: %s", host)
					}
				},
				func(_ context.Context, network, address string) (net.Conn, error) {
					mu.Lock()
					peers = append(peers, address)
					mu.Unlock()
					target := address == "198.51.100.20:443"
					if network != "tcp" || (!target && address != "192.0.2.10:80") {
						return nil, fmt.Errorf("unexpected checked peer: %s %s", network, address)
					}
					c, s := net.Pipe()
					t.Cleanup(func() { _ = c.Close(); _ = s.Close() })
					go func() {
						defer func() { _ = s.Close() }()
						o := observed{target: target}
						defer func() { results <- o }()
						conn := s
						if target {
							server := tls.Server(s, &tls.Config{
								Certificates: []tls.Certificate{tc.cert},
								GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
									o.sni = hello.ServerName
									return nil, nil
								},
							})
							if o.err = server.HandshakeContext(t.Context()); o.err != nil {
								return
							}
							conn = server
						}
						req, err := http.ReadRequest(bufio.NewReader(conn))
						if err != nil {
							o.err = err
							return
						}
						o.host = req.Host
						_ = req.Body.Close()
						response := "HTTP/1.1 302 Found\r\nLocation: https://download.example/archive.fit\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
						if target {
							response = "HTTP/1.1 200 OK\r\nContent-Length: 7\r\nConnection: close\r\n\r\nfixture"
						}
						_, o.err = io.WriteString(conn, response)
					}()
					return c, nil
				})
			t.Cleanup(client.CloseIdleConnections)
			roots := x509.NewCertPool()
			roots.AddCert(trusted)
			transport := client.Transport.(*http.Transport)
			if transport.TLSClientConfig == nil {
				transport.TLSClientConfig = &tls.Config{}
			} else {
				transport.TLSClientConfig = transport.TLSClientConfig.Clone()
			}
			transport.TLSClientConfig.RootCAs = roots
			// A uses HTTP so B is the only trusted certificate. Neither the URL
			// hostname nor TLS ServerName is replaced with the checked IP.
			resp, err := client.Get("http://redirect.example/archive.fit")
			if tc.valid {
				if err != nil {
					t.Fatal(err)
				}
				body, readErr := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if readErr != nil || resp.StatusCode != http.StatusOK || string(body) != "fixture" {
					t.Fatalf("response: status=%d body=%q error=%v", resp.StatusCode, body, readErr)
				}
			} else {
				if resp != nil {
					_ = resp.Body.Close()
				}
				var verification *tls.CertificateVerificationError
				var hostname x509.HostnameError
				if !errors.As(err, &verification) || !errors.As(err, &hostname) {
					t.Fatalf("error = %v, want TLS hostname verification failure", err)
				}
			}
			mu.Lock()
			gotLookups, gotPeers := slices.Clone(lookups), slices.Clone(peers)
			mu.Unlock()
			if !slices.Equal(gotLookups, []string{"redirect.example", "download.example"}) ||
				!slices.Equal(gotPeers, []string{"192.0.2.10:80", "198.51.100.20:443"}) {
				t.Fatalf("lookups=%v checked peers=%v", gotLookups, gotPeers)
			}
			for range 2 {
				o := <-results
				if !o.target {
					if o.err != nil || o.host != "redirect.example" {
						t.Fatalf("redirect origin: %+v", o)
					}
					continue
				}
				if o.sni != "download.example" {
					t.Errorf("target SNI = %q", o.sni)
				}
				if tc.valid && (o.err != nil || o.host != "download.example") {
					t.Errorf("target request: %+v", o)
				}
				if !tc.valid && o.host != "" {
					t.Errorf("HTTP reached a server with the wrong certificate: %+v", o)
				}
			}
		})
	}
}

func importURLTLSCertificate(t *testing.T, name string, issuer *tls.Certificate) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		DNSNames:     []string{name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	parent, signer := template, any(key)
	if issuer == nil {
		// Only B is trusted; it also signs the wrong-host negative fixture.
		template.IsCA = true
		template.BasicConstraintsValid = true
		template.KeyUsage |= x509.KeyUsageCertSign
	} else {
		parent, signer = issuer.Leaf, issuer.PrivateKey
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, leaf
}
