package settings

import (
	"context"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// HotfolderMode reads the current policy on each decision. The settings cache
// can lag behind a change committed on another server.
func (s *SettingsStore) HotfolderMode(ctx context.Context) (string, error) {
	if s == nil {
		return "disabled", nil
	}
	if s.db == nil {
		// In-memory stores have no other source of settings.
		return validHotfolderMode(s.Get("hotfolder.mode").Value)
	}
	return StoredHotfolderMode(dbaccount.System(ctx, dbaccount.Settings), s.db.Pool)
}

// StoredHotfolderMode resolves env > database > default. Callers changing a
// user preference pass the transaction holding LockStoredShared.
func StoredHotfolderMode(ctx context.Context, q Querier) (string, error) {
	kd := KeysByKey["hotfolder.mode"]
	if name, mode := envOverride(kd); name != "" {
		return validHotfolderMode(mode)
	}
	var mode string
	if err := q.QueryRow(ctx, `SELECT COALESCE((SELECT value FROM server_settings WHERE key=$1 AND NOT encrypted),$2)`, kd.Key, kd.Default).Scan(&mode); err != nil {
		return "disabled", fmt.Errorf("read hotfolder mode: %w", err)
	}
	return validHotfolderMode(mode)
}

func validHotfolderMode(mode string) (string, error) {
	if err := KeysByKey["hotfolder.mode"].Validate(mode); err != nil {
		return "disabled", err
	}
	return mode, nil
}
