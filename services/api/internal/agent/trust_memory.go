package agent

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"
)

// MemoryTrustStore is an in-process TrustStore for tests and the
// deterministic conversation suite. It follows the same rules as the
// database store: per-user isolation, ask deletes, sessions must belong to
// the user, and the cap fails closed.
type MemoryTrustStore struct {
	mu       sync.Mutex
	levels   map[string]map[string]ModelTrust // user -> identity hash -> row
	sessions map[string]*memoryTrustSession   // session -> state
	capSet   bool
	capValue string
	now      func() time.Time
}

type memoryTrustSession struct {
	userID string
	state  SessionTrustState
}

// NewMemoryTrustStore returns an empty store without an instance cap, so the
// cap is DefaultMaxAutoConfirmLevel.
func NewMemoryTrustStore() *MemoryTrustStore {
	return &MemoryTrustStore{
		levels:   map[string]map[string]ModelTrust{},
		sessions: map[string]*memoryTrustSession{},
		now:      time.Now,
	}
}

var _ TrustStore = (*MemoryTrustStore)(nil)

// AddSession registers a chat session owned by userID.
func (s *MemoryTrustStore) AddSession(userID, sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[sessionID] = &memoryTrustSession{userID: userID}
}

// SetMaxAutoConfirmSetting stores the raw cap value as an admin would.
func (s *MemoryTrustStore) SetMaxAutoConfirmSetting(raw string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.capSet = true
	s.capValue = raw
}

// ClearMaxAutoConfirmSetting removes the cap, restoring the default.
func (s *MemoryTrustStore) ClearMaxAutoConfirmSetting() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.capSet = false
	s.capValue = ""
}

func (s *MemoryTrustStore) ModelLevel(_ context.Context, userID, identityHash string) (TrustLevel, error) {
	if !ValidIdentityHash(identityHash) {
		return TrustAsk, ErrInvalidModelIdentity
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if row, ok := s.levels[userID][identityHash]; ok {
		return row.Level, nil
	}
	return TrustAsk, nil
}

func (s *MemoryTrustStore) ListModelLevels(_ context.Context, userID string) ([]ModelTrust, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ModelTrust, 0, len(s.levels[userID]))
	for _, row := range s.levels[userID] {
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].IdentityHash < out[j].IdentityHash
	})
	return out, nil
}

func (s *MemoryTrustStore) SetModelLevel(ctx context.Context, userID string, identity ModelIdentity, level TrustLevel) error {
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
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	rows := s.levels[userID]
	if rows == nil {
		rows = map[string]ModelTrust{}
		s.levels[userID] = rows
	}
	row, ok := rows[identity.Hash]
	if !ok {
		row = ModelTrust{IdentityHash: identity.Hash, CreatedAt: now}
	}
	row.ModelLabel = label
	row.Level = level
	row.UpdatedAt = now
	rows[identity.Hash] = row
	return nil
}

func (s *MemoryTrustStore) RemoveModelLevel(_ context.Context, userID, identityHash string) error {
	if !ValidIdentityHash(identityHash) {
		return ErrInvalidModelIdentity
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.levels[userID], identityHash)
	return nil
}

func (s *MemoryTrustStore) ownedSession(userID, sessionID string) (*memoryTrustSession, error) {
	sess, ok := s.sessions[sessionID]
	if !ok || sess.userID != userID {
		return nil, ErrTrustSessionNotFound
	}
	return sess, nil
}

func (s *MemoryTrustStore) SessionState(_ context.Context, userID, sessionID string) (SessionTrustState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, err := s.ownedSession(userID, sessionID)
	if err != nil {
		return SessionTrustState{}, err
	}
	state := sess.state
	if state.ForeignContentSeenAt != nil {
		seen := *state.ForeignContentSeenAt
		state.ForeignContentSeenAt = &seen
	}
	return state, nil
}

func (s *MemoryTrustStore) SetSessionAutoConfirm(_ context.Context, userID, sessionID, identityHash string) error {
	if identityHash != "" && !ValidIdentityHash(identityHash) {
		return ErrInvalidModelIdentity
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, err := s.ownedSession(userID, sessionID)
	if err != nil {
		return err
	}
	sess.state.AutoConfirmIdentity = identityHash
	return nil
}

func (s *MemoryTrustStore) MarkForeignContentSeen(_ context.Context, userID, sessionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, err := s.ownedSession(userID, sessionID)
	if err != nil {
		return err
	}
	if sess.state.ForeignContentSeenAt == nil {
		now := s.now()
		sess.state.ForeignContentSeenAt = &now
	}
	return nil
}

func (s *MemoryTrustStore) MaxAutoConfirmLevel(context.Context) (TrustLevel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.capSet {
		return DefaultMaxAutoConfirmLevel, nil
	}
	return capLevelFromSetting(s.capValue, false), nil
}
