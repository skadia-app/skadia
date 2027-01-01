package settings

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
)

// sentinelMasked is the API-visible placeholder that the frontend sends back
// when it received "***" for an encrypted field and does not want to change it.
const sentinelMasked = "***"

// ErrValidation indicates a client-side validation error (invalid input,
// locked field, unknown key, cross-field constraint). Should map to HTTP 400.
var ErrValidation = errors.New("settings validation error")

// CachedSetting holds the resolved value and metadata for a single key.
type CachedSetting struct {
	Value       string `json:"value"`
	Source      string `json:"source"`                // "env", "db", "default"
	Locked      bool   `json:"locked,omitempty"`      // true when overridden by env var
	EnvVar      string `json:"env_var,omitempty"`     // the env var that locks it, when Locked
	Unavailable bool   `json:"unavailable,omitempty"` // no usable stored or explicit env value
	Invalid     bool   `json:"invalid,omitempty"`     // configured value could not be resolved
	HasValue    bool   `json:"has_value,omitempty"`
	Encrypted   bool   `json:"-"`
}

// SettingsStore is a write-through cache over the server_settings table.
// All public methods are safe for concurrent use.
type SettingsStore struct {
	db             *database.DB
	secrets        *secretstore.Ring // nil without a key
	storageBackend string            // "local" or "s3"; set from config at startup
	mu             sync.RWMutex
	cache          map[string]CachedSetting
	cacheRevision  uint64 // incremented by committed writes; protected by mu
	loadGeneration uint64 // incremented on publication or invalidation; protected by mu

	// TTL-based refresh. Successful loads set lastLoad; invalidations and
	// failed loads clear it. Reading uses RLock.
	lastLoad     time.Time
	ttl          time.Duration
	loadTimeout  time.Duration // bounds every cache load, including its wait; tests may change it
	rebuilding   atomic.Bool   // a background rebuild is running; set by Get, cleared by triggerRebuild
	rebuildCount atomic.Uint64 // background rebuilds started; for tests
	lastFailure  atomic.Int64  // UnixNano of the last failed load; 0 after a successful one

	loadOnce sync.Once
	loadGate chan struct{} // context-aware serialization of cache loads
	// afterLoadReadForTest, when set, runs in loadCache between reading the
	// table and storing the result. Tests only.
	afterLoadReadForTest func()
}

// defaultLoadTimeout bounds the startup load and each background rebuild. A
// load is a single query of a small table, which a healthy database answers
// in milliseconds; 10 s leaves room for waiting on a pool connection under
// load, while a hung connection cannot keep the one rebuild slot (see Get)
// busy until the network timeout. A load that fails keeps the previous
// cache, and a stale Get retries after failedLoadBackoff.
const defaultLoadTimeout = 10 * time.Second

// failedLoadBackoff is the shortest time between a failed load and the next
// background rebuild, or the TTL if that is shorter. Settings are read on
// every request, so without it a database that refuses connections would
// get a new load attempt, and the log a new warning, at request rate from
// every API process. With it, each process tries at most every 5 s, and a
// database that is back is picked up within 5 s. A store never waits longer
// after a failure than it does after a success.
const failedLoadBackoff = 5 * time.Second

// NewSettingsStore creates a store and eagerly loads the cache from the DB.
// If that load fails, the store starts from env values and conservative unavailable-state defaults.
// storageBackend must be "local" or "s3" (mirrors config.StorageBackend).
func NewSettingsStore(db *database.DB, secrets *secretstore.Ring, storageBackend string) *SettingsStore {
	// ttl is configurable via LIBRARY_SETTINGS_TTL_SECONDS env var (integer seconds).
	// Default 30. Zero, negative and non-numeric values are ignored (keep
	// default), so the refresh cannot be disabled this way.
	// Allows TTL tuning without recompile. Default 30s is appropriate
	// for production; tests or high-churn envs can lower it.
	// The SettingsStore must not read itself (bootstrap cycle), so we use os.Getenv
	// directly rather than going through the store's own Get method.
	ttl := 30 * time.Second
	if v := os.Getenv("LIBRARY_SETTINGS_TTL_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			ttl = time.Duration(n) * time.Second
		}
	}

	s := &SettingsStore{
		db:             db,
		secrets:        secrets,
		storageBackend: storageBackend,
		cache:          make(map[string]CachedSetting, len(AllKeys)),
		ttl:            ttl,
		loadTimeout:    defaultLoadTimeout,
	}
	// A successful load sets lastLoad; a failed startup remains stale.
	// loadCache is best-effort at startup; log but don't panic on DB error.
	ctx, cancel := context.WithTimeout(context.Background(), s.loadTimeout)
	defer cancel()
	if err := s.loadCache(ctx); err != nil {
		slog.Error("settings: initial cache load failed — using unavailable-state defaults/env", "error", err)
		// Resolve from env and defaults alone, so that values set by the
		// environment (such as APP_URL) apply until a load succeeds.
		// lastLoad stays zero: the cache is stale, and the first Get after
		// failedLoadBackoff starts a rebuild.
		fallback := s.resolveUnavailable()
		s.mu.Lock()
		s.cache = fallback
		s.mu.Unlock()
	}
	return s
}

