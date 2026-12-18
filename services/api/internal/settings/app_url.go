package settings

import "strings"

// AppURLIsHTTPS reports whether the effective app.url setting (env > DB >
// default) is an HTTPS URL. It reads the settings cache on every call, so a
// change applies without a restart: at once in the process that saved it,
// and in other API processes once their cache expires
// (LIBRARY_SETTINGS_TTL_SECONDS, default 30 s). A nil store has no app.url
// and reports that it is not HTTPS.
func (s *SettingsStore) AppURLIsHTTPS() bool {
	return strings.HasPrefix(s.Get("app.url").Value, "https://")
}
