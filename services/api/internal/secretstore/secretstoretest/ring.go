// Package secretstoretest provides encryption keys for tests.
package secretstoretest

import (
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/secretstore"
)

// Ring returns a ring with one key that is made of the byte. It stores values
// in the bound format, so a test fails where a value is not read with the place
// it was stored for.
func Ring(b byte) *secretstore.Ring {
	const digits = "0123456789abcdef"
	ring, err := secretstore.NewRing(secretstore.Keys{
		Current: strings.Repeat(string([]byte{digits[b>>4], digits[b&15]}), 32),
	})
	if err != nil {
		panic(err)
	}
	return ring.WithBoundFormat()
}
