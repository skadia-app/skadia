package database

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

var ErrWorkshopMixedCurrencies = errors.New("multiple currencies have no common total")

// Prices of equipment, parts, and services carry the currency of the equipment;
// receipts and invoices name their own.
const legacyCostCurrencies = `
 SELECT coalesce(array_agg(DISTINCT currency),'{}') FROM (
  SELECT upper(btrim(coalesce(g.currency,''))) AS currency FROM gear g
  WHERE g.user_id=$1 AND g.id=$2 AND (g.purchase_price<>0
   OR EXISTS (SELECT FROM gear_components c WHERE c.gear_id=g.id AND c.purchase_price<>0)
   OR EXISTS (SELECT FROM gear_service_events s JOIN gear_components c ON c.id=s.component_id WHERE c.gear_id=g.id AND s.cost<>0))
  UNION ALL
  SELECT upper(btrim(coalesce(d.document_currency,''))) FROM gear_documents d
  WHERE d.user_id=$1 AND d.gear_id=$2 AND d.doc_type IN ('receipt','invoice') AND d.document_amount<>0
 ) x`

// WorkshopGearCostSummary states the cost per hour of moving time. The
// legacy response has one monetary field, so it cannot express mixed totals.
func (db *DB) WorkshopGearCostSummary(ctx context.Context, userID, gearID string) (*model.GearCostSummary, error) {
	tx, err := db.workshopTx(ctx, userID, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var summary model.GearCostSummary
	var activated bool
	err = tx.QueryRow(ctx, `SELECT g.id,g.user_id,g.name,coalesce(g.currency,''),`+workshopActiveSQL("g.user_id")+`
 FROM gear g WHERE g.user_id=$1 AND g.id=$2`, userID, gearID).
		Scan(&summary.GearID, &summary.UserID, &summary.Name, &summary.Currency, &activated)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !activated {
		err = tx.QueryRow(ctx, `SELECT c.total_cost,c.cost_per_km,c.total_cost/NULLIF(g.total_moving_time_s/3600.0,0)
 FROM gear_cost_summary c JOIN gear g ON g.id=c.gear_id WHERE c.user_id=$1 AND c.gear_id=$2`, userID, gearID).
			Scan(&summary.TotalCost, &summary.CostPerKm, &summary.CostPerHour)
		if err != nil {
			return nil, err
		}
		var currencies []string
		if err := tx.QueryRow(ctx, legacyCostCurrencies, userID, gearID).Scan(&currencies); err != nil {
			return nil, err
		}
		switch len(currencies) {
		case 0:
		case 1:
			summary.Currency = currencies[0]
		default:
			return nil, ErrWorkshopMixedCurrencies
		}
	} else {
		s, err := loadWorkshopEvidence(ctx, tx, userID)
		if err != nil {
			return nil, err
		}
		usage, err := s.usage(s.projection)
		if err != nil {
			return nil, err
		}
		target := workshopGear(summary.GearID)
		report, err := s.projection.Costs.Costs(workshop.CostQuery{Target: target, Openings: s.projection.Openings[target]}, usage.index)
		if err != nil {
			return nil, err
		}
		if err := applyWorkshopCostSummary(&summary, report); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &summary, nil
}

func applyWorkshopCostSummary(out *model.GearCostSummary, report workshop.CostReport) error {
	if len(report.Totals) == 0 {
		return nil
	}
	if len(report.Totals) != 1 {
		return ErrWorkshopMixedCurrencies
	}
	total := report.Totals[0]
	amount, err := strconv.ParseFloat(total.Amount, 64)
	if err != nil {
		return err
	}
	out.Currency, out.TotalCost = total.Currency, amount
	rate := func(value *string) (*float64, error) {
		if value == nil {
			return nil, nil
		}
		n, err := strconv.ParseFloat(*value, 64)
		return &n, err
	}
	if out.CostPerKm, err = rate(total.PerKm); err != nil {
		return err
	}
	out.CostPerHour, err = rate(total.PerMovingHour)
	return err
}
