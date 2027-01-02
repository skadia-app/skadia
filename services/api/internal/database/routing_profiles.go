package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// RoutingProfile is a persisted custom routing profile.
type RoutingProfile struct {
	ID              string                `json:"id"`
	UserID          *string               `json:"user_id,omitempty"`
	Name            string                `json:"name"`
	BaseProfile     string                `json:"base_profile"`
	SportTypes      []string              `json:"sport_types"`
	Predicates      []sport.Predicate     `json:"predicates"`
	ModifierFilters sport.ModifierFilters `json:"modifier_filters"`
	Config          []byte                `json:"config"`
	Source          string                `json:"source"`
	CreatedAt       time.Time             `json:"created_at"`
	UpdatedAt       time.Time             `json:"updated_at"`
}

// SportPredicates returns the sports of the profile. Older rows only have the
// list of sports.
func (p RoutingProfile) SportPredicates() ([]sport.Predicate, error) {
	if len(p.Predicates) > 0 {
		return p.Predicates, nil
	}
	return sport.PredicatesFromSportTypes(p.SportTypes)
}

// EditableBy reports whether the user may change the profile: only own ones.
func (p RoutingProfile) EditableBy(userID string) bool {
	return p.Source == routing.SourceUser && p.UserID != nil && *p.UserID == userID
}

// scanRoutingProfile scans one row into a RoutingProfile.
func scanRoutingProfile(row pgx.Row) (*RoutingProfile, error) {
	var p RoutingProfile
	var predicatesJSON, modifierFiltersJSON []byte
	err := row.Scan(
		&p.ID, &p.UserID, &p.Name, &p.BaseProfile,
		&p.SportTypes, &predicatesJSON, &modifierFiltersJSON, &p.Config, &p.Source,
		&p.CreatedAt, &p.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if len(predicatesJSON) > 0 {
		if err := json.Unmarshal(predicatesJSON, &p.Predicates); err != nil {
			return nil, fmt.Errorf("unmarshal predicates: %w", err)
		}
	}
	if p.Predicates == nil {
		p.Predicates = []sport.Predicate{}
	}
	if len(modifierFiltersJSON) > 0 {
		if err := json.Unmarshal(modifierFiltersJSON, &p.ModifierFilters); err != nil {
			return nil, fmt.Errorf("unmarshal modifier_filters: %w", err)
		}
	}
	return &p, nil
}

// routingProfileLockKey is the advisory lock of one profile. A variant holds it
// shared while it copies its base, every writer of an existing row holds it
// alone. Row locks do not serve here: the role that writes for the assistant
// may add profiles but not change any.
const routingProfileLockKey = `hashtextextended('routing_profile:' || $1::text, 0)`

func lockRoutingProfileTx(ctx context.Context, tx pgx.Tx, id string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+routingProfileLockKey+`)`, id); err != nil {
		return fmt.Errorf("lock routing profile: %w", err)
	}
	return nil
}

