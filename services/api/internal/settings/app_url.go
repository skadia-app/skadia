package settings

import (
	"errors"
	"strings"
)

// AppURLIsHTTPS reports whether the effective app.url setting (env > DB >
// default) is an HTTPS URL. It reads the settings cache on every call, so a
// change applies without a restart after a successful reload. The saving
// process attempts a reload after commit; other processes refresh on reads
// after their TTL expires (LIBRARY_SETTINGS_TTL_SECONDS, default 30 s).
// Failed reloads retain the previous snapshot except for locally changed security
// settings, which remain untrusted until reloaded. A nil store has no app.url
// and reports that it is not HTTPS.
func (s *SettingsStore) AppURLIsHTTPS() bool {
	return strings.HasPrefix(s.Get("app.url").Value, "https://")
}

// AppURLRequiresSecureCookies permits non-Secure cookies only for a known HTTP
// configuration. A missing first DB snapshot is not the same as a healthy
// empty settings table: its stored URL might require HTTPS. Invalid overrides
// also cannot authorize an HTTP downgrade. Valid explicit HTTP environment
// values and successfully loaded HTTP/default values remain supported.
// This does not infer a public URL or establish a browser HSTS policy.
func (s *SettingsStore) AppURLRequiresSecureCookies() bool {
	cs := s.Get("app.url")
	return cs.Unavailable || cs.Invalid || !strings.HasPrefix(cs.Value, "http://")
}

// AppURL returns one validated destination snapshot. Display fallbacks must not
// become destinations for authentication codes or mail links. Keep the returned
// value for the whole operation rather than reading the setting again.
func (s *SettingsStore) AppURL() (string, error) {
	cs := s.Get("app.url")
	if cs.Invalid || cs.Unavailable || cs.Source == "" || KeysByKey["app.url"].Validate(cs.Value) != nil {
		return "", errors.New("application URL unavailable")
	}
	return cs.Value, nil
}
