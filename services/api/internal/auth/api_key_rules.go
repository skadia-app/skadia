package auth

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

// What applies to every API key, whether it opens the REST interface or
// belongs to an agent access.

// MaxAPIKeyExpiryDays is the longest time a key can be valid, unless it has no
// end at all.
const MaxAPIKeyExpiryDays = 3650

// NormalizeAPIKeyName returns the name without surrounding white space. It
// refuses an empty name and one with more than 100 characters.
func NormalizeAPIKeyName(raw string) (string, bool) {
	name := strings.TrimSpace(raw)
	length := utf8.RuneCountInString(name)
	// The database stores no zero character.
	return name, length >= 1 && length <= 100 && !strings.ContainsRune(name, 0)
}

// APIKeyExpiry returns the end of a key that is valid for a number of days, or
// false outside of 1 to maxDays.
func APIKeyExpiry(now time.Time, days, maxDays int) (*time.Time, bool) {
	if days < 1 || days > maxDays {
		return nil, false
	}
	end := now.Add(time.Duration(days) * 24 * time.Hour)
	return &end, true
}

// APIKeySecret is a new API key: the text, which is shown once, and what is
// stored of it.
type APIKeySecret struct{ Text, Prefix, Digest string }

// NewAPIKeySecret draws a key. It is a high-entropy 256-bit CSPRNG bearer
// token, not a low-entropy password.
func NewAPIKeySecret() (APIKeySecret, error) {
	random, err := GenerateToken()
	if err != nil {
		return APIKeySecret{}, err
	}
	text := middleware.APITokenPrefix + random
	return APIKeySecret{Text: text, Prefix: text[:12], Digest: HashToken(text)}, nil
}
