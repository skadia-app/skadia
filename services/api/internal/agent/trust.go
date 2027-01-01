package agent

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// TrustLevel is how far confirmed write tools may run without a click.
type TrustLevel string

const (
	// TrustAsk asks before every write. It is the level of every model
	// without a stored row and is never stored itself.
	TrustAsk TrustLevel = "ask"
	// TrustAutoSingle runs writes that touch exactly one object, delete
	// nothing and do not act broadly.
	TrustAutoSingle TrustLevel = "auto_single"
	// TrustAutoAll runs all enabled write tools within the instance limits.
	TrustAutoAll TrustLevel = "auto_all"
)

// MaxAutoConfirmLevelSettingKey is the server_settings key of the
// instance-wide cap on trust levels.
const MaxAutoConfirmLevelSettingKey = "chat.max_auto_confirm_level"

// DefaultMaxAutoConfirmLevel applies when the instance has no cap stored.
const DefaultMaxAutoConfirmLevel = TrustAutoSingle

// maxModelLabelRunes matches the length check on chat_write_trust.model_label.
const maxModelLabelRunes = 200

var (
	// ErrTrustSessionNotFound is returned when a chat session does not exist
	// or belongs to another user.
	ErrTrustSessionNotFound = errors.New("chat session not found")
	// ErrInvalidTrustLevel is returned for a level outside ask, auto_single
	// and auto_all.
	ErrInvalidTrustLevel = errors.New("invalid write trust level")
	// ErrInvalidModelIdentity is returned for an identity hash that is not a
	// lowercase hex SHA-256 digest or an identity without a label.
	ErrInvalidModelIdentity = errors.New("invalid model identity")

	identityHashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ParseTrustLevel returns the level for s and whether s names one.
func ParseTrustLevel(s string) (TrustLevel, bool) {
	switch TrustLevel(s) {
	case TrustAsk, TrustAutoSingle, TrustAutoAll:
		return TrustLevel(s), true
	}
	return "", false
}

func (l TrustLevel) rank() int {
	switch l {
	case TrustAutoSingle:
		return 1
	case TrustAutoAll:
		return 2
	}
	return 0
}

// MinTrustLevel returns the more restrictive of a and b. Unknown values
// count as ask.
func MinTrustLevel(a, b TrustLevel) TrustLevel {
	switch min(a.rank(), b.rank()) {
	case 2:
		return TrustAutoAll
	case 1:
		return TrustAutoSingle
	}
	return TrustAsk
}

// ModelIdentity identifies the tool model a trust level belongs to. Hash is
// a lowercase hex SHA-256 over backend type, API host, API path and model
// name; Label is the model name for display. Neither carries the API key,
// and neither stores the host in clear text. The hash is unsalted, so whoever
// can read it can confirm a guessed backend, host, path and model by hashing
// them; it hides the host only from readers who cannot guess it.
type ModelIdentity struct {
	Hash  string
	Label string
}

// modelIdentityVersion is mixed into the hash so a future change of the
// input fields cannot collide with hashes stored today.
const modelIdentityVersion = "chat-write-trust-identity/v1"

// ModelIdentityFor derives the identity of a resolved tool-model
// configuration, including the user's model override. The API key, the URL
// scheme, user info, query and the context window are deliberately left out.
func ModelIdentityFor(cfg LLMConfig) (ModelIdentity, error) {
	modelName := strings.TrimSpace(cfg.Model)
	if modelName == "" {
		return ModelIdentity{}, fmt.Errorf("%w: model name is empty", ErrInvalidModelIdentity)
	}
	backend := strings.ToLower(strings.TrimSpace(cfg.BackendType))
	if backend == "" {
		return ModelIdentity{}, fmt.Errorf("%w: backend type is empty", ErrInvalidModelIdentity)
	}
	parsed, err := url.Parse(strings.TrimSpace(cfg.BaseURL))
	if err != nil {
		// The parse error can echo the URL; keep it out of the message.
		return ModelIdentity{}, fmt.Errorf("%w: API base URL cannot be parsed", ErrInvalidModelIdentity)
	}
	host := strings.ToLower(parsed.Host)
	if host == "" {
		return ModelIdentity{}, fmt.Errorf("%w: API host is empty", ErrInvalidModelIdentity)
	}
	apiPath := strings.TrimRight(parsed.EscapedPath(), "/")

	h := sha256.New()
	for _, field := range []string{modelIdentityVersion, backend, host, apiPath, modelName} {
		// Length-prefix every field so no two field lists hash the same.
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(field)))
		h.Write(n[:])
		h.Write([]byte(field))
	}
	return ModelIdentity{
		Hash:  hex.EncodeToString(h.Sum(nil)),
		Label: truncateRunes(modelName, maxModelLabelRunes),
	}, nil
}

