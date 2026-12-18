package auth

import (
	"errors"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func trustedRegistrationMode(registration settings.CachedSetting) (string, error) {
	if registration.Invalid || registration.Unavailable || registration.Source == "" || settings.KeysByKey["registration.mode"].Validate(registration.Value) != nil {
		return "", errors.New("registration settings unavailable")
	}
	return registration.Value, nil
}

// passwordRegistrationPolicy fixes admission and activation to one snapshot.
// Only the separately checked first-admin flow can bypass unknown policy.
func passwordRegistrationPolicy(registration settings.CachedSetting, bootstrap bool) (mode string, active bool, err error) {
	if bootstrap {
		return "bootstrap", true, nil
	}
	mode, err = trustedRegistrationMode(registration)
	if err != nil {
		return "", false, err
	}
	return mode, mode == "open", nil
}
