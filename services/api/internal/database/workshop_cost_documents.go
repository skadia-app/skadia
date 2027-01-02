package database

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Check every document a change introduces in the same snapshot as the
// journal. Receipts belong to the account, even when assigned to several
// different subjects. A receipt the journal already refers to may have been
// deleted since; corrections and cancellations keep referring to it.
func validateWorkshopCostDocuments(ctx context.Context, q Querier, userID string, history, ops []workshop.Operation) error {
	ids, err := workshop.CostDocuments(ops)
	if err != nil {
		return invalidWorkshop(WorkshopInvalidData, err)
	}
	known, err := workshop.CostDocuments(history)
	if err != nil {
		return invalidWorkshop(WorkshopInvalidHistory, err)
	}
	ids = slices.DeleteFunc(ids, func(id string) bool {
		_, found := slices.BinarySearch(known, id)
		return found
	})
	if len(ids) == 0 {
		return nil
	}
	for _, id := range ids {
		parsed, err := uuid.Parse(id)
		if err != nil || parsed.String() != id {
			return ErrWorkshopTarget
		}
	}
	var count int
	if err := q.QueryRow(ctx, `SELECT count(*) FROM gear_documents WHERE user_id=$1 AND id=ANY($2::uuid[])`, userID, ids).Scan(&count); err != nil {
		return err
	}
	if count != len(ids) {
		return ErrWorkshopTarget
	}
	return nil
}

// loadReceiptDocuments reads which receipts among ids no longer exist and
// the display names of the others: their title, else the uploaded file name.
func loadReceiptDocuments(ctx context.Context, q Querier, userID string, ids []string) (deleted map[string]bool, titles map[string]string, err error) {
	return receiptDocuments(ctx, q, userID, ids, true)
}

func receiptDocuments(ctx context.Context, q Querier, userID string, ids []string, withTitles bool) (deleted map[string]bool, titles map[string]string, err error) {
	if len(ids) == 0 {
		return nil, nil, nil
	}
	// An imported history may refer to a receipt by something other than a
	// UUID; no document matches it.
	documents := make([]*uuid.UUID, len(ids))
	for i, id := range ids {
		if parsed, err := uuid.Parse(id); err == nil {
			documents[i] = &parsed
		}
	}
	titleSQL := `''`
	if withTitles {
		titleSQL = `coalesce(nullif(btrim(d.title),''),nullif(btrim(d.original_filename),''),'')`
	}
	rows, err := q.Query(ctx, `SELECT r.ref,d.id IS NULL,`+titleSQL+`
 FROM unnest($2::text[],$3::uuid[]) r(ref,document) LEFT JOIN gear_documents d ON d.user_id=$1 AND d.id=r.document`, userID, ids, documents)
	if err != nil {
		return nil, nil, fmt.Errorf("read receipts: %w", err)
	}
	defer rows.Close()
	deleted, titles = map[string]bool{}, map[string]string{}
	for rows.Next() {
		var id, title string
		var missing bool
		if err := rows.Scan(&id, &missing, &title); err != nil {
			return nil, nil, fmt.Errorf("read receipts: %w", err)
		}
		if missing {
			deleted[id] = true
		} else if title != "" {
			titles[id] = title
		}
	}
	return deleted, titles, rows.Err()
}

// loadOperationReceipts lists the receipts the cost entries among ops refer
// to and marks those that no longer exist.
func loadOperationReceipts(ctx context.Context, q Querier, userID string, ops []workshop.Operation) ([]WorkshopCostReceipt, error) {
	ids, err := workshop.CostDocuments(ops)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	deleted, titles, err := loadReceiptDocuments(ctx, q, userID, ids)
	if err != nil {
		return nil, err
	}
	out := make([]WorkshopCostReceipt, len(ids))
	for i, id := range ids {
		out[i] = WorkshopCostReceipt{ID: id, Deleted: deleted[id], Title: titles[id]}
	}
	return out, nil
}

// previewReceiptTitles names the receipts a preview's operations and cost
// impact refer to. Like activity titles, they are read after the digest.
func previewReceiptTitles(ctx context.Context, q Querier, userID string, preview WorkshopPreview) (map[string]string, error) {
	ids, err := workshop.CostDocuments(preview.Operations)
	if err != nil {
		return nil, err
	}
	for _, impact := range preview.CostImpact {
		for _, posting := range []*workshop.CostPosting{impact.Before, impact.After} {
			if posting == nil {
				continue
			}
			ids = append(ids, posting.ReceiptIDs...)
			if posting.ChargeReceiptID != "" {
				ids = append(ids, posting.ChargeReceiptID)
			}
		}
	}
	slices.Sort(ids)
	ids = slices.DeleteFunc(slices.Compact(ids), func(id string) bool {
		_, err := uuid.Parse(id)
		return err != nil
	})
	_, titles, err := loadReceiptDocuments(ctx, q, userID, ids)
	if len(titles) == 0 {
		return nil, err
	}
	return titles, err
}
