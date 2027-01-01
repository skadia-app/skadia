// Package garminapi reads from the Garmin Connect Personal API, which gives
// people access to the data of their own Garmin account with a key they create
// there.
//
// The package only asks and checks the form of the answers. It does not wait,
// repeat or interpret: whether a missing file means "none" or "not yet" is up to
// the caller. Missing values stay missing and never become 0. An object without
// any value is returned as nil and a list without entries as an empty one. The
// entries of a list are not checked and can be without any value. A single value
// of another type than documented counts as missing.
//
// Each operation says whether it was tried with a real account or follows
// Garmin's published description only.
package garminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"
)

const (
	baseURL = "https://personal.connectapi.garmin.com"

	tokenLimit  = 64 << 10
	answerLimit = 32 << 20

	answerTimeout = time.Minute
	fileTimeout   = 5 * time.Minute
)

// Client talks to Garmin. It is safe for concurrent use.
type Client struct {
	base string
	// Used directly: an http.Client would follow redirects, and the token must not
	// reach another server.
	transport http.RoundTripper
}

// New returns a client for the server of all accounts outside China.
func New() *Client {
	return At(baseURL, http.DefaultTransport)
}

// At returns a client for a stand-in of Garmin's server in a test.
func At(base string, transport http.RoundTripper) *Client {
	return &Client{base: base, transport: transport}
}

// Session reads the data of one account. It is safe for concurrent use. After
// about a day Garmin answers ErrRejected, and Open starts a new one.
type Session struct {
	client *Client
	// A function, so that printing a session never shows the token.
	authorize func(http.Header)
}

// Open exchanges the key of an account for access to its data. Tried with a
// real account, except with a rejected key.
func (c *Client) Open(ctx context.Context, key string) (*Session, error) {
	key = strings.TrimSpace(key)
	if !headerSafe(key) {
		return nil, ErrRejected
	}
	body, err := c.do(ctx, http.MethodPost, "/personalapitoken-service/personal-api/personal-api-key/token", nil,
		authorization("ApiKey", key), tokenLimit, answerTimeout)
	if err != nil {
		return nil, err
	}
	token := strings.TrimSpace(string(body))
	if !headerSafe(token) {
		return nil, fmt.Errorf("%w: no token", ErrUnexpected)
	}
	return &Session{client: c, authorize: authorization("Bearer", token)}, nil
}

func authorization(scheme, secret string) func(http.Header) {
	return func(h http.Header) { h.Set("Authorization", scheme+" "+secret) }
}

// headerSafe reports whether a key or token is one word of printable ASCII.
func headerSafe(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool { return r <= ' ' || r > '~' }) < 0
}

// do sends a request and returns the whole answer, or nothing for the status
// 204.
func (c *Client) do(caller context.Context, method, path string, query url.Values, authorize func(http.Header), limit int64, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(caller, timeout)
	defer cancel()
	address := c.base + path
	if len(query) > 0 {
		address += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, address, http.NoBody)
	if err != nil {
		return nil, requestError(caller, ctx, ErrInvalidRequest, err)
	}
	authorize(req.Header)
	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return nil, requestError(caller, ctx, ErrUnreachable, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNoContent:
		return nil, nil
	case resp.StatusCode != http.StatusOK:
		return nil, statusError(resp)
	case resp.ContentLength > limit:
		return nil, ErrTooLarge
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, requestError(caller, ctx, ErrInterrupted, err)
	}
	if int64(len(body)) > limit {
		return nil, ErrTooLarge
	}
	return body, nil
}

// answer asks for JSON. data is false when Garmin has none (204).
func (s *Session) answer(ctx context.Context, path string, query url.Values, opening byte, into any) (data bool, err error) {
	body, err := s.client.do(ctx, http.MethodGet, path, query, s.authorize, answerLimit, answerTimeout)
	if err != nil || body == nil {
		return false, err
	}
	if start := bytes.TrimLeft(body, " \t\r\n"); len(start) == 0 || start[0] != opening {
		return false, fmt.Errorf("%w: another kind of content", ErrUnexpected)
	}
	if err := decode(body, into); err != nil {
		// Its text quotes the answer.
		return false, fmt.Errorf("%w: invalid JSON", ErrUnexpected)
	}
	return true, nil
}

func getList[T any](ctx context.Context, s *Session, path string, query url.Values) ([]T, error) {
	var list []T
	_, err := s.answer(ctx, path, query, '[', &list)
	return list, err
}

func getObject[T any](ctx context.Context, s *Session, path string, query url.Values) (*T, error) {
	object := new(T)
	if data, err := s.answer(ctx, path, query, '{', object); err != nil || !data || !hasValue(reflect.ValueOf(object)) {
		return nil, err
	}
	return object, nil
}

// hasValue reports whether an answer contains anything but null, empty text and
// empty lists.
func hasValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Pointer:
		// A pointer to a simple value is set for 0 and false too.
		return !v.IsNil() && (v.Elem().Kind() != reflect.Struct || hasValue(v.Elem()))
	case reflect.Struct:
		for _, field := range v.Fields() {
			if hasValue(field) {
				return true
			}
		}
		return false
	case reflect.Slice:
		if v.Type() == reflect.TypeFor[json.RawMessage]() {
			return v.Len() > 0 && string(v.Bytes()) != "null"
		}
		for i := range v.Len() {
			if hasValue(v.Index(i)) {
				return true
			}
		}
		return false
	case reflect.Map:
		for _, value := range v.Seq2() {
			if hasValue(value) {
				return true
			}
		}
		return false
	default:
		return !v.IsZero()
	}
}

// day formats the calendar day of t in its own time zone.
func day(t time.Time) string { return t.Format(time.DateOnly) }

// period formats the days from first to last, both included. most is the
// longest period in days that Garmin documents, 0 if none. Garmin seems to count
// the nights between and then accepts a day more, which is not relied on.
func period(first, last time.Time, most int) (from, to string, err error) {
	from, to = day(first), day(last)
	// Counted in UTC, where every day has 24 hours.
	a, errA := time.Parse(time.DateOnly, from)
	b, errB := time.Parse(time.DateOnly, to)
	if errA != nil || errB != nil {
		return "", "", fmt.Errorf("%w: date outside the calendar", ErrInvalidRequest)
	}
	days := int(b.Sub(a)/(24*time.Hour)) + 1
	if days < 1 || most > 0 && days > most {
		return "", "", fmt.Errorf("%w: period of %d days", ErrInvalidRequest, days)
	}
	return from, to, nil
}
