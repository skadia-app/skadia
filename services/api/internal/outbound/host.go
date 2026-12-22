package outbound

import (
	"errors"
	"fmt"
	"strings"
)

// CanonicalHost lower-cases a host name and strips one trailing dot, so that
// names compare equal however they were written.
func CanonicalHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

// validateHostname checks a canonical host name for DNS-safe syntax.
func validateHostname(host string) error {
	if host == "" || len(host) > 253 {
		return errors.New("invalid hostname length")
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 {
			return fmt.Errorf("invalid hostname %q", host)
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return fmt.Errorf("invalid hostname %q", host)
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
				return fmt.Errorf("invalid hostname %q", host)
			}
		}
	}
	// A numeric last label is never a valid hostname; it is most likely a
	// malformed IP address.
	last := labels[len(labels)-1]
	if strings.Trim(last, "0123456789") == "" {
		return fmt.Errorf("invalid hostname or IP address %q", host)
	}
	return nil
}