// ValidIdentityHash reports whether hash is a lowercase hex SHA-256 digest,
// the form of ModelIdentity.Hash.
func ValidIdentityHash(hash string) bool {
	return identityHashPattern.MatchString(hash)
}

func validSessionID(sessionID string) bool {
	_, err := uuid.Parse(sessionID)
	return err == nil
}

// ModelTrust is a stored trust level of one model.
type ModelTrust struct {
	IdentityHash string
	ModelLabel   string
	Level        TrustLevel
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// SessionTrustState is the write-trust state of one chat session.
type SessionTrustState struct {
	// AutoConfirmIdentity is the identity hash of the model the session
	// grant was given for; empty means no grant. A grant means auto_single
	// for that model only.
	AutoConfirmIdentity string
	// ForeignContentSeenAt is when third-party text first reached the model
	// in this session; nil means never.
	ForeignContentSeenAt *time.Time
}

// TrustStore reads and writes write-trust state. It belongs to the assistant
// alone: no other access has a level or a session. Implementations must read
// from shared storage on every call: several API replicas decide on the same
// sessions, and a lowered instance cap has to apply at once.
type TrustStore interface {
	// ModelLevel returns the stored level of a model, or ask without a row.
	ModelLevel(ctx context.Context, userID, identityHash string) (TrustLevel, error)
	// ListModelLevels returns all stored levels of a user, newest first.
	ListModelLevels(ctx context.Context, userID string) ([]ModelTrust, error)
	// SetModelLevel stores a level for a model; ask removes the row.
	SetModelLevel(ctx context.Context, userID string, identity ModelIdentity, level TrustLevel) error
	// RemoveModelLevel removes a stored level; a missing row is no error.
	RemoveModelLevel(ctx context.Context, userID, identityHash string) error
	// SessionState returns the trust state of a session owned by the user,
	// or ErrTrustSessionNotFound.
	SessionState(ctx context.Context, userID, sessionID string) (SessionTrustState, error)
	// SetSessionAutoConfirm grants auto_single in the session for the model
	// with this identity hash; an empty hash clears the grant.
	SetSessionAutoConfirm(ctx context.Context, userID, sessionID, identityHash string) error
	// MarkForeignContentSeen records that third-party text reached the
	// model in the session. The first time is kept.
	MarkForeignContentSeen(ctx context.Context, userID, sessionID string) error
	// MaxAutoConfirmLevel returns the instance cap. A missing setting means
	// auto_single; an unreadable or invalid one means ask.
	MaxAutoConfirmLevel(ctx context.Context) (TrustLevel, error)
}

// PostgresTrustStore keeps write-trust state in the database. Every query
// filters by user explicitly, in addition to row-level security.
type PostgresTrustStore struct {
	DB *database.DB
}

// NewPostgresTrustStore returns a TrustStore backed by db.
func NewPostgresTrustStore(db *database.DB) *PostgresTrustStore {
	return &PostgresTrustStore{DB: db}
}

var _ TrustStore = (*PostgresTrustStore)(nil)

func (s *PostgresTrustStore) ModelLevel(ctx context.Context, userID, identityHash string) (TrustLevel, error) {
	if !ValidIdentityHash(identityHash) {
		return TrustAsk, ErrInvalidModelIdentity
	}
	level := TrustAsk
	err := s.DB.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		var raw string
		err := tx.QueryRow(ctx, `
			SELECT level FROM chat_write_trust
			WHERE user_id = $1 AND identity_hash = $2
		`, userID, identityHash).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if parsed, ok := ParseTrustLevel(raw); ok {
			level = parsed
		}
		return nil
	})
	if err != nil {
		return TrustAsk, fmt.Errorf("read model write trust: %w", err)
	}
	return level, nil
}

