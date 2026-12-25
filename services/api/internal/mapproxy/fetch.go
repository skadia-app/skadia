package mapproxy

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/outbound"
)

// Tile is the answer to a request for a tile.
type Tile struct {
	// Image is nil for a tile without content.
	Image       []byte
	ContentType string
	// CacheControl is the header for the browser.
	CacheControl httpcache.Policy
}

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
	// CodeSecretMissing is for a layer without the key its server asks for, or
	// with one for another server.
	CodeSecretMissing = model.MapLayerSecretMissing
	// CodeSecretUnreadable is for a key that no configured encryption key can
	// decrypt.
	CodeSecretUnreadable = "secret_unreadable"
)

// Error says why there is no tile. Error() names neither path nor parameters of
// the address, which may contain a key.
type Error struct {
	Code string
	// Server is the server of the tile, empty if the address names none.
	Server string
	// UpstreamStatus is the status the server answered with, 0 without answer.
	UpstreamStatus int
	// RetryAfter is set for CodeBusy and CodeTimeout.
	RetryAfter time.Duration
	// Repeated is set when the server has just failed in the same way.
	Repeated bool
	Err      error
	// layer is set for a failure that says nothing about other layers of the server.
	layer string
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

// Admit waits until the user may load one more tile. The caller must call done
// once, after sending the tile. The errors are those of Fetch.
func (p *Proxy) Admit(ctx context.Context, userID string) (done func(), err error) {
	waiting, cancel := context.WithTimeout(ctx, waitTimeout)
	defer cancel()
	done, err = p.users.enter(waiting, userID)
	if err != nil && ctx.Err() == nil {
		err = p.noted(&Error{Code: CodeBusy, RetryAfter: minRetryAfter, Err: errors.New("a user loads too many tiles")})
	}
	return done, err
}

// Fetch loads one tile of a layer, for OwnMapLayer of the user. It returns an
// *Error, or the error of ctx when the client has given up.
func (p *Proxy) Fetch(ctx context.Context, scope model.MapLayerScope, userID string, layer *model.MapLayerFields, tile model.TileCoordinate) (*Tile, error) {
	loaded, err := p.fetch(ctx, scope, userID, layer, tile)
	if failure, ok := errors.AsType[*Error](err); ok && failure.Code != CodeNotFound {
		return nil, p.noted(failure)
	}
	return loaded, err
}

func (p *Proxy) noted(failure *Error) error {
	failure.Repeated = p.failures.repeated(failure)
	return failure
}

func (p *Proxy) fetch(ctx context.Context, scope model.MapLayerScope, userID string, layer *model.MapLayerFields, tile model.TileCoordinate) (*Tile, error) {
	if !layer.HasTile(tile) {
		return nil, &Error{Code: CodeNotFound}
	}
	if layer.URLTemplate == nil {
		return nil, &Error{Code: CodeAddress}
	}
	secret, failure := p.secretOf(scope, userID, layer)
	address, server, err := model.TileURL(*layer.URLTemplate, tile, int(layer.TileSize), secret)
	if err != nil {
		return nil, &Error{Code: CodeAddress, Err: err}
	}
	tiles := tilesOf(layer)
	if failure != nil {
		failure.Server, failure.layer = server.String(), tiles
		return nil, failure
	}
	header := http.Header{}
	if layer.UsesSecret() {
		if !layer.Secret.MaySendTo(server) {
			return nil, &Error{Code: CodeSecretMissing, Server: server.String(), layer: tiles, Err: errors.New("the key was entered for another server")}
		}
		if layer.AuthHeader != nil {
			header.Set(*layer.AuthHeader, secret)
		}
	}
	client := p.listed
	if publicAllowed(scope, server) {
		client = p.public
	}

	loaded, err := p.loadInTurn(ctx, client, server, tiles, tileRequest{address.String(), header})
	if err != nil {
		return nil, p.explain(ctx, server, tiles, err)
	}
	return loaded, nil
}

// tilesOf tells the tiles of layers apart: by the address and by the key as it is
// stored, because a server may answer one key and not another.
func tilesOf(layer *model.MapLayerFields) string {
	key := *layer.URLTemplate
	if layer.AuthHeader != nil {
		key += "\n" + *layer.AuthHeader
	}
	if layer.Secret.IsSet() {
		key += "\n" + *layer.Secret.Encrypted
	}
	return key
}

// secretOf returns the key to send for the layer, empty if it needs none.
func (p *Proxy) secretOf(scope model.MapLayerScope, userID string, layer *model.MapLayerFields) (string, *Error) {
	if !layer.UsesSecret() {
		return "", nil
	}
	if !layer.Secret.IsSet() {
		return "", &Error{Code: CodeSecretMissing}
	}
	secret, err := layer.Secret.Open(p.secrets, scope, userID)
	if err != nil {
		return "", &Error{Code: CodeSecretUnreadable, Err: err}
	}
	return secret, nil
}

// tileRequest is what is sent for a tile. Both parts can contain the key of the
// layer, so neither may be part of an error or a log line.
type tileRequest struct {
	address string
	header  http.Header
}

// loadInTurn loads a tile of the layer once the server has a free connection.
func (p *Proxy) loadInTurn(ctx context.Context, client *http.Client, server model.TileServer, layer string, request tileRequest) (*Tile, error) {
	waiting, cancel := context.WithTimeout(ctx, waitTimeout)
	defer cancel()
	release, err := p.servers.acquire(waiting, server, layer)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, &Error{Code: CodeBusy, RetryAfter: minRetryAfter, Err: errors.New("too many tiles of the server are being loaded")}
	}
	if err != nil {
		return nil, err
	}
	result := unknown
	defer func() { release(result) }()
	limited, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	loaded, err := load(limited, client, request)
	result = outcomeOf(ctx, err)
	return loaded, err
}