// LockVisibleRoutingProfileTx returns a profile the user sees, own or global,
// and keeps it unchanged until tx ends. Returns nil, nil when there is none.
func LockVisibleRoutingProfileTx(ctx context.Context, tx pgx.Tx, userID, id string) (*RoutingProfile, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(`+routingProfileLockKey+`)`, id); err != nil {
		return nil, fmt.Errorf("lock routing profile: %w", err)
	}
	return VisibleRoutingProfile(ctx, tx, userID, id)
}

// VisibleRoutingProfile resolves a catalogue selection without revealing another account's profiles.
func VisibleRoutingProfile(ctx context.Context, q Querier, userID, id string) (*RoutingProfile, error) {
	p, err := scanRoutingProfile(q.QueryRow(ctx,
		routingProfileSelect+` WHERE id = $1 AND (user_id = $2 OR user_id IS NULL)`, id, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get routing profile: %w", err)
	}
	return p, nil
}

const routingProfileSelect = `
SELECT id, user_id, name, base_profile, sport_types, predicates, modifier_filters, config, source, created_at, updated_at
FROM routing_profiles`

// ListRoutingProfiles returns all profiles visible to userID:
// those owned by the user and global profiles (user_id IS NULL).
func (db *DB) ListRoutingProfiles(ctx context.Context, userID string) ([]RoutingProfile, error) {
	rows, err := db.Pool.Query(ctx,
		routingProfileSelect+`
WHERE user_id = $1 OR user_id IS NULL
ORDER BY source, name`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list routing profiles: %w", err)
	}
	defer rows.Close()

	var result []RoutingProfile
	for rows.Next() {
		p, err := scanRoutingProfile(rows)
		if err != nil {
			return nil, fmt.Errorf("scan routing profile: %w", err)
		}
		result = append(result, *p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate routing profiles: %w", err)
	}
	return result, nil
}

// GetRoutingProfile fetches a single routing profile by UUID.
// Returns nil, nil when not found.
func (db *DB) GetRoutingProfile(ctx context.Context, id string) (*RoutingProfile, error) {
	p, err := scanRoutingProfile(db.Pool.QueryRow(ctx,
		routingProfileSelect+` WHERE id = $1`,
		id,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get routing profile: %w", err)
	}
	return p, nil
}

// GetRoutingProfileByName fetches a routing profile by owner + name.
// Used by SuggestRoutes to resolve custom profile references.
// Returns nil, nil when not found.
func (db *DB) GetRoutingProfileByName(ctx context.Context, userID, name string) (*RoutingProfile, error) {
	p, err := scanRoutingProfile(db.Pool.QueryRow(ctx,
		routingProfileSelect+` WHERE user_id = $1 AND name = $2`,
		userID, name,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get routing profile by name: %w", err)
	}
	return p, nil
}

// GetRoutingProfileByNameOrGlobal fetches a routing profile by name, preferring
// user-owned profiles over global (user_id IS NULL) profiles.
// Used by SuggestRoutes to resolve custom profile references including filesystem profiles.
// Returns nil, nil when not found.
func (db *DB) GetRoutingProfileByNameOrGlobal(ctx context.Context, userID, name string) (*RoutingProfile, error) {
	// ORDER BY user_id IS NULL: FALSE (0) sorts before TRUE (1) in ASC,
	// so user-owned profiles take precedence over global filesystem profiles.
	p, err := scanRoutingProfile(db.Pool.QueryRow(ctx,
		routingProfileSelect+`
WHERE (user_id = $1 OR user_id IS NULL) AND name = $2
ORDER BY user_id IS NULL
LIMIT 1`,
		userID, name,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get routing profile by name or global: %w", err)
	}
	return p, nil
}

// CreateRoutingProfile inserts a new user-owned routing profile and returns it.
func (db *DB) CreateRoutingProfile(ctx context.Context, userID, name, baseProfile string, predicates []sport.Predicate, modifierFilters sport.ModifierFilters, config []byte) (*RoutingProfile, error) {
	return insertRoutingProfile(ctx, db.Pool, userID, name, baseProfile, predicates, modifierFilters, config)
}

// CreateRoutingProfileTx is CreateRoutingProfile inside tx.
func CreateRoutingProfileTx(ctx context.Context, tx pgx.Tx, userID, name, baseProfile string, predicates []sport.Predicate, modifierFilters sport.ModifierFilters, config []byte) (*RoutingProfile, error) {
	return insertRoutingProfile(ctx, tx, userID, name, baseProfile, predicates, modifierFilters, config)
}

// ErrRoutingProfileNameTaken says that the user has a profile of that name.
var ErrRoutingProfileNameTaken = errors.New("profile name already exists")

// routingProfileSportColumns returns the columns that say which sports a
// profile is for: sport_types, predicates and modifier_filters.
func routingProfileSportColumns(predicates []sport.Predicate, filters sport.ModifierFilters) (sportTypes []string, predicatesJSON, filtersJSON []byte, err error) {
	if predicates == nil {
		predicates = []sport.Predicate{}
	}
	if err := sport.ValidatePredicates(predicates, false); err != nil {
		return nil, nil, nil, fmt.Errorf("validate routing profile predicates: %w", err)
	}
	if predicatesJSON, err = json.Marshal(predicates); err != nil {
		return nil, nil, nil, fmt.Errorf("marshal predicates: %w", err)
	}
	if filtersJSON, err = json.Marshal(filters); err != nil {
		return nil, nil, nil, fmt.Errorf("marshal modifier_filters: %w", err)
	}
	return sport.SportTypesFromPredicates(predicates), predicatesJSON, filtersJSON, nil
}

func insertRoutingProfile(ctx context.Context, q Querier, userID, name, baseProfile string, predicates []sport.Predicate, modifierFilters sport.ModifierFilters, config []byte) (*RoutingProfile, error) {
	sportTypes, predicatesJSON, modifierFiltersJSON, err := routingProfileSportColumns(predicates, modifierFilters)
	if err != nil {
		return nil, err
	}
	p, err := scanRoutingProfile(q.QueryRow(ctx, `
INSERT INTO routing_profiles (user_id, name, base_profile, sport_types, predicates, modifier_filters, config, source)
VALUES ($1, $2, $3, $4, $5, $6, $7, 'user')
RETURNING id, user_id, name, base_profile, sport_types, predicates, modifier_filters, config, source, created_at, updated_at`,
		userID, name, baseProfile, sportTypes, predicatesJSON, modifierFiltersJSON, config,
	))
	if err != nil {
		return nil, routingProfileWriteError("create routing profile", err)
	}
	return p, nil
}

func routingProfileWriteError(action string, err error) error {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23505" {
		return fmt.Errorf("%s: %w", action, ErrRoutingProfileNameTaken)
	}
	return fmt.Errorf("%s: %w", action, err)
}

// UpdateRoutingProfile updates the name, sport types, and config of an existing profile.
// The profile is identified by id; caller is responsible for ownership checks.
func (db *DB) UpdateRoutingProfile(ctx context.Context, id, name string, predicates []sport.Predicate, modifierFilters sport.ModifierFilters, config []byte) (*RoutingProfile, error) {
	sportTypes, predicatesJSON, modifierFiltersJSON, err := routingProfileSportColumns(predicates, modifierFilters)
	if err != nil {
		return nil, err
	}
	var p *RoutingProfile
	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := lockRoutingProfileTx(ctx, tx, id); err != nil {
			return err
		}
		var err error
		p, err = scanRoutingProfile(tx.QueryRow(ctx, `
UPDATE routing_profiles
SET name = $2, sport_types = $3, predicates = $4, modifier_filters = $5, config = $6, updated_at = now()
WHERE id = $1
RETURNING id, user_id, name, base_profile, sport_types, predicates, modifier_filters, config, source, created_at, updated_at`,
			id, name, sportTypes, predicatesJSON, modifierFiltersJSON, config,
		))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("update routing profile: profile %s not found", id)
	}
	if err != nil {
		return nil, routingProfileWriteError("update routing profile", err)
	}
	return p, nil
}

// DeleteRoutingProfile deletes a routing profile, enforcing ownership.
// Returns an error when the profile does not exist or belongs to a different user.
func (db *DB) DeleteRoutingProfile(ctx context.Context, id, userID string) error {
	var deleted int64
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := lockRoutingProfileTx(ctx, tx, id); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM routing_profiles WHERE id = $1 AND user_id = $2`, id, userID)
		deleted = tag.RowsAffected()
		return err
	})
	if err != nil {
		return fmt.Errorf("delete routing profile: %w", err)
	}
	if deleted == 0 {
		return fmt.Errorf("delete routing profile: profile %s not found or not owned by user", id)
	}
	return nil
}