func (s *PostgresTrustStore) ListModelLevels(ctx context.Context, userID string) ([]ModelTrust, error) {
	out := []ModelTrust{}
	err := s.DB.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT identity_hash, model_label, level, created_at, updated_at
			FROM chat_write_trust
			WHERE user_id = $1
			ORDER BY updated_at DESC, identity_hash
		`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var row ModelTrust
			var raw string
			if err := rows.Scan(&row.IdentityHash, &row.ModelLabel, &raw, &row.CreatedAt, &row.UpdatedAt); err != nil {
				return err
			}
			level, ok := ParseTrustLevel(raw)
			if !ok {
				level = TrustAsk
			}
			row.Level = level
			out = append(out, row)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("list model write trust: %w", err)
	}
	return out, nil
}

func (s *PostgresTrustStore) SetModelLevel(ctx context.Context, userID string, identity ModelIdentity, level TrustLevel) error {
	if _, ok := ParseTrustLevel(string(level)); !ok {
		return ErrInvalidTrustLevel
	}
	if !ValidIdentityHash(identity.Hash) {
		return ErrInvalidModelIdentity
	}
	if level == TrustAsk {
		return s.RemoveModelLevel(ctx, userID, identity.Hash)
	}
	label := truncateRunes(strings.TrimSpace(identity.Label), maxModelLabelRunes)
	if label == "" {
		return ErrInvalidModelIdentity
	}
	err := s.DB.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO chat_write_trust (user_id, identity_hash, model_label, level)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (user_id, identity_hash) DO UPDATE
			SET model_label = EXCLUDED.model_label,
			    level = EXCLUDED.level,
			    updated_at = now()
			WHERE chat_write_trust.user_id = $1
		`, userID, identity.Hash, label, string(level))
		return err
	})
	if err != nil {
		return fmt.Errorf("store model write trust: %w", err)
	}
	return nil
}

