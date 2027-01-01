package settings

// APIKeysEnabled reports whether this installation accepts and issues API
// keys. Without a store the default applies.
func (s *SettingsStore) APIKeysEnabled() bool {
	return s == nil || s.Get("auth.api_keys_enabled").Value != "false"
}
