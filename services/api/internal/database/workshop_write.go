package database

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

var (
	ErrWorkshopStale   = errors.New("workshop data changed")
	ErrWorkshopTarget  = errors.New("workshop target not found")
	ErrWorkshopInvalid = errors.New("invalid workshop change")
	// ErrWorkshopBusy: another transaction holds the account's workshop
	// lock and the caller asked not to wait for it.
	ErrWorkshopBusy = errors.New("workshop is being changed")
	// ErrWorkshopServerOnly: a client request contains an operation kind
	// only the server creates. It is also an ErrWorkshopInvalid.
	ErrWorkshopServerOnly = fmt.Errorf("%w: operation kind is created by the server only", ErrWorkshopInvalid)
)

type WorkshopIssue struct {
	Key      string          `json:"key"`
	Code     string          `json:"code"`
	Target   workshop.Target `json:"target"`
	Severity string          `json:"severity"`
	// Scope is WorkshopIssueChange for an issue the previewed changes
	// raise, also at a later change they affect, and WorkshopIssueExisting
	// for one the account had before. Those belong to the review; a
	// blocking one still prevents the commit.
	Scope      string         `json:"scope,omitempty"`
	Parameters map[string]any `json:"parameters,omitempty"`
	Choices    []string       `json:"choices,omitempty"`
}

func workshopDigest(parts ...any) (string, error) {
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, p := range parts {
		if err := enc.Encode(p); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func (db *DB) workshopTx(ctx context.Context, userID string, opts pgx.TxOptions) (pgx.Tx, error) {
	if _, err := uuid.Parse(userID); err != nil {
		return nil, ErrWorkshopTarget
	}
	return beginUserTx(ctx, db.Pool, userID, opts)
}