// readEnvSecret reads KEY_FILE first. An unresolved file allows a direct
// override except for retention, where an unreadable policy must stop cleanup.
func readEnvSecret(kd KeyDef) (name, value string) {
	key := kd.EnvVar
	if filePath := os.Getenv(key + "_FILE"); filePath != "" {
		data, err := os.ReadFile(filepath.Clean(filePath))
		if v := strings.TrimSpace(string(data)); err == nil && v != "" {
			return key + "_FILE", v
		}
		// Retention reports the failed override without logging its path.
		if kd.Key == keepVersionsKey {
			return key + "_FILE", ""
		}
		if v := os.Getenv(key); v != "" {
			if err != nil {
				slog.Warn("settings: secret file unreadable, falling back to env var", "key", key+"_FILE", "error", err)
			} else {
				slog.Warn("settings: secret file empty, falling back to env var", "key", key+"_FILE")
			}
			return key, v
		}
		if err != nil {
			slog.Warn("settings: secret file unreadable", "key", key+"_FILE", "error", err)
		}
		// A configured but unresolved file is not an absent override.
		return key + "_FILE", ""
	}
	if v := os.Getenv(key); v != "" {
		return key, v
	}
	return "", ""
}

// envOverride returns the environment variable that overrides kd, with its
// value: kd.EnvVar, or kd.EnvVar+"_FILE" when the value came from that file,
// else the first set name of kd.LegacyEnvVars (plain variables only). An
// empty name means that no environment variable overrides the setting.
func envOverride(kd KeyDef) (name, value string) {
	if kd.EnvVar != "" {
		if name, v := readEnvSecret(kd); name != "" {
			return name, v
		}
	}
	for _, n := range kd.LegacyEnvVars {
		if v := os.Getenv(n); v != "" {
			return n, v
		}
	}
	return "", ""
}

// loadCache rebuilds the in-memory cache from DB + env vars.
// The caller must NOT hold mu when calling loadCache.
//
// Loads run one at a time so an earlier read cannot overwrite a later reload.
// One deadline covers both waiting for the running load and reading the DB.
func (s *SettingsStore) loadCache(ctx context.Context) error {
	return s.loadCacheFrom(dbaccount.System(ctx, dbaccount.Settings), s.db.Pool)
}

