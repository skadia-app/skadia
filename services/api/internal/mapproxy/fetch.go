package mapproxy

import (
	"fmt"
	"time"
)

// Codes of Error, stable for the web interface.
const (
	CodeNotFound   = "tile_not_found"
	CodeNotAllowed = "proxy_target_not_allowed"
	CodeBlocked    = "proxy_target_blocked"
	// CodeBusy is for a tile that waited in vain for its turn.
	CodeBusy        = "tile_proxy_busy"
	CodeTimeout     = "tile_upstream_timeout"
	CodeCertificate = "tile_upstream_certificate"
	CodeNoHTTPS     = "tile_upstream_no_https"
	CodeRedirect    = "tile_upstream_redirect"
	CodeStatus      = "tile_upstream_status"
	CodeNoImage     = "tile_upstream_no_image"
	CodeTooLarge    = "tile_upstream_too_large"
	CodeAddress     = "tile_address_invalid"
)

// Error says why there is no tile. Error() names neither path nor parameters of
// the address, which may contain a key.
type Error struct {
	Code string
	// Server is the server that was asked, empty before that.
	Server string
	// UpstreamStatus is the status the server answered with, 0 without answer.
	UpstreamStatus int
	// RetryAfter is set for CodeBusy and CodeTimeout.
	RetryAfter time.Duration
	// Repeated is set when the server has just failed in the same way.
	Repeated bool
	Err      error
}

func (e *Error) Error() string {
	text := e.Code
	if e.UpstreamStatus != 0 {
		text = fmt.Sprintf("%s (status %d)", text, e.UpstreamStatus)
	}
	if e.Err != nil {
		text += ": " + e.Err.Error()
	}
	return text
}

func (e *Error) Unwrap() error { return e.Err }
