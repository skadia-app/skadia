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
)

// WithoutURL removes the address from an error of an HTTP client or of
// url.Parse, which repeat it in full or in part: it may contain a key or
// password. It also removes what the client quotes of a response it cannot read,
// because a server may repeat the request there.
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
	if quotesResponse(err) {
		return errInvalidResponse
	}
	return err
}

// quotesResponse reports whether the error is about the content of a response.
func quotesResponse(err error) bool {
	if _, ok := errors.AsType[textproto.ProtocolError](err); ok {
		return true
	}
	// The client puts this before every error in reading the status and the
	// header, also when the connection was closed.
	if err == nil || !strings.HasPrefix(err.Error(), "net/http: HTTP/1.x transport connection broken") {
		return false
	}
	_, network := errors.AsType[net.Error](err)
	return !network && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF)
}