func (s *SettingsStore) loadCacheFrom(ctx context.Context, q Querier) (err error) {
	timeout := s.loadTimeout
	if timeout <= 0 {
		timeout = defaultLoadTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	s.mu.RLock()
	generation := s.loadGeneration
	s.mu.RUnlock()
	defer func() {
		if err != nil {
			// Preserve the last snapshot but make a failed post-commit refresh
			// retryable, even if the previous snapshot was still within its TTL.
			s.mu.Lock()
			if generation == s.loadGeneration {
				s.lastFailure.Store(time.Now().UnixNano())
				s.lastLoad = time.Time{}
			}
			s.mu.Unlock()
		}
	}()
	s.loadOnce.Do(func() { s.loadGate = make(chan struct{}, 1) })
	select {
	case s.loadGate <- struct{}{}:
		defer func() { <-s.loadGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.RLock()
	revision := s.cacheRevision
	generation = s.loadGeneration
	s.mu.RUnlock()
	fresh, err := s.resolveStored(ctx, q)
	if err != nil {
		return err
	}
	if s.afterLoadReadForTest != nil {
		s.afterLoadReadForTest()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if revision != s.cacheRevision {
		return errors.New("settings: cache snapshot superseded by a committed update")
	}
	s.cache = fresh
	s.loadGeneration++
	s.lastLoad = time.Now()
	s.lastFailure.Store(0)
	return nil
}

// resolveStored reads every server_settings row through q in one round-trip
// and resolves each registered key (resolveRows).
func (s *SettingsStore) resolveStored(ctx context.Context, q Querier) (map[string]CachedSetting, error) {
	rows, err := q.Query(ctx, `SELECT key, value, encrypted FROM server_settings`)
	if err != nil {
		return nil, fmt.Errorf("settings: query server_settings: %w", err)
	}
	defer rows.Close()

	dbRows := make(map[string]struct {
		raw       string
		encrypted bool
	})
	for rows.Next() {
		var key, raw string
		var enc bool
		if err := rows.Scan(&key, &raw, &enc); err != nil {
			return nil, fmt.Errorf("settings: scan row: %w", err)
		}
		dbRows[key] = struct {
			raw       string
			encrypted bool
		}{raw, enc}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("settings: iterate rows: %w", err)
	}
	return s.resolveRows(dbRows), nil
}

// resolveRows resolves each registered key from env > dbRows > default. A
// value that cannot be resolved (validation or decryption fails) uses a
// marked, conservative fallback rather than poisoning the whole result.
func (s *SettingsStore) resolveRows(dbRows map[string]struct {
	raw       string
	encrypted bool
}) map[string]CachedSetting {
	fresh := make(map[string]CachedSetting, len(AllKeys))
	for _, kd := range AllKeys {
		cs, buildErr := s.buildCachedSetting(kd, dbRows)
		if buildErr != nil {
			slog.Warn("settings: could not resolve setting, using fallback",
				"key", kd.Key, "error", buildErr)
			if !cs.Locked {
				value := kd.Default
				if kd.UnavailableDefault != "" {
					value = kd.UnavailableDefault
				}
				cs = CachedSetting{
					Value:       value,
					Source:      "default",
					Encrypted:   kd.Encrypted,
					Invalid:     true,
					Unavailable: kd.Key == "app.url",
				}
			}
		}
		fresh[kd.Key] = cs
	}
	return fresh
}

// resolveUnavailable preserves valid explicit environment values but does not
// grant permissions from normal installation defaults without a DB snapshot.
func (s *SettingsStore) resolveUnavailable() map[string]CachedSetting {
	fresh := s.resolveRows(nil)
	for _, kd := range AllKeys {
		cs := fresh[kd.Key]
		if kd.Key == keepVersionsKey && !cs.Locked {
			fresh[kd.Key] = CachedSetting{Source: "db", Unavailable: true}
			continue
		}
		if (kd.Key == "app.url" || kd.Key == "registration.mode" || kd.UnavailableDefault != "") && (cs.Source != "env" || cs.Invalid) {
			cs.Unavailable = true
			fresh[kd.Key] = cs
		}
		if kd.UnavailableDefault != "" && (cs.Source != "env" || cs.Invalid) {
			cs.Value = kd.UnavailableDefault
			fresh[kd.Key] = cs
		}
	}
	return fresh
}

// buildCachedSetting resolves a single key's value from env > db > default.
func (s *SettingsStore) buildCachedSetting(kd KeyDef, dbRows map[string]struct {
	raw       string
	encrypted bool
}) (CachedSetting, error) {
	if kd.Key == keepVersionsKey {
		row, found := dbRows[kd.Key]
		return resolveKeepVersions(kd, func() (string, bool, error) {
			if !found {
				return "", false, pgx.ErrNoRows
			}
			return row.raw, row.encrypted, nil
		}), nil
	}
	// 1. Env var (or a legacy name of it) takes precedence and locks the field.
	if name, v := envOverride(kd); name != "" {
		var validationErr error
		if v == "" {
			validationErr = errors.New("configured environment file has no usable value")
		} else if kd.Validate != nil {
			validationErr = kd.Validate(v)
		}
		if validationErr != nil {
			// Invalid configuration remains operator-owned. Do not expose the
			// raw value (which may be secret) or imply an API write can fix it.
			value := kd.Default
			if kd.UnavailableDefault != "" {
				value = kd.UnavailableDefault
			}
			return CachedSetting{Value: value, Source: "env", Locked: true, EnvVar: name, Invalid: true, Encrypted: kd.Encrypted}, fmt.Errorf("validate env %q: %w", kd.Key, validationErr)
		}
		return CachedSetting{
			Value:     v,
			Source:    "env",
			Locked:    true,
			EnvVar:    name,
			Encrypted: kd.Encrypted,
		}, nil
	}

	// 2. DB row.
	if row, ok := dbRows[kd.Key]; ok {
		value := row.raw
		if row.encrypted || kd.Encrypted {
			plain, err := s.secrets.Open(secretstore.Setting(kd.Key), value)
			if err != nil {
				return CachedSetting{}, fmt.Errorf("decrypt %q: %w", kd.Key, err)
			}
			value = plain
		}
		if kd.Validate != nil {
			if err := kd.Validate(value); err != nil {
				return CachedSetting{}, fmt.Errorf("validate db %q: %w", kd.Key, err)
			}
		}
		return CachedSetting{
			Value:     value,
			Source:    "db",
			Encrypted: kd.Encrypted,
		}, nil
	}

	// 3. Default.
	return CachedSetting{
		Value:     kd.Default,
		Source:    "default",
		Encrypted: kd.Encrypted,
	}, nil
}

// Get reads retention live and uses the cache for other keys.
// An unknown key returns a zero CachedSetting.
//
// Nil-safe: callers that were wired up before the SettingsStore existed (or
// pass a nil store for tests that only exercise code paths unrelated to
// runtime settings) get a zero value back instead of a panic. Wrapping
// every `h.Settings.Get(...)` in a nil check at the call site would clutter
// the code without improving behaviour.
func (s *SettingsStore) Get(key string) CachedSetting {
	if s == nil {
		return CachedSetting{}
	}

	if key == keepVersionsKey && s.db != nil {
		return s.KeepVersions(context.Background())
	}

	s.mu.RLock()
	stale := s.staleLocked()
	cs := s.cache[key]
	s.mu.RUnlock()
	s.rebuildIfStale(stale)
	return cs
}

// values returns the cached values of keys, read together. It is nil-safe and
// refreshes a stale cache like Get.
func (s *SettingsStore) values(keys ...string) map[string]string {
	if s == nil {
		return nil
	}
	values := make(map[string]string, len(keys))
	s.mu.RLock()
	stale := s.staleLocked()
	for _, key := range keys {
		values[key] = s.cache[key].Value
	}
	s.mu.RUnlock()
	s.rebuildIfStale(stale)
	return values
}

// staleLocked reports whether the cache is older than its TTL. The caller holds mu.
func (s *SettingsStore) staleLocked() bool {
	// NOTE: IsZero-Guard removed deliberately — if the initial loadCache in
	// NewSettingsStore failed (DB down at startup), lastLoad stays zero and an
	// IsZero check would block ALL future rebuild attempts. time.Since(zero) is
	// huge → stale = true → a Get after the backoff starts a rebuild.
	return s.ttl > 0 && time.Since(s.lastLoad) > s.ttl
}

// rebuildIfStale starts a background rebuild of a stale cache unless one is
// already running or the last load failed less than failedLoadBackoff ago.
// Readers keep seeing the cached value during the rebuild (no blocking), and a
// burst of stale reads starts one goroutine.
func (s *SettingsStore) rebuildIfStale(stale bool) {
	if stale && !s.inFailureBackoff() && s.rebuilding.CompareAndSwap(false, true) {
		go s.triggerRebuild()
	}
}

// inFailureBackoff reports whether the last load failed less than
// min(ttl, failedLoadBackoff) ago.
func (s *SettingsStore) inFailureBackoff() bool {
	failed := s.lastFailure.Load()
	return failed != 0 && time.Since(time.Unix(0, failed)) < min(s.ttl, failedLoadBackoff)
}

// triggerRebuild reloads the cache, bounded by s.loadTimeout, and then frees
// the rebuild slot that Get claimed for it. Fire-and-forget — callers get
// the stale value, not the refreshed one.
func (s *SettingsStore) triggerRebuild() {
	defer s.rebuilding.Store(false)
	s.rebuildCount.Add(1)
	ctx, cancel := context.WithTimeout(context.Background(), s.loadTimeout)
	defer cancel()
	if err := s.loadCache(ctx); err != nil {
		slog.Warn("settings: TTL rebuild failed", "error", err)
	}
}

// GetAll returns all settings organised by group.
// Encrypted values are returned in plaintext (the caller is trusted; masking
// for API responses is the handler's responsibility).
func (s *SettingsStore) GetAll(ctx context.Context) map[string]map[string]CachedSetting {
	s.mu.RLock()
	snapshot := make(map[string]CachedSetting, len(s.cache))
	maps.Copy(snapshot, s.cache)
	s.mu.RUnlock()

	if s.db != nil {
		snapshot[keepVersionsKey] = s.KeepVersions(ctx)
	}
	result := make(map[string]map[string]CachedSetting)
	for _, kd := range AllKeys {
		if _, ok := result[kd.Group]; !ok {
			result[kd.Group] = make(map[string]CachedSetting)
		}
		// Use the short key (strip "<group>." prefix) so the frontend can access
		// nested fields with getValue(settings, group, shortKey) without repeating
		// the group prefix. E.g. "smtp.host" is stored as settings["smtp"]["host"].
		prefix := kd.Group + "."
		shortKey := strings.TrimPrefix(kd.Key, prefix)
		result[kd.Group][shortKey] = snapshot[kd.Key]
	}
	return result
}

// Put validates and persists a batch of setting updates.
//
// updates maps key → *string:
//   - nil value  → delete the DB row (revert to env/default)
//   - "***"      → encrypted field sentinel: no change
//   - any string → new value
//
// adminID is recorded in server_settings.updated_by (may be empty string).
// Returns a map of actually changed keys → new plaintext values. The rules
// over several keys are checked against the stored values inside the write
// (Update).
func (s *SettingsStore) Put(ctx context.Context, updates map[string]*string, adminID string) (changed map[string]string, err error) {
	if len(updates) == 0 {
		return nil, nil
	}
	// The per-key rules do not depend on stored values: an invalid input
	// fails before the write takes the lock.
	s.mu.RLock()
	err = validateKeys(updates, s.cache, s.secrets.CanSeal())
	s.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	return s.Update(ctx, adminID, func(Current) (map[string]*string, error) { return updates, nil })
}

// Update is a read-modify-write of settings in one transaction under the
// exclusive settings write lock: fn gets the values as stored when the
// write starts and returns the updates (as for Put; nil or empty writes
// nothing). The updates are validated per key, then the cross-field rules
// and the registered write checks (RegisterWriteCheck) run against the
// stored values plus the updates, so two concurrent writes neither lose a
// change nor store a combination the rules refuse. An error of fn is
// returned as it is.
func (s *SettingsStore) Update(ctx context.Context, adminID string,
	fn func(cur Current) (map[string]*string, error)) (changed map[string]string, err error) {
	tx, err := s.db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("settings: begin transaction: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := lockWrite(ctx, tx); err != nil {
		return nil, fmt.Errorf("settings: lock settings write: %w", err)
	}
	stored, err := s.resolveStored(ctx, tx)
	if err != nil {
		return nil, err
	}
	updates, err := fn(func(key string) string { return stored[key].Value })
	if err != nil {
		return nil, err
	}
	if len(updates) == 0 {
		return nil, nil
	}
	if err := validateKeys(updates, stored, s.secrets.CanSeal()); err != nil {
		return nil, err
	}
	w := Write{
		Before:  make(map[string]string, len(stored)),
		After:   make(map[string]string, len(stored)),
		Updated: make(map[string]bool, len(updates)),
	}
	for key, cs := range stored {
		w.Before[key], w.After[key] = cs.Value, cs.Value
	}
	for key, valPtr := range updates {
		w.Updated[key] = true
		kd := KeysByKey[key]
		switch {
		case valPtr == nil:
			w.After[key] = kd.Default
		case *valPtr == sentinelMasked && kd.Encrypted:
			// The stored value stays.
		default:
			w.After[key] = *valPtr
		}
	}
	if err := s.validateCrossField(w, updates); err != nil {
		return nil, err
	}
	if err := CheckWrite(ctx, tx, w); err != nil {
		return nil, err
	}

	changed = make(map[string]string)

	// Determine the admin UUID parameter (NULL when empty).
	var adminIDParam any
	if adminID != "" {
		adminIDParam = adminID
	}

	for key, valPtr := range updates {
		kd := KeysByKey[key]

		if valPtr == nil {
			// Delete row — revert to env/default.
			if _, execErr := tx.Exec(ctx,
				`DELETE FROM server_settings WHERE key = $1`, key); execErr != nil {
				return nil, fmt.Errorf("settings: delete %q: %w", key, execErr)
			}
			changed[key] = kd.Default
			continue
		}

		v := *valPtr

		// Skip masked-sentinel for encrypted fields.
		if v == sentinelMasked && kd.Encrypted {
			continue
		}

		// Encrypt if needed.
		storeValue := v
		if kd.Encrypted {
			enc, encErr := s.secrets.Seal(secretstore.Setting(key), v)
			if encErr != nil {
				return nil, fmt.Errorf("settings: encrypt %q: %w", key, encErr)
			}
			storeValue = enc
		}

		_, execErr := tx.Exec(ctx,
			`INSERT INTO server_settings (key, value, encrypted, updated_at, updated_by)
			 VALUES ($1, $2, $3, now(), $4)
			 ON CONFLICT (key) DO UPDATE
			   SET value      = EXCLUDED.value,
			       encrypted  = EXCLUDED.encrypted,
			       updated_at = EXCLUDED.updated_at,
			       updated_by = EXCLUDED.updated_by`,
			key, storeValue, kd.Encrypted, adminIDParam,
		)
		if execErr != nil {
			return nil, fmt.Errorf("settings: upsert %q: %w", key, execErr)
		}
		changed[key] = v
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("settings: commit: %w", err)
	}

	// Invalidate before waiting for a reload, so a pre-commit load cannot
	// publish as fresh if this request is canceled while it waits.
	s.invalidateCache(changed)
	if reloadErr := s.loadCache(ctx); reloadErr != nil {
		slog.Error("settings: cache reload after Put failed", "error", reloadErr)
		// Don't return the reload error — the DB write succeeded.
	}

	return changed, nil
}

// invalidateCache withdraws trust only for locally written security settings.
// A committed value is not installed directly: another writer may already have
// committed a newer value before this goroutine resumes. Only a revision-checked
// reload can restore trust. Unrelated values retain ordinary TTL semantics.
func (s *SettingsStore) invalidateCache(changed map[string]string) {
	s.mu.Lock()
	s.cacheRevision++
	s.loadGeneration++
	for key := range changed {
		kd := KeysByKey[key]
		if key == "app.url" || key == "registration.mode" || kd.UnavailableDefault != "" {
			cs := s.cache[key]
			if cs.Source == "env" && !cs.Invalid {
				continue // Keep the already resolved, explicit operator policy.
			}
			if !cs.Locked {
				cs = CachedSetting{Source: "default", Encrypted: kd.Encrypted}
			}
			cs.Value = kd.Default
			if kd.UnavailableDefault != "" {
				cs.Value = kd.UnavailableDefault
			}
			cs.Unavailable = true
			s.cache[key] = cs
		}
	}
	s.lastLoad = time.Time{}
	s.mu.Unlock()
}

// validateKeys checks each update on its own: a registered key, not locked
// by an environment variable, a valid value, and an encryption key for an
// encrypted value.
func validateKeys(updates map[string]*string, current map[string]CachedSetting, canEncrypt bool) error {
	for key, valPtr := range updates {
		kd, ok := KeysByKey[key]
		if !ok {
			return fmt.Errorf("unknown settings key %q: %w", key, ErrValidation)
		}
		// Locked (env-overridden) fields cannot be changed via the API.
		if cs := current[key]; cs.Locked {
			envVar := cs.EnvVar
			if envVar == "" {
				envVar = kd.EnvVar
			}
			return fmt.Errorf("setting %q is locked by environment variable %q and cannot be changed via the API: %w", key, envVar, ErrValidation)
		}
		if valPtr == nil {
			continue // delete → revert to default
		}
		v := *valPtr
		// Masked sentinel for encrypted fields = keep current value.
		if v == sentinelMasked && kd.Encrypted {
			continue
		}
		if kd.Validate != nil {
			if err := kd.Validate(v); err != nil {
				return fmt.Errorf("%w: %w", ErrValidation, err)
			}
		}
		if kd.Encrypted && !canEncrypt {
			return fmt.Errorf("cannot store encrypted setting %q: ENCRYPTION_KEY is not configured: %w", key, ErrValidation)
		}
	}
	return nil
}

// validateCrossField checks the rules over several keys of this package on
// the values after a write (w.After) and the updates it makes. A rule applies
// when the write changes one of its values: a combination that exists already,
// for example through environment variables, does not block other settings.
func (s *SettingsStore) validateCrossField(w Write, updates map[string]*string) error {
	if w.After["registration.mode"] == "open" && (w.changes("registration.mode") || w.changes(smtpDeliveryKeys...)) {
		if err := validateSMTPDeliverySettings(w.After); err != nil {
			return fmt.Errorf("registration.mode=open requires complete SMTP delivery settings: %w", err)
		}
	}
	if w.After["library.sync_auto_import"] == "true" && w.After["library.sync_enabled"] != "true" &&
		w.changes("library.sync_auto_import", "library.sync_enabled") {
		return fmt.Errorf("library.sync_auto_import=true requires library.sync_enabled=true: %w", ErrValidation)
	}
	if w.After["hotfolder.mode"] != "disabled" && w.changes("hotfolder.mode") && os.Getenv("HOTFOLDER_PATH") == "" {
		return fmt.Errorf("hotfolder.mode requires the HOTFOLDER_PATH environment variable to be set: %w", ErrValidation)
	}
	if s.storageBackend == "s3" {
		if v, ok := updates["library.sync_enabled"]; ok && v != nil && *v == "true" {
			return fmt.Errorf("library.sync_enabled requires local storage backend (current: s3): %w", ErrValidation)
		}
		if v, ok := updates["library.sync_auto_import"]; ok && v != nil && *v == "true" {
			return fmt.Errorf("library.sync_auto_import requires local storage backend (current: s3): %w", ErrValidation)
		}
	}
	return nil
}

// Reload re-reads all rows from the DB and rebuilds the in-memory cache.
// Call this if the DB was modified by an external process.
func (s *SettingsStore) Reload(ctx context.Context) error {
	return s.loadCache(ctx)
}

// ---- Test-only helpers ----
// Kept in store.go (not _test.go) so they share the unexported field access
// without exporting. They are only called from tests in the same package.

func (s *SettingsStore) setLastLoadForTest(t time.Time) {
	s.mu.Lock()
	s.lastLoad = t
	s.mu.Unlock()
}

func (s *SettingsStore) rebuildCountForTest() uint64 {
	return s.rebuildCount.Load()
}

// GetInt returns the integer value of a registered setting.
// Returns an error if the setting is missing OR not parseable as int.
func (s *SettingsStore) GetInt(key string) (int, error) {
	cs := s.Get(key)
	if cs.Value == "" {
		return 0, fmt.Errorf("setting %q has no value", key)
	}
	n, err := strconv.Atoi(cs.Value)
	if err != nil {
		return 0, fmt.Errorf("setting %q is not an integer (got %q): %w", key, cs.Value, err)
	}
	return n, nil
}

// waitForRebuildAfterForTest blocks until at least one rebuild has started
// after the provided baseline counter, or timeout fires. Tests must capture the
// baseline before the Get call that triggers the fire-and-forget rebuild.
func (s *SettingsStore) waitForRebuildAfterForTest(start uint64, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if s.rebuildCount.Load() > start {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return fmt.Errorf("timeout waiting for rebuild")
}

// waitForRebuildDoneAfterForTest is waitForRebuildAfterForTest that also
// waits until no rebuild is running, so the started one has finished.
func (s *SettingsStore) waitForRebuildDoneAfterForTest(start uint64, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if s.rebuildCount.Load() > start && !s.rebuilding.Load() {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return fmt.Errorf("timeout waiting for rebuild to finish")
}
