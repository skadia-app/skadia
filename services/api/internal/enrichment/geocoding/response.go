package geocoding

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/skadia-app/skadia/services/api/internal/outbound"
)

// maxResponseBody bounds what is read from a geocoding service. Answers for
// one place are a few kilobytes.
const maxResponseBody = 1 << 20

// decodeResponse reads one JSON value of at most maxResponseBody bytes into v.
func decodeResponse(r io.Reader, v any) error {
	body, err := io.ReadAll(io.LimitReader(r, maxResponseBody+1))
	if err != nil {
		return fmt.Errorf("read: %w", outbound.WithoutURL(err))
	}
	if len(body) > maxResponseBody {
		return fmt.Errorf("response larger than %d bytes", maxResponseBody)
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	return nil
}
