package model

import "github.com/google/uuid"

// IsCanonicalUUID accepts only the hyphenated 36-character form (either
// case); uuid.Parse also takes braced, urn:uuid: and bare 32-hex forms.
func IsCanonicalUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	_, err := uuid.Parse(s)
	return err == nil
}
