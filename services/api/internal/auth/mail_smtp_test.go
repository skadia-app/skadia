package auth

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"fmt"
	"maps"
	"math/big"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gomail "github.com/wneessen/go-mail"

	"github.com/skadia-app/skadia/services/api/internal/settings"
)

const (
	testSMTPHost     = "mail.example.test"
	testSMTPUser     = "sender"
	testSMTPPassword = "invented-password"
)

// fakeSMTPServer is a mail server of the tests. It records who signed in and
// what it accepted.
type fakeSMTPServer struct {
	// auth is what it advertises after AUTH; empty means no sign-in.
	auth string
	// startTLS offers STARTTLS, implicitTLS speaks TLS from the first byte.
	startTLS, implicitTLS bool
	// hangUp ends the connection as soon as a mail is accepted.
	hangUp bool
	// refuse has the answer to commands the server refuses.
	refuse map[string]string
	// on is called for every command.
	on func(command string)

	listener net.Listener
	tls      *tls.Config
	roots    *x509.CertPool

	mu      sync.Mutex
	dialled []string // addresses the client asked for
	logins  []string // "<mechanism> <user> <password> tls=<bool>"
	mails   int
}

func startFakeSMTPServer(t *testing.T, s *fakeSMTPServer) *fakeSMTPServer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: testSMTPHost}, DNSNames: []string{testSMTPHost},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	s.roots = x509.NewCertPool()
	s.roots.AddCert(cert)
	s.tls = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
	s.listener, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var connections sync.WaitGroup
	connections.Go(func() {
		for {
			conn, err := s.listener.Accept()
			if err != nil {
				return
			}
			connections.Go(func() { s.serve(conn) })
		}
	})
	t.Cleanup(func() {
		_ = s.listener.Close()
		connections.Wait()
	})
	return s
}