// UpsertGlobalProfile inserts or updates a global (user_id IS NULL) routing profile.
// source should be "system" (from config/badrouter/) or "filesystem" (from data/profiles/badrouter/).
// Conflicts on name (where user_id IS NULL) trigger an UPDATE.
func (db *DB) UpsertGlobalProfile(ctx context.Context, name, baseProfile string, predicates []sport.Predicate, modifierFilters sport.ModifierFilters, config []byte, source string) (*RoutingProfile, error) {
	sportTypes, predicatesJSON, modifierFiltersJSON, err := routingProfileSportColumns(predicates, modifierFilters)
	if err != nil {
		return nil, err
	}
	var p *RoutingProfile
	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		// A global profile keeps its name, so the row found here is the one the
		// statement below changes.
		var existing string
		err := tx.QueryRow(ctx, `SELECT id::text FROM routing_profiles WHERE user_id IS NULL AND name = $1`, name).Scan(&existing)
		if err == nil {
			err = lockRoutingProfileTx(ctx, tx, existing)
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		p, err = scanRoutingProfile(tx.QueryRow(ctx, `
INSERT INTO routing_profiles (user_id, name, base_profile, sport_types, predicates, modifier_filters, config, source)
VALUES (NULL, $1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (name) WHERE user_id IS NULL DO UPDATE
SET base_profile = EXCLUDED.base_profile,
    sport_types  = EXCLUDED.sport_types,
    predicates   = EXCLUDED.predicates,
    modifier_filters = EXCLUDED.modifier_filters,
    config       = EXCLUDED.config,
    source       = EXCLUDED.source,
    updated_at   = CASE
        WHEN routing_profiles.config IS DISTINCT FROM EXCLUDED.config
          OR routing_profiles.base_profile IS DISTINCT FROM EXCLUDED.base_profile
          OR routing_profiles.sport_types IS DISTINCT FROM EXCLUDED.sport_types
          OR routing_profiles.predicates IS DISTINCT FROM EXCLUDED.predicates
          OR routing_profiles.modifier_filters IS DISTINCT FROM EXCLUDED.modifier_filters
          OR routing_profiles.source IS DISTINCT FROM EXCLUDED.source
        THEN now()
        ELSE routing_profiles.updated_at
    END
RETURNING id, user_id, name, base_profile, sport_types, predicates, modifier_filters, config, source, created_at, updated_at`,
			name, baseProfile, sportTypes, predicatesJSON, modifierFiltersJSON, config, source,
		))
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("upsert global profile %q: %w", name, err)
	}
	return p, nil
}
