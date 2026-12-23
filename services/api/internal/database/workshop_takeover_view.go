package database

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// States of WorkshopTakeoverState.State.
const (
	// The account uses the dated history. Reconciliation is set when the
	// automatic switch found earlier equipment data.
	WorkshopTakeoverStateActivated = "activated"
	// The background job has not evaluated the current data yet.
	WorkshopTakeoverStateChecking = "checking"
	// The legacy data does not reconcile (Reason, Metric).
	WorkshopTakeoverStateUnbalanced = "unbalanced"
	// The takeover preview has blocking issues (Codes).
	WorkshopTakeoverStateBlocked = "blocked"
	// The last attempt met a transient failure; the next one starts at
	// NextAttemptAt.
	WorkshopTakeoverStateRetrying = "retrying"
	// The takeover failed for good (Reason) until the equipment data or
	// the server change.
	WorkshopTakeoverStateFailed = "failed"
	// The operator switched the automatic takeover off.
	WorkshopTakeoverStateDisabled = "disabled"
)

// WorkshopTakeoverState tells why an account still uses the legacy data,
// or, once switched, what the switch reconciled. Reading it never starts
// or changes an evaluation.
type WorkshopTakeoverState struct {
	State  string   `json:"state"`
	Reason string   `json:"reason,omitempty"`
	Metric string   `json:"metric,omitempty"`
	Codes  []string `json:"codes,omitempty"`
	// Items names the gear or parts behind Reason or Codes, as far as one
	// row causes them.
	Items          []WorkshopTakeoverItem          `json:"items,omitempty"`
	CheckedAt      *time.Time                      `json:"checkedAt,omitempty"`
	NextAttemptAt  *time.Time                      `json:"nextAttemptAt,omitempty"`
	Attempts       int                             `json:"attempts,omitempty"`
	Zone           string                          `json:"zone,omitempty"`
	ZoneSource     string                          `json:"zoneSource,omitempty"`
	Reconciliation *WorkshopTakeoverReconciliation `json:"reconciliation,omitempty"`
}

// WorkshopTakeoverItem is a gear or part that holds the takeover back,
// with its cause and, for a part, the gear it is recorded at today.
type WorkshopTakeoverItem struct {
	Target   workshop.Target `json:"target"`
	Code     string          `json:"code"`
	Metric   string          `json:"metric,omitempty"`
	Name     string          `json:"name,omitempty"`
	GearID   string          `json:"gearId,omitempty"`
	GearName string          `json:"gearName,omitempty"`
}

// workshopTakeoverItems names the stored items from the account's current
// legacy rows. A row that no longer exists keeps its ID only.
func workshopTakeoverItems(ctx context.Context, q Querier, userID string, stored []workshopTakeoverItem) ([]WorkshopTakeoverItem, error) {
	if len(stored) == 0 {
		return nil, nil
	}
	kinds, ids := make([]string, len(stored)), make([]string, len(stored))
	for i, item := range stored {
		kinds[i], ids[i] = item.Kind, item.ID
	}
	rows, err := q.Query(ctx, `SELECT i.n, coalesce(g.name, c.name, ''), coalesce(g.id::text, cg.id::text, ''), coalesce(cg.name, '')
 FROM unnest($2::text[], $3::text[]) WITH ORDINALITY AS i(kind, id, n)
 LEFT JOIN gear g ON i.kind='gear' AND g.user_id=$1 AND g.id::text=i.id
 LEFT JOIN gear_components c ON i.kind='part' AND c.user_id=$1 AND c.id::text=i.id
 LEFT JOIN gear cg ON cg.user_id=$1 AND cg.id=c.gear_id
 ORDER BY i.n`, userID, kinds, ids)
	if err != nil {
		return nil, fmt.Errorf("name workshop takeover items: %w", err)
	}
	defer rows.Close()
	out := make([]WorkshopTakeoverItem, 0, len(stored))
	for rows.Next() {
		var n int
		var item WorkshopTakeoverItem
		if err := rows.Scan(&n, &item.Name, &item.GearID, &item.GearName); err != nil {
			return nil, err
		}
		s := stored[n-1]
		item.Target, item.Code, item.Metric = workshop.Target{Kind: s.Kind, ID: s.ID}, s.Code, s.Metric
		out = append(out, item)
	}
	return out, rows.Err()
}

// WorkshopTakeoverReconciliation is the stored comparison of the legacy
// totals before the automatic switch with the totals of the dated history
// after it. A manual switch stores none.
type WorkshopTakeoverReconciliation struct {
	At        time.Time             `json:"at"`
	Before    workshop.LegacyTotals `json:"before"`
	After     workshop.LegacyTotals `json:"after"`
	Conflicts int                   `json:"conflicts"`
	// Costs counts the legacy amounts the takeover completed from other
	// evidence of the account.
	Costs *WorkshopTakeoverCosts `json:"costs,omitempty"`
	// Templates counts the legacy entries that received the only layout
	// of their type.
	Templates int `json:"templates,omitempty"`
	// Explanations attribute each change of a usage total to its cause.
	Explanations []workshop.LegacyExplanation `json:"explanations,omitempty"`
	// Fills and Positions are absent from reconciliations stored before
	// they were recorded.
	Fills     *workshop.LegacyFills     `json:"fills,omitempty"`
	Positions *workshop.LegacyPositions `json:"positions,omitempty"`
}

// WorkshopTakeoverCosts summarizes workshop.LegacyCostDefault: amounts
// given the only currency of the account, purchases and services paid by
// the only gear their part was recorded at, and part purchases booked as
// stock.
type WorkshopTakeoverCosts struct {
	Currency        string `json:"currency,omitempty"`
	CurrencyAmounts int    `json:"currencyAmounts,omitempty"`
	GearPayers      int    `json:"gearPayers,omitempty"`
	StockPayers     int    `json:"stockPayers,omitempty"`
}