// errNoConnection marks the errors of a server that cannot be reached.
var errNoConnection = errors.New("no connection")

func outcomeOf(client context.Context, err error) outcome {
	switch {
	case client.Err() != nil, errors.Is(err, model.ErrProxyTargetNotAllowed):
		return unknown
	case errors.Is(err, errNoConnection):
		return noConnection
	}
	if _, ok := errors.AsType[*Error](err); err == nil || ok {
		return answered
	}
	return noAnswer
}

// explain turns an error of loadInTurn into an *Error, or into the error
// of the client's context when that is the reason.
func (p *Proxy) explain(client context.Context, server model.TileServer, layer string, err error) error {
	if client.Err() != nil {
		return client.Err()
	}
	failure, ok := errors.AsType[*Error](err)
	switch {
	case ok:
	case errors.Is(err, model.ErrProxyTargetBlocked):
		failure = &Error{Code: CodeBlocked}
	case errors.Is(err, model.ErrProxyTargetNotAllowed):
		failure = &Error{Code: CodeNotAllowed}
	default:
		failure = &Error{Code: CodeTimeout, RetryAfter: p.servers.retryAfter(server, layer), Err: err}
	}
	failure.Server = server.String()
	return failure
}

func load(ctx context.Context, client *http.Client, request tileRequest) (*Tile, error) {
	var gotConnection atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		// Asked for again when a connection kept from before turns out to be closed.
		GetConn: func(string) { gotConnection.Store(false) },
		GotConn: func(httptrace.GotConnInfo) { gotConnection.Store(true) },
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, request.address, nil)
	if err != nil {
		return nil, &Error{Code: CodeAddress, Err: outbound.WithoutURL(err)}
	}
	maps.Copy(req.Header, request.header)
	req.Header.Set("User-Agent", "Skadia")
	req.Header.Set("Accept", "image/*")
	resp, err := client.Do(req)
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return nil, &Error{Code: CodeCertificate, Err: outbound.WithoutURL(err)}
	}
	if errors.Is(err, http.ErrSchemeMismatch) {
		return nil, &Error{Code: CodeNoHTTPS, Err: outbound.WithoutURL(err)}
	}
	if err != nil {
		err = outbound.WithoutURL(err)
		if !gotConnection.Load() {
			err = fmt.Errorf("%w: %w", errNoConnection, err)
		}
		return nil, err
	}
	defer resp.Body.Close()

	cacheControl := cacheControl(resp.Header, time.Now())
	switch status := resp.StatusCode; {
	case status == http.StatusOK:
	case status == http.StatusNoContent:
		return &Tile{CacheControl: cacheControl}, nil
	case status == http.StatusNotFound, status == http.StatusGone:
		return nil, &Error{Code: CodeNotFound, UpstreamStatus: status}
	case status >= 300 && status < 400:
		return nil, &Error{Code: CodeRedirect, UpstreamStatus: status}
	default:
		return nil, &Error{Code: CodeStatus, UpstreamStatus: status}
	}
	image, err := io.ReadAll(io.LimitReader(resp.Body, maxTileBytes+1))
	if err != nil {
		return nil, outbound.WithoutURL(err)
	}
	if len(image) > maxTileBytes {
		return nil, &Error{Code: CodeTooLarge, UpstreamStatus: resp.StatusCode}
	}
	if len(image) == 0 {
		// Browsers show it as an empty tile too.
		return &Tile{CacheControl: cacheControl}, nil
	}
	contentType := imageType(image)
	if contentType == "" {
		return nil, &Error{Code: CodeNoImage, UpstreamStatus: resp.StatusCode}
	}
	return &Tile{Image: image, ContentType: contentType, CacheControl: cacheControl}, nil
}

// imageType returns the type of an image a map can draw, or "". It looks at the
// content: many servers send tiles without or with a wrong type, and a type the
// server claims must not make the browser run anything.
func imageType(content []byte) string {
	switch contentType := http.DetectContentType(content); contentType {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return contentType
	}
	if isAVIF(content) {
		return "image/avif"
	}
	return ""
}

// isAVIF reports whether content is an ISO base media file that names AV1 image
// or image sequence among its brands: the major one, a version number, then the
// compatible ones.
func isAVIF(content []byte) bool {
	if len(content) < 12 || string(content[4:8]) != "ftyp" {
		return false
	}
	end := min(uint64(binary.BigEndian.Uint32(content)), uint64(len(content)))
	for at := uint64(8); at+4 <= end; at += 4 {
		if brand := string(content[at : at+4]); at != 12 && (brand == "avif" || brand == "avis") {
			return true
		}
	}
	return false
}
