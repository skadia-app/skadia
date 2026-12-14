package model

import "slices"

// SupportedUserLocales lists the interface languages a user can select.
var SupportedUserLocales = []string{"de", "en", "fr", "it", "es"}

// IsSupportedUserLocale reports whether locale is a selectable interface language.
func IsSupportedUserLocale(locale string) bool {
	return slices.Contains(SupportedUserLocales, locale)
}
