package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

// WriteCard identifies the one confirmation that may release a reserved write.
// Every part has to match: a confirmation that differs in any of them belongs
// to another request and proves nothing about this one.
type WriteCard struct {
	UserID         string
	SessionID      string
	ToolCallID     string
	Tool           string
	ActionID       string
	ConfirmationID string
	ExpiresAt      time.Time
	Interactive    bool
	// Args, when set, must be the arguments the card still holds.
	Args json.RawMessage
}

// CardState is what the stored confirmation proves about its write.
type CardState string

const (
	// CardMissing proves nothing: the row is gone or belongs to another request.
	CardMissing   CardState = "missing"
	CardPending   CardState = "pending"
	CardConfirmed CardState = "confirmed"
	// CardConsumed means that a process started the write.
	CardConsumed CardState = "consumed"
	CardDeclined CardState = "declined"
	CardTimeout  CardState = "timeout"
	// CardCancelled was withdrawn before an answer, CardRevoked after a yes.
	CardCancelled CardState = "cancelled"
	CardRevoked   CardState = "revoked"
)

// ErrCardUnusable says that a card does not release its write (any more).
var ErrCardUnusable = errors.New("confirmation does not release this write")

func (w WriteCard) target() target {
	return targetFor(&PendingConfirm{
		UserID: CanonicalConfirmationID(w.UserID), SessionID: CanonicalConfirmationID(w.SessionID), ToolCallID: w.ToolCallID,
		Kind: ConfirmKindWriteTool, Tool: w.Tool, ActionID: w.ActionID,
		ConfirmationID: w.ConfirmationID, ExpiresAt: w.ExpiresAt, interactive: w.Interactive,
	})
}

func (c *confirmationRow) cardState() CardState {
	switch {
	case c.consumed:
		return CardConsumed
	case c.status == "cancelled" && c.response().revoked():
		return CardRevoked
	}
	return CardState(c.status)
}

func (r ConfirmResponse) revoked() bool {
	var meta struct {
		Confirmed bool `json:"confirmed"`
	}
	return json.Unmarshal(r.Metadata, &meta) == nil && meta.Confirmed
}

// lockCard returns the row of the card within tx, or nil without proof. An
// error means that nothing could be read, which is not the same.
func (m *ConfirmationManager) lockCard(ctx context.Context, tx pgx.Tx, t target, args json.RawMessage) (*confirmationRow, error) {
	if m.pool == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		if c := m.local[confirmKey(t.session, t.call)]; t.matches(c) {
			v := *c
			return &v, nil
		}
		return nil, nil
	}
	c, err := t.lock(ctx, tx, args)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !t.matches(c) {
		return nil, nil
	}
	return c, nil
}

// ReadCard locks the card within the transaction that holds the slot of its
// write and says what it proves.
func (m *ConfirmationManager) ReadCard(ctx context.Context, tx pgx.Tx, card WriteCard) (CardState, ConfirmResponse, error) {
	c, err := m.lockCard(ctx, tx, card.target(), nil)
	if err != nil || c == nil {
		return CardMissing, ConfirmResponse{}, err
	}
	return c.cardState(), c.response(), nil
}

// WithdrawCard revokes an unused card within tx, so that no late answer can
// release the write any more.
func (m *ConfirmationManager) WithdrawCard(ctx context.Context, tx pgx.Tx, card WriteCard) error {
	_, err := m.moveCard(ctx, tx, card, cancelRegistration, nil)
	return err
}

// ConsumeCard uses up a yes within tx, in which the write then runs: both are
// saved together or not at all. check runs once every lock is held; the
// deadline is compared last, directly before the card is used up.
func (m *ConfirmationManager) ConsumeCard(ctx context.Context, tx pgx.Tx, card WriteCard, check func() error) (ConfirmResponse, json.RawMessage, error) {
	c, err := m.moveCard(ctx, tx, card, consume, check)
	if err != nil {
		return ConfirmResponse{}, nil, err
	}
	return c.response(), c.Args, nil
}

func (m *ConfirmationManager) moveCard(ctx context.Context, tx pgx.Tx, card WriteCard, op transition, check func() error) (*confirmationRow, error) {
	t := card.target()
	c, err := m.lockCard(ctx, tx, t, card.Args)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, ErrCardUnusable
	}
	if check != nil {
		if err := check(); err != nil {
			return nil, err
		}
	}
	before := *c
	before.Args = bytes.Clone(c.Args)
	if m.pool == nil {
		if _, ok := m.change(ctx, t, op, ConfirmResponse{}); !ok {
			return nil, ErrCardUnusable
		}
		return &before, nil
	}
	now, err := database.Clock(ctx, tx)
	if err != nil {
		return nil, err
	}
	if !c.apply(op, ConfirmResponse{}, now) {
		return nil, ErrCardUnusable
	}
	if err := t.save(ctx, tx, c, op, now); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrCardUnusable
		}
		return nil, err
	}
	return &before, nil
}

// Card identifies the registration for a write that is bound to it, together
// with the arguments the owner checked before asking.
func (r *ChatRegistration) Card() WriteCard {
	p := r.p
	return WriteCard{p.UserID, p.SessionID, p.ToolCallID, p.Tool, p.ActionID, p.ConfirmationID, p.ExpiresAt, p.interactive, bytes.Clone(p.Args)}
}

// BindTTL is how long a reserved write may wait for its registration, its
// answer and its start together.
func (m *ConfirmationManager) BindTTL() time.Duration { return min(m.ttl, 5*time.Minute) }
