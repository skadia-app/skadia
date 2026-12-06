package auth

import (
	"errors"
	"fmt"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// EmailLocale is the language an email is rendered in. It is a distinct type so
// a raw, unvalidated string (for example users.locale) cannot reach the mailer
// without going through ResolveEmailLocale or ParseEmailLocale.
type EmailLocale string

// DefaultEmailLocale is used for recipients without a stored or supported
// language, for recipients without an account, and as the last fallback when a
// built-in template is missing in the requested language.
const DefaultEmailLocale EmailLocale = "en"

var ErrEmailLocaleUnsupported = errors.New("unsupported email locale")

// EmailLocales returns every language emails can be rendered in, in the order
// the interface lists its languages.
func EmailLocales() []EmailLocale {
	out := make([]EmailLocale, 0, len(model.SupportedUserLocales))
	for _, locale := range model.SupportedUserLocales {
		out = append(out, EmailLocale(locale))
	}
	return out
}

// ResolveEmailLocale maps a stored or requested language to a supported email
// locale. Region suffixes are ignored ("de-CH" → "de"); empty or unsupported
// values resolve to DefaultEmailLocale.
func ResolveEmailLocale(raw string) EmailLocale {
	if locale, ok := normalizeEmailLocale(raw); ok {
		return locale
	}
	return DefaultEmailLocale
}

// ParseEmailLocale validates an explicitly requested locale, e.g. from an admin
// API parameter. Unlike ResolveEmailLocale it rejects unsupported values instead
// of falling back.
func ParseEmailLocale(raw string) (EmailLocale, error) {
	if locale, ok := normalizeEmailLocale(raw); ok {
		return locale, nil
	}
	return "", fmt.Errorf("%w: %q", ErrEmailLocaleUnsupported, raw)
}

func normalizeEmailLocale(raw string) (EmailLocale, bool) {
	value := strings.ToLower(strings.TrimSpace(raw))
	if base, _, found := strings.Cut(value, "-"); found {
		value = base
	} else if base, _, found := strings.Cut(value, "_"); found {
		value = base
	}
	if !model.IsSupportedUserLocale(value) {
		return "", false
	}
	return EmailLocale(value), true
}