func (s *PostgresTrustStore) RemoveModelLevel(ctx context.Context, userID, identityHash string) error {
	if !ValidIdentityHash(identityHash) {
		return ErrInvalidModelIdentity
	}
	err := s.DB.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			DELETE FROM chat_write_trust
			WHERE user_id = $1 AND identity_hash = $2
		`, userID, identityHash)
		return err
	})
	if err != nil {
		return fmt.Errorf("remove model write trust: %w", err)
	}
	return nil
}

func (s *PostgresTrustStore) SessionState(ctx context.Context, userID, sessionID string) (SessionTrustState, error) {
	if !validSessionID(sessionID) {
		return SessionTrustState{}, ErrTrustSessionNotFound
	}
	var state SessionTrustState
	err := s.DB.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		var identity *string
		err := tx.QueryRow(ctx, `
			SELECT auto_confirm_identity, foreign_content_seen_at
			FROM chat_sessions
			WHERE id = $1 AND user_id = $2
		`, sessionID, userID).Scan(&identity, &state.ForeignContentSeenAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTrustSessionNotFound
		}
		if err != nil {
			return err
		}
		if identity != nil {
			state.AutoConfirmIdentity = *identity
		}
		return nil
	})
	if errors.Is(err, ErrTrustSessionNotFound) {
		return SessionTrustState{}, err
	}
	if err != nil {
		return SessionTrustState{}, fmt.Errorf("read session write trust: %w", err)
	}
	return state, nil
}

func (s *PostgresTrustStore) SetSessionAutoConfirm(ctx context.Context, userID, sessionID, identityHash string) error {
	var value *string
	if identityHash != "" {
		if !ValidIdentityHash(identityHash) {
			return ErrInvalidModelIdentity
		}
		value = &identityHash
	}
	return s.updateSession(ctx, userID, sessionID, "store session write trust", `
		UPDATE chat_sessions SET auto_confirm_identity = $3
		WHERE id = $1 AND user_id = $2
	`, value)
}

// MarkForeignContentSeen sets the mark once. A session that already carries
// it is not written again (every turn of a marked session marks it anew);
// when no row changed, a read tells an already marked session from a
// missing one.
func (s *PostgresTrustStore) MarkForeignContentSeen(ctx context.Context, userID, sessionID string) error {
	err := s.updateSession(ctx, userID, sessionID, "mark foreign content", `
		UPDATE chat_sessions
		SET foreign_content_seen_at = now()
		WHERE id = $1 AND user_id = $2 AND foreign_content_seen_at IS NULL
	`)
	if !errors.Is(err, ErrTrustSessionNotFound) {
		return err
	}
	if _, err := s.SessionState(ctx, userID, sessionID); err != nil {
		return err
	}
	return nil
}

// updateSession runs a one-row update of a session owned by the user and
// returns ErrTrustSessionNotFound when no row matched. The updated_at
// trigger on chat_sessions bumps the session; both updates happen during an
// active turn, which touches the session anyway.
func (s *PostgresTrustStore) updateSession(ctx context.Context, userID, sessionID, op, sql string, extra ...any) error {
	if !validSessionID(sessionID) {
		return ErrTrustSessionNotFound
	}
	args := append([]any{sessionID, userID}, extra...)
	err := s.DB.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, sql, args...)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrTrustSessionNotFound
		}
		return nil
	})
	if errors.Is(err, ErrTrustSessionNotFound) {
		return err
	}
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	return nil
}

// MaxAutoConfirmLevel reads the cap straight from server_settings on every
// call, bypassing any per-process settings cache.
func (s *PostgresTrustStore) MaxAutoConfirmLevel(ctx context.Context) (TrustLevel, error) {
	var (
		raw       string
		encrypted bool
	)
	err := s.DB.Pool.QueryRow(dbaccount.System(ctx, dbaccount.Settings), `
		SELECT value, encrypted FROM server_settings WHERE key = $1
	`, MaxAutoConfirmLevelSettingKey).Scan(&raw, &encrypted)
	if errors.Is(err, pgx.ErrNoRows) {
		return DefaultMaxAutoConfirmLevel, nil
	}
	if err != nil {
		return TrustAsk, fmt.Errorf("read max auto-confirm level: %w", err)
	}
	return capLevelFromSetting(raw, encrypted), nil
}

// capLevelFromSetting interprets a stored cap. It fails closed: an encrypted
// or unknown value yields ask.
func capLevelFromSetting(raw string, encrypted bool) TrustLevel {
	if encrypted {
		return TrustAsk
	}
	level, ok := ParseTrustLevel(strings.TrimSpace(raw))
	if !ok {
		return TrustAsk
	}
	return level
}

// StoreMaxAutoConfirmLevel writes the instance cap to server_settings,
// unencrypted, bypassing the cached settings store: PostgresTrustStore reads
// the row directly on every decision, so the new cap applies at once on all
// replicas. updatedBy is the admin's user ID or "".
func StoreMaxAutoConfirmLevel(ctx context.Context, db *database.DB, level TrustLevel, updatedBy string) error {
	if _, ok := ParseTrustLevel(string(level)); !ok {
		return ErrInvalidTrustLevel
	}
	if db == nil || db.Pool == nil {
		return fmt.Errorf("store max auto-confirm level: database is not configured")
	}
	var updatedByArg any
	if _, err := uuid.Parse(updatedBy); err == nil {
		updatedByArg = updatedBy
	}
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO server_settings (key, value, encrypted, updated_at, updated_by)
		VALUES ($1, $2, false, now(), $3)
		ON CONFLICT (key) DO UPDATE
		SET value = EXCLUDED.value,
		    encrypted = false,
		    updated_at = EXCLUDED.updated_at,
		    updated_by = EXCLUDED.updated_by
	`, MaxAutoConfirmLevelSettingKey, string(level), updatedByArg); err != nil {
		return fmt.Errorf("store max auto-confirm level: %w", err)
	}
	return nil
}
