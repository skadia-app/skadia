package geocoding

import (
	"strings"
	"testing"
)

// TestCurrentUserAgent_Format verifies the UA format is stable and contains
// the identifying pieces expected by public geocoding endpoints: product name,
// version, and contact.
func TestCurrentUserAgent_Format(t *testing.T) {
	ua := CurrentUserAgent()
	if !strings.HasPrefix(ua, "Skadia/") {
		t.Errorf("UA missing Skadia/ prefix: %q", ua)
	}
	if !strings.Contains(ua, SkadiaVersion) {
		t.Errorf("UA missing version: %q", ua)
	}
	// The contact has to lead to this project, not only to some address.
	if !strings.HasSuffix(ua, "(+https://github.com/skadia-app/skadia)") {
		t.Errorf("UA does not name the project repository: %q", ua)
	}
}
