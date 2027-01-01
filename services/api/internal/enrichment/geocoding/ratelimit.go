package geocoding

import (
	"context"
	"fmt"
	"net/url"

	"golang.org/x/time/rate"

	"github.com/skadia-app/skadia/services/api/internal/outbound"
)

// nominatimLimiter is the global (process-wide, NOT per-user) rate limiter for
// Nominatim requests. The public Nominatim API at nominatim.openstreetmap.org
// enforces a strict "max 1 req/s" policy; exceeding it risks the whole Skadia
// instance being blocked, which would affect ALL users. A single global bucket
// with burst=1 is the minimal safe configuration.
var nominatimLimiter = rate.NewLimiter(rate.Limit(1), 1)

// publicPhotonHost is the demo server of the Photon project. Its operator
// allows only occasional requests there.
const publicPhotonHost = "photon.komoot.io"

// photonPublicLimiter is shared by reverse lookups and the place search, so
// the instance asks the public server at most once a second.
var photonPublicLimiter = rate.NewLimiter(rate.Limit(1), 1)

// photonLimiter is the process-wide rate limiter for reverse lookups on any
// other Photon server. Burst=5 lets a short burst soak into the bucket
// without stalling.
var photonLimiter = rate.NewLimiter(rate.Limit(5), 5)

// waitNominatim blocks until the global Nominatim rate limiter allows another
// request or the context is cancelled. It returns the context's error on
// cancellation, nil otherwise.
//
// Caller contract: the context's deadline should be checked BEFORE calling
// this function if the caller does not want to spend a token on a request
// that will be aborted immediately. rate.Limiter.Wait consumes a reservation
// even if the context is already cancelled, which (since our buckets are
// size 1 for Nominatim) would delay the next legitimate request by up to 1s.
func waitNominatim(ctx context.Context) error {
	// Fast-path cancellation check: avoid consuming a token when the caller
	// has already given up. Cheap select; mirrors the stdlib idiom.
	if err := ctx.Err(); err != nil {
		return err
	}
	return nominatimLimiter.Wait(ctx)
}

// waitPhoton blocks until the limiter of the server behind endpoint allows
// another request: the shared one for the public server, own otherwise. See
// waitNominatim for the rationale behind the pre-check.
func waitPhoton(ctx context.Context, endpoint string, own *rate.Limiter) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return fmt.Errorf("parse endpoint: %w", outbound.WithoutURL(err))
	}
	if outbound.CanonicalHost(u.Hostname()) == publicPhotonHost {
		own = photonPublicLimiter
	}
	return own.Wait(ctx)
}
