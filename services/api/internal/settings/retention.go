package settings

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

const keepVersionsKey = "library.keep_versions"

// KeepVersions reads through to the authoritative source. A cached choice can
// predate a change on another server, even immediately after a local reload.
func (s *SettingsStore) KeepVersions(ctx context.Context) CachedSetting {
	if s == nil {
		return CachedSetting{Source: "db", Unavailable: true}
	}
	if s.db == nil {
		return s.Get(keepVersionsKey)
	}
	ctx, cancel := context.WithTimeout(ctx, s.loadTimeout)
	defer cancel()
	return StoredKeepVersions(dbaccount.System(ctx, dbaccount.Settings), s.db.Pool)
}

// StoredKeepVersions accepts the transaction holding LockStoredShared for a
// retention decision. Only an absent row permits the installation default.
func StoredKeepVersions(ctx context.Context, q Querier) CachedSetting {
	kd := KeysByKey[keepVersionsKey]
	return resolveKeepVersions(kd, func() (string, bool, error) {
		var raw string
		var encrypted bool
		err := q.QueryRow(ctx, `SELECT value, encrypted FROM server_settings WHERE key = $1`, kd.Key).Scan(&raw, &encrypted)
		return raw, encrypted, err
	})
}

// Resolve the live read and the snapshot inside a settings write identically.
// An unknown policy has no numeric value, but retains its source and lock.
func resolveKeepVersions(kd KeyDef, read func() (string, bool, error)) CachedSetting {
	if name, v := envOverride(kd); name != "" {
		cs := CachedSetting{Source: "env", Locked: true, EnvVar: name}
		if kd.Validate(v) != nil {
			reason := "invalid value"
			if v == "" {
				reason = "empty or unreadable file"
			}
			warnRetention(name, reason)
			cs.Invalid = true
		} else {
			cs.Value = v
		}
		return cs
	}
	v, encrypted, err := read()
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return CachedSetting{Source: "default", Value: kd.Default}
	case err != nil:
		reason := "read failed"
		if errors.Is(err, context.DeadlineExceeded) {
			reason = "deadline exceeded"
		} else if errors.Is(err, context.Canceled) {
			reason = "read canceled"
		}
		warnRetention("db", reason)
		return CachedSetting{Source: "db", Unavailable: true}
	case encrypted || kd.Validate(v) != nil:
		warnRetention("db", "invalid value")
		return CachedSetting{Source: "db", Invalid: true}
	default:
		return CachedSetting{Source: "db", Value: v}
	}
}

// Keep raw configuration, file paths and database errors out of the log.
func warnRetention(source, reason string) {
	slog.Warn("settings: version retention unknown", "key", keepVersionsKey, "source", source, "reason", reason)
}