func (s *fakeSMTPServer) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	encrypted := s.implicitTLS
	if encrypted {
		conn = tls.Server(conn, s.tls)
	}
	in := bufio.NewReader(conn)
	reply := func(lines ...string) { _, _ = fmt.Fprintf(conn, "%s\r\n", strings.Join(lines, "\r\n")) }
	read := func() (string, bool) {
		line, err := in.ReadString('\n')
		return strings.TrimRight(line, "\r\n"), err == nil
	}
	decode := func(raw string) string {
		plain, _ := base64.StdEncoding.DecodeString(raw)
		return string(plain)
	}
	login := func(mechanism, user, password string) {
		s.mu.Lock()
		s.logins = append(s.logins, fmt.Sprintf("%s %s %s tls=%t", mechanism, user, password, encrypted))
		s.mu.Unlock()
		reply("235 ok")
	}
	reply("220 " + testSMTPHost)
	for {
		line, ok := read()
		if !ok {
			return
		}
		verb, rest, _ := strings.Cut(line, " ")
		if s.on != nil {
			s.on(verb)
		}
		if answer := s.refuse[verb]; answer != "" {
			reply(answer)
			continue
		}
		switch strings.ToUpper(verb) {
		case "EHLO":
			lines := []string{testSMTPHost}
			if s.startTLS && !encrypted {
				lines = append(lines, "STARTTLS")
			}
			if s.auth != "" {
				lines = append(lines, "AUTH "+s.auth)
			}
			for i := range lines {
				separator := "-"
				if i == len(lines)-1 {
					separator = " "
				}
				lines[i] = "250" + separator + lines[i]
			}
			reply(lines...)
		case "STARTTLS":
			reply("220 go")
			conn, encrypted = tls.Server(conn, s.tls), true
			in = bufio.NewReader(conn)
		case "AUTH":
			mechanism, initial, _ := strings.Cut(rest, " ")
			switch {
			case !slices.Contains(strings.Fields(s.auth), mechanism):
				reply("504 mechanism not supported")
			case mechanism == "PLAIN":
				parts := strings.Split(decode(initial), "\x00")
				login(mechanism, parts[1], parts[2])
			case mechanism == "LOGIN":
				reply("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
				user, _ := read()
				reply("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
				password, _ := read()
				login(mechanism, decode(user), decode(password))
			case mechanism == "CRAM-MD5":
				reply("334 " + base64.StdEncoding.EncodeToString([]byte("<1@"+testSMTPHost+">")))
				answer, _ := read()
				user, _, _ := strings.Cut(decode(answer), " ")
				login(mechanism, user, "hidden")
			default:
				reply("504 mechanism not supported")
			}
		case "DATA":
			reply("354 go")
			for {
				if line, ok = read(); !ok {
					return
				} else if line == "." {
					break
				}
			}
			s.mu.Lock()
			s.mails++
			s.mu.Unlock()
			reply("250 accepted")
			if s.hangUp {
				return
			}
		case "QUIT":
			reply("221 bye")
			return
		default:
			reply("250 ok")
		}
	}
}

// mailer returns a mailer whose connections all end at the server, whatever
// host and port the settings name.
func (s *fakeSMTPServer) mailer(values map[string]string) *Mailer {
	all := map[string]string{
		"app.name": "Skadia", "app.url": "https://fit.example.test",
		"smtp.host": testSMTPHost, "smtp.port": "587", "smtp.from": "noreply@example.test", "smtp.tls": "starttls",
		"smtp.username": testSMTPUser, "smtp.password": testSMTPPassword,
	}
	maps.Copy(all, values)
	config := &tls.Config{RootCAs: s.roots, ServerName: testSMTPHost, MinVersion: tls.VersionTLS12}
	m := NewMailer(settings.NewStoreForTest(all))
	m.smtpOptions = []gomail.Option{
		gomail.WithTLSConfig(config),
		gomail.WithDialContextFunc(func(ctx context.Context, network, address string) (net.Conn, error) {
			s.mu.Lock()
			s.dialled = append(s.dialled, address)
			s.mu.Unlock()
			conn, err := new(net.Dialer).DialContext(ctx, network, s.listener.Addr().String())
			if err == nil && all["smtp.tls"] == "ssl" {
				conn = tls.Client(conn, config)
			}
			return conn, err
		}),
	}
	return m
}

func (s *fakeSMTPServer) send(t *testing.T, values map[string]string) error {
	t.Helper()
	return s.mailer(values).SendTestEmail("recipient@example.test", DefaultEmailLocale, "ada")
}

func TestSMTPSignIn(t *testing.T) {
	t.Parallel()
	const (
		plain = "PLAIN " + testSMTPUser + " " + testSMTPPassword
		login = "LOGIN " + testSMTPUser + " " + testSMTPPassword
	)
	for _, tc := range []struct {
		name     string
		server   *fakeSMTPServer
		settings map[string]string
		login    string // "" means that the mail is not sent
		address  string // "" means that there is no connection
	}{
		{"PLAIN after STARTTLS", &fakeSMTPServer{startTLS: true, auth: "PLAIN LOGIN"}, nil, plain + " tls=true", testSMTPHost + ":587"},
		{"PLAIN stays the first choice", &fakeSMTPServer{startTLS: true, auth: "NTLM CRAM-MD5 SCRAM-SHA-256 LOGIN PLAIN"}, nil, plain + " tls=true", testSMTPHost + ":587"},
		{"only LOGIN", &fakeSMTPServer{startTLS: true, auth: "LOGIN"}, nil, login + " tls=true", testSMTPHost + ":587"},
		{"only LOGIN with implicit TLS", &fakeSMTPServer{implicitTLS: true, auth: "LOGIN"}, map[string]string{"smtp.tls": "ssl", "smtp.port": "465"}, login + " tls=true", testSMTPHost + ":465"},
		{"neither PLAIN nor LOGIN", &fakeSMTPServer{startTLS: true, auth: "XOAUTH2 CRAM-MD5"}, nil, "CRAM-MD5 " + testSMTPUser + " hidden tls=true", testSMTPHost + ":587"},
		{"STARTTLS on port 25", &fakeSMTPServer{startTLS: true, auth: "PLAIN"}, map[string]string{"smtp.port": "25"}, plain + " tls=true", testSMTPHost + ":25"},
		{"STARTTLS not offered", &fakeSMTPServer{auth: "PLAIN LOGIN"}, nil, "", testSMTPHost + ":587"},
		{"no TLS", &fakeSMTPServer{auth: "PLAIN LOGIN"}, map[string]string{"smtp.tls": "none", "smtp.port": "25"}, "", ""},
		// These methods hide the password, but what they send can be used to guess it.
		{"no TLS and only other methods", &fakeSMTPServer{auth: "SCRAM-SHA-256 CRAM-MD5"}, map[string]string{"smtp.tls": "none"}, "", ""},
		{"no TLS allowed", &fakeSMTPServer{auth: "PLAIN LOGIN"}, map[string]string{"smtp.tls": "none", "smtp.port": "25", "smtp.allow_unencrypted_auth": "true"}, plain + " tls=false", testSMTPHost + ":25"},
		{"no TLS allowed, only LOGIN", &fakeSMTPServer{auth: "LOGIN"}, map[string]string{"smtp.tls": "none", "smtp.allow_unencrypted_auth": "true"}, login + " tls=false", testSMTPHost + ":587"},
		{"STARTTLS stays mandatory when no TLS is allowed", &fakeSMTPServer{auth: "PLAIN LOGIN"}, map[string]string{"smtp.allow_unencrypted_auth": "true"}, "", testSMTPHost + ":587"},
		{"no TLS on this machine", &fakeSMTPServer{auth: "PLAIN"}, map[string]string{"smtp.tls": "none", "smtp.host": "localhost", "smtp.port": "25"}, plain + " tls=false", "localhost:25"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := startFakeSMTPServer(t, tc.server)
			err := s.send(t, tc.settings)
			s.mu.Lock()
			defer s.mu.Unlock()
			if tc.login == "" {
				if err == nil || s.mails != 0 || len(s.logins) != 0 {
					t.Errorf("error %v, %d mails, sign-ins %q; want a refusal without a sign-in", err, s.mails, s.logins)
				}
			} else if err != nil || s.mails != 1 || !slices.Equal(s.logins, []string{tc.login}) {
				t.Errorf("error %v, %d mails, sign-ins %q; want one mail after %q", err, s.mails, s.logins, tc.login)
			}
			if addresses := slices.Compact(s.dialled); tc.address == "" && len(addresses) != 0 || tc.address != "" && !slices.Equal(addresses, []string{tc.address}) {
				t.Errorf("connections to %q, want %q", addresses, tc.address)
			}
		})
	}
}

