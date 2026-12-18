package settings

import "strings"

// AppURLIsHTTPS reports whether the effective app.url setting (env > DB >
// default) is an HTTPS URL. It reads the settings cache on every call, so a
// change applies without a restart after a successful reload. The saving
// process attempts a reload after commit; other processes refresh on reads
// after their TTL expires (LIBRARY_SETTINGS_TTL_SECONDS, default 30 s).
// Failed reloads retain the previous snapshot and retry after a backoff. A nil store has no app.url
// and reports that it is not HTTPS.
func (s *SettingsStore) AppURLIsHTTPS() bool {
	return strings.HasPrefix(s.Get("app.url").Value, "https://")
}
