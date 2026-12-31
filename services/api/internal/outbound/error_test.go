package outbound

import (
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

func TestWithoutURL(t *testing.T) {
	cause := errors.New("test: cause")
	wrapped := fmt.Errorf("download: %w", &url.Error{Op: "Get", URL: "https://files.example/a?token=secret", Err: cause})
	if got := WithoutURL(wrapped); got != cause {
		t.Errorf("err = %v, want the cause only", got)
	}
	if got := WithoutURL(cause); got != cause {
		t.Errorf("err = %v, want it unchanged", got)
	}
	for _, address := range []string{
		"https://" + net.JoinHostPort("files.example", "x") + "/a?token=secret",
		"https://user:sec/ret@files.example/",
	} {
		_, err := url.Parse(address)
		if got := WithoutURL(err); got == nil || strings.Contains(got.Error(), "sec") {
			t.Errorf("%s: err = %v", address, got)
		}
	}
}

// The client quotes the target of a redirect it cannot read, and a service may
// repeat the parameters of the request in it.
func TestWithoutURL_UnreadableRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://files.example:port/b?"+r.URL.RawQuery)
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL + "/a?token=secret")
	if err == nil {
		resp.Body.Close()
		t.Fatal("the redirect was followed")
	}
	if got := WithoutURL(err); got != errInvalidRedirect {
		t.Errorf("err = %v, want %v", got, errInvalidRedirect)
	}
}

// The client quotes what it cannot read of a response, and a service may repeat
// the request in it.
func TestWithoutURL_UnreadableResponse(t *testing.T) {
	for name, answer := range map[string]string{
		"no HTTP":           "%s\r\n\r\n",
		"status":            "HTTP/1.1 %s\r\n\r\n",
		"header":            "HTTP/1.1 200 OK\r\n%s\r\n\r\n",
		"transfer encoding": "HTTP/1.1 200 OK\r\nTransfer-Encoding: %s\r\n\r\n",
		"content length":    "HTTP/1.1 200 OK\r\nContent-Length: %s\r\n\r\n",
		"content lengths":   "HTTP/1.1 200 OK\r\nContent-Length: 1\r\nContent-Length: %s\r\n\r\n",
		"trailer":           "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n%s\r\n\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				_, _ = fmt.Fprintf(conn, answer, r.URL.RawQuery)
			}))
			defer srv.Close()
			resp, err := srv.Client().Get(srv.URL + "/a?token=secret")
			if err == nil {
				_, err = io.ReadAll(resp.Body)
				resp.Body.Close()
			}
			if err == nil {
				t.Fatal("the response was read")
			}
			if got := WithoutURL(err); got != errInvalidResponse {
				t.Errorf("err = %v, want %v", got, errInvalidResponse)
			}
		})
	}
}

// A connection that breaks is told apart from a response that cannot be read.
func TestWithoutURL_BrokenConnection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 200")
		conn.Close()
	}))
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL)
	if err == nil {
		resp.Body.Close()
		t.Fatal("the response was read")
	}
	if got := WithoutURL(err); !errors.Is(got, io.ErrUnexpectedEOF) {
		t.Errorf("err = %v, want %v", got, io.ErrUnexpectedEOF)
	}
}

// HTTP/2 quotes the reason for closing a connection and the name of an invalid
// header field.
func TestWithoutURL_HTTP2(t *testing.T) {
	const secret = "Secret-Token"
	for name, tc := range map[string]struct {
		answer func(*http2.Framer) error
		want   error
	}{
		"closed": {func(f *http2.Framer) error {
			return f.WriteGoAway(1, http2.ErrCodeProtocol, []byte("refused "+secret))
		}, errClosedByServer},
		"header": {func(f *http2.Framer) error {
			var block bytes.Buffer
			encoder := hpack.NewEncoder(&block)
			for _, field := range []hpack.HeaderField{{Name: ":status", Value: "200"}, {Name: secret, Value: "x"}} {
				if err := encoder.WriteField(field); err != nil {
					return err
				}
			}
			return f.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, BlockFragment: block.Bytes(), EndStream: true, EndHeaders: true})
		}, errInvalidResponse},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewUnstartedServer(nil)
			srv.TLS = &tls.Config{NextProtos: []string{"h2"}}
			srv.Config.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){
				"h2": func(_ *http.Server, conn *tls.Conn, _ http.Handler) {
					if _, err := io.ReadFull(conn, make([]byte, len(http2.ClientPreface))); err != nil {
						t.Error(err)
						return
					}
					framer := http2.NewFramer(conn, conn)
					if err := framer.WriteSettings(); err != nil {
						t.Error(err)
						return
					}
					for {
						frame, err := framer.ReadFrame()
						if err != nil {
							return
						}
						if _, request := frame.(*http2.HeadersFrame); request {
							if err := tc.answer(framer); err != nil {
								t.Error(err)
							}
							if tc.want == errClosedByServer {
								return
							}
						}
					}
				},
			}
			srv.StartTLS()
			defer srv.Close()
			client := srv.Client()
			client.Transport.(*http.Transport).ForceAttemptHTTP2 = true
			resp, err := client.Get(srv.URL)
			if err == nil {
				resp.Body.Close()
				t.Fatal("the response was read")
			}
			// Otherwise the test says nothing about these errors.
			if !strings.Contains(err.Error(), secret) {
				t.Fatalf("err = %v, want one that quotes the server", err)
			}
			if got := WithoutURL(err); got != tc.want {
				t.Errorf("err = %v, want %v", got, tc.want)
			}
		})
	}
}