// What goes wrong after the server accepted the mail does not send it again.
func TestSMTPAcceptedMailIsSentOnce(t *testing.T) {
	t.Parallel()
	s := startFakeSMTPServer(t, &fakeSMTPServer{startTLS: true, auth: "PLAIN", hangUp: true})
	err := s.send(t, nil)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil || s.mails != 1 {
		t.Errorf("error %v, the server accepted %d mails, want 1", err, s.mails)
	}
}

// A refusal for good is not repeated at once: wrong passwords can lock the account.
func TestSMTPRepeatsOnlyTemporaryErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		command, answer string
		attempts        int
	}{
		{"AUTH", "535 5.7.8 wrong user name or password", 1},
		{"RCPT", "550 5.1.1 no such user", 1},
		{"RCPT", "451 4.7.1 try again later", 3},
	} {
		t.Run(tc.answer[:3], func(t *testing.T) {
			t.Parallel()
			var attempts atomic.Int32
			s := startFakeSMTPServer(t, &fakeSMTPServer{startTLS: true, auth: "PLAIN", refuse: map[string]string{tc.command: tc.answer}, on: func(command string) {
				if command == tc.command {
					attempts.Add(1)
				}
			}})
			if err := s.send(t, nil); err == nil || !strings.Contains(err.Error(), tc.answer[:3]) || int(attempts.Load()) != tc.attempts {
				t.Errorf("error %v after %d attempts, want %d", err, attempts.Load(), tc.attempts)
			}
		})
	}
}

// A stop prevents a mail that has not begun and lets one finish that has. Nothing
// but the goodbye follows it, so the stop has time left to store the result.
func TestSMTPStopDuringConversation(t *testing.T) {
	t.Parallel()
	for command, want := range map[string][]string{
		"AUTH": {"EHLO", "STARTTLS", "EHLO", "AUTH", "QUIT"},
		"DATA": {"EHLO", "STARTTLS", "EHLO", "AUTH", "MAIL", "RCPT", "DATA", "QUIT"},
	} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			var mu sync.Mutex
			var commands []string
			s := startFakeSMTPServer(t, &fakeSMTPServer{startTLS: true, auth: "PLAIN", on: func(c string) {
				mu.Lock()
				defer mu.Unlock()
				commands = append(commands, c)
				if c == command {
					stop()
				}
			}})
			err := s.mailer(nil).sendRaw(ctx, "recipient@example.test", "subject", "test", "<p>x</p>", "x")
			mu.Lock()
			defer mu.Unlock()
			if sent := command == "DATA"; (err == nil) != sent || !slices.Equal(commands, want) {
				t.Errorf("error %v, commands %q, want %q", err, commands, want)
			}
		})
	}
}

// A stop ends the retries, so that the queue can release the mail in time.
func TestSMTPStopEndsRetries(t *testing.T) {
	t.Parallel()
	s := startFakeSMTPServer(t, &fakeSMTPServer{})
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	m, attempts := s.mailer(nil), 0
	m.smtpOptions = append(m.smtpOptions, gomail.WithDialContextFunc(func(context.Context, string, string) (net.Conn, error) {
		attempts++
		stop()
		return nil, net.ErrClosed
	}))
	if err := m.sendRaw(ctx, "recipient@example.test", "subject", "test", "<p>x</p>", "x"); err == nil || attempts != 1 {
		t.Errorf("error %v after %d attempts, want one failed attempt", err, attempts)
	}
}

// A method that hides the password goes before PLAIN when TLS is off.
func TestSMTPMethodsWithoutTLS(t *testing.T) {
	methods := smtpAuthMethods(settings.SMTPDeliveryConfig{Host: testSMTPHost, TLSMode: "none", HasAuth: true, AllowUnencryptedAuth: true})
	plain := slices.Index(methods, gomail.SMTPAuthPlainNoEnc)
	for _, hidden := range []gomail.SMTPAuthType{gomail.SMTPAuthSCRAMSHA256, gomail.SMTPAuthSCRAMSHA1, gomail.SMTPAuthCramMD5} {
		if i := slices.Index(methods, hidden); i < 0 || i > plain {
			t.Errorf("%s is not tried before PLAIN: %v", hidden, methods)
		}
	}
}

// Without a user name there is no sign-in, with and without TLS.
func TestSMTPWithoutSignIn(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"none", "starttls"} {
		s := startFakeSMTPServer(t, &fakeSMTPServer{startTLS: true, auth: "PLAIN"})
		if err := s.send(t, map[string]string{"smtp.tls": mode, "smtp.username": "", "smtp.password": ""}); err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		if s.mails != 1 || len(s.logins) != 0 {
			t.Errorf("%s: %d mails, sign-ins %q", mode, s.mails, s.logins)
		}
		s.mu.Unlock()
	}
}
