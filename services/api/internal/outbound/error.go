package outbound

import (
	"errors"
	"io"
	"net"
	"net/textproto"
	"net/url"
	"strings"
)

var (
	errInvalidAddress  = errors.New("invalid address")
	errInvalidRedirect = errors.New("redirect to an invalid address")
	errInvalidResponse = errors.New("not a valid HTTP response")
	errClosedByServer  = errors.New("the server closed the connection")
)

// WithoutURL removes the address from an error of an HTTP client or of
// url.Parse, which repeat it in full or in part: it may contain a key or
// password. It also removes what the client quotes of a response it cannot read or
// of the reason a server gives for closing the connection, because a server may
// repeat the request there.
func WithoutURL(err error) error {
	if withURL, ok := errors.AsType[*url.Error](err); ok {
		switch {
		case withURL.Op == "parse":
			return errInvalidAddress
		// The client has no error value for it, only a text with the address.
		case strings.HasPrefix(withURL.Err.Error(), "failed to parse Location header"):
			return errInvalidRedirect
		}
		err = withURL.Err
	}
	switch {
	case quotesResponse(err):
		return errInvalidResponse
	// The type of this HTTP/2 error is internal to the client.
	case err != nil && strings.Contains(err.Error(), "http2: server sent GOAWAY"):
		return errClosedByServer
	}
	return err
}

// quotesResponse reports whether the error is about the content of a response.
func quotesResponse(err error) bool {
	if _, ok := errors.AsType[textproto.ProtocolError](err); ok {
		return true
	}
	if err == nil {
		return false
	}
	text := err.Error()
	// HTTP/2 names an invalid header field in quotes.
	if strings.Contains(text, "stream error: ") && strings.Contains(text, `"`) {
		return true
	}
	// The client puts this before every error in reading the status and the
	// header, also when the connection was closed.
	if !strings.HasPrefix(text, "net/http: HTTP/1.x transport connection broken") {
		return false
	}
	_, network := errors.AsType[net.Error](err)
	return !network && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF)
}
