package mapproxy

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	defaultMaxAge = time.Hour
	longestMaxAge = 24 * time.Hour
)

// cacheControl returns how long the browser may keep a tile: as long as its
// server says, but at most a day, and an hour if it says nothing.
func cacheControl(upstream http.Header, now time.Time) httpcache.Policy {
	maxAge, stated := time.Duration(0), false
	for directive := range strings.SplitSeq(strings.Join(upstream.Values("Cache-Control"), ","), ",") {
		name, value, _ := strings.Cut(strings.TrimSpace(directive), "=")
		switch strings.ToLower(name) {
		case "no-store":
			return httpcache.PrivateNoStore
		case "no-cache":
			return httpcache.PrivateRevalidate
		case "max-age":
			if seconds, err := strconv.ParseUint(strings.Trim(value, `"`), 10, 31); err == nil {
				maxAge, stated = time.Duration(seconds)*time.Second-age(upstream), true
			}
		}
	}
	if expires := upstream.Get("Expires"); !stated && expires != "" {
		// An invalid date, often "0", means already expired.
		stated = true
		if at, err := http.ParseTime(expires); err == nil {
			maxAge = at.Sub(now)
		}
	}
	if !stated {
		maxAge = defaultMaxAge
	}
	return httpcache.PrivateMaxAge(min(maxAge, longestMaxAge))
}

// age returns how long caches on the way have kept the tile already.
func age(upstream http.Header) time.Duration {
	seconds, err := strconv.ParseUint(upstream.Get("Age"), 10, 31)
	if err != nil {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

func versionKey(secret []byte) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("skadia.map-tile-version.v1"))
	return mac.Sum(nil)
}

// Version identifies the tiles of a layer: it changes with everything that
// decides what they show. The browser adds it to the address of the tiles, so
// that it does not show stored ones of an earlier address. It is keyed and
// differs between layers, because a plain hash or an own layer with the same
// address would confirm a guess of an address the user must not see.
func (p *Proxy) Version(scope model.MapLayerScope, id int64, layer *model.MapLayerFields) string {
	content, err := json.Marshal([]any{
		scope.String(), id, layer.URLTemplate, layer.TileSize, layer.MinZoom, layer.MaxZoom,
		layer.BoundsWest, layer.BoundsSouth, layer.BoundsEast, layer.BoundsNorth,
		layer.AuthHeader, layer.Secret.Encrypted,
	})
	if err != nil {
		// Only an infinite number cannot be encoded, and none is stored.
		return ""
	}
	mac := hmac.New(sha256.New, p.versionKey)
	mac.Write(content)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:12])
}