// WorkshopTakeoverSummary is the archived row of an automatic switch. The
// names are the columns of workshop_takeover_checks.
type WorkshopTakeoverSummary struct {
	CheckedAt  time.Time `json:"checked_at"`
	Zone       string    `json:"zone"`
	ZoneSource string    `json:"zone_source"`
	// Reconciliation leaves out the stored readings, whose references are
	// those of the source account; nothing shows them after the switch.
	Reconciliation *WorkshopTakeoverReconciliation `json:"reconciliation"`
}

// RestoreWorkshopTakeoverSummary stores the summary of the switch with a
// journal restored in the same transaction. It reports false when the
// journal did not switch the account or the archive holds no comparison.
func RestoreWorkshopTakeoverSummary(ctx context.Context, tx pgx.Tx, userID string, s WorkshopTakeoverSummary) (bool, error) {
	if s.Reconciliation == nil || s.CheckedAt.IsZero() {
		return false, nil
	}
	reconciliation, err := json.Marshal(s.Reconciliation)
	if err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO workshop_takeover_checks(user_id,outcome,checked_at,zone,zone_source,reconciliation)
 SELECT $1::uuid,'activated',$2,$3,$4,$5 WHERE `+workshopActiveSQL("$1::uuid")+`
 ON CONFLICT (user_id) DO NOTHING`, userID, s.CheckedAt, s.Zone, s.ZoneSource, reconciliation)
	if err != nil {
		return false, fmt.Errorf("restore workshop takeover summary: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func summarizeLegacyCostDefaults(defaults []workshop.LegacyCostDefault) *WorkshopTakeoverCosts {
	if len(defaults) == 0 {
		return nil
	}
	var c WorkshopTakeoverCosts
	for _, d := range defaults {
		if d.CurrencyBasis != "" {
			c.Currency = d.Currency
			c.CurrencyAmounts++
		}
		switch d.PayerBasis {
		case "gear":
			c.GearPayers++
		case "stock":
			c.StockPayers++
		}
	}
	return &c
}

// loadWorkshopTakeoverState reads the stored outcome for the snapshot's
// revision. An outcome of an older revision is pending a new evaluation.
func loadWorkshopTakeoverState(ctx context.Context, q Querier, userID string, s *workshopSnapshot) (*WorkshopTakeoverState, error) {
	var found bool
	var outcome, reason, zone, zoneSource string
	var details, reconciliation []byte
	var revision *string
	var checkedAt, nextAttempt *time.Time
	var attempts int
	err := q.QueryRow(ctx, `SELECT c.user_id IS NOT NULL, coalesce(c.outcome,''), coalesce(c.reason,''),
        coalesce(c.details,'{}'), c.reconciliation, c.checked_revision::text, c.checked_at, c.next_attempt_at,
        coalesce(c.attempts,0), coalesce(c.zone,''), coalesce(c.zone_source,'')
 FROM (SELECT 1) one LEFT JOIN workshop_takeover_checks c ON c.user_id=$1`, userID).Scan(
		&found, &outcome, &reason, &details, &reconciliation, &revision, &checkedAt, &nextAttempt,
		&attempts, &zone, &zoneSource)
	if err != nil {
		return nil, fmt.Errorf("read workshop takeover state: %w", err)
	}
	if s.takeover != nil {
		state := &WorkshopTakeoverState{State: WorkshopTakeoverStateActivated}
		if found && outcome == WorkshopTakeoverActivated && reconciliation != nil {
			var r WorkshopTakeoverReconciliation
			if err := json.Unmarshal(reconciliation, &r); err != nil {
				return nil, fmt.Errorf("read workshop takeover reconciliation: %w", err)
			}
			state.CheckedAt, state.Zone, state.ZoneSource = checkedAt, zone, zoneSource
			// An account that began without equipment had nothing to take
			// over, whatever it records or imports afterwards.
			if !r.Before.Empty() || !r.After.Empty() || r.Conflicts > 0 {
				state.Reconciliation = &r
			}
		}
		return state, nil
	}
	current := found && (outcome == WorkshopTakeoverError || revision != nil && *revision == s.revision)
	switch {
	case current && outcome == WorkshopTakeoverError:
		return &WorkshopTakeoverState{State: WorkshopTakeoverStateRetrying, CheckedAt: checkedAt, NextAttemptAt: nextAttempt, Attempts: attempts}, nil
	case current && outcome == WorkshopTakeoverFailed:
		return &WorkshopTakeoverState{State: WorkshopTakeoverStateFailed, Reason: reason, CheckedAt: checkedAt, Attempts: attempts}, nil
	case current && (outcome == WorkshopTakeoverUnbalanced || outcome == WorkshopTakeoverBlocked):
		var d struct {
			Metric string                 `json:"metric"`
			Codes  []string               `json:"codes"`
			Items  []workshopTakeoverItem `json:"items"`
		}
		if err := json.Unmarshal(details, &d); err != nil {
			return nil, fmt.Errorf("read workshop takeover details: %w", err)
		}
		state := WorkshopTakeoverStateUnbalanced
		if outcome == WorkshopTakeoverBlocked {
			state = WorkshopTakeoverStateBlocked
		}
		items, err := workshopTakeoverItems(ctx, q, userID, d.Items)
		if err != nil {
			return nil, err
		}
		return &WorkshopTakeoverState{State: state, Reason: reason, Metric: d.Metric, Codes: d.Codes, Items: items, CheckedAt: checkedAt, Zone: zone, ZoneSource: zoneSource}, nil
	}
	return &WorkshopTakeoverState{State: WorkshopTakeoverStateChecking}, nil
}
