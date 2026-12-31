package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/currencies"
)

type getGearDocumentsArgs struct {
	GearID string `json:"gear_id"`
}

func executeGetGearDocuments(ctx context.Context, deps *Deps, userID string, args json.RawMessage) (any, error) {
	var req getGearDocumentsArgs
	if err := json.Unmarshal(args, &req); err != nil {
		return nil, fmt.Errorf("parse get_gear_documents args: %w", err)
	}
	_, gearID, ok := parseStrictUUID(req.GearID)
	if !ok {
		return nil, agent.ToolInputError("gear_id must be a UUID")
	}
	pool, err := requireReadPool(deps, "get_gear_documents")
	if err != nil {
		return nil, err
	}
	withText := agent.AccessRightsFrom(ctx).CanRead(agent.ScopeDocumentsText)
	docs, totals, err := listGearDocumentsForTool(ctx, pool, userID, gearID, withText)
	if err != nil {
		return nil, err
	}

	text := "unavailable"
	if withText {
		text = "available"
	}
	result := map[string]any{
		"documents":  docs,
		"count":      len(docs),
		"included":   totals.included,
		"missing":    totals.missing,
		"unknown":    totals.unknown,
		"currencies": len(totals.cents),
		"partial":    totals.missing+totals.unknown > 0,
		"basis":      "stored",
		"text":       text,
	}
	switch {
	case len(docs) == 0:
		result["note"] = "no documents"
	case len(totals.cents) == 0:
		result["note"] = "no total possible"
	}
	sums := map[string]string{}
	for currency, cents := range totals.cents {
		sums[currency] = big.NewRat(cents, 100).FloatString(2)
	}
	if len(sums) > 1 {
		result["total_cost_by_currency"] = sums
	} else {
		for currency, sum := range sums {
			result["total_cost"], result["total_cost_currency"] = sum, currency
		}
	}
	return result, nil
}

// gearDocumentTotals adds the stored amounts per currency, in cents. Only the
// two stored columns count: a missing amount is not zero, and an amount
// without a known currency is added to nothing.
type gearDocumentTotals struct {
	cents                      map[string]int64
	included, missing, unknown int
}

// add counts one document and returns its currency code for the answer, nil
// when the stored one is not a known code.
func (t *gearDocumentTotals) add(cents *int64, currency *string) any {
	code := ""
	if currency != nil {
		if c := strings.ToUpper(strings.TrimSpace(*currency)); currencies.Known(c) {
			code = c
		}
	}
	switch {
	case cents == nil:
		t.missing++
	case code == "":
		t.unknown++
	default:
		t.included++
		t.cents[code] += *cents
	}
	if code == "" {
		return nil
	}
	return code
}

// listGearDocumentsForTool reads the documents linked to one gear item of the
// account. The extract leaves the database only with the text release.
func listGearDocumentsForTool(ctx context.Context, pool *pgxpool.Pool, userID, gearID string, withText bool) ([]map[string]any, gearDocumentTotals, error) {
	docs := []map[string]any{}
	totals := gearDocumentTotals{cents: map[string]int64{}}
	if err := withReadonlyPoolUserTx(ctx, pool, userID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT d.doc_type, d.original_filename, d.document_date::text, (d.document_amount * 100)::bigint,
			       d.document_currency, CASE WHEN $3::boolean THEN d.extracted_data::text END,
			       d.processing_status, d.created_at::date::text
			  FROM gear_documents d
			 WHERE d.gear_id = $1
			   AND d.user_id = $2
			   AND EXISTS (SELECT 1 FROM gear g WHERE g.id = d.gear_id AND g.user_id = $2)
			 ORDER BY d.created_at, d.id`, gearID, userID, withText)
		if err != nil {
			return fmt.Errorf("get gear documents: %w", err)
		}
		defer rows.Close()

		for rows.Next() {
			doc, err := scanGearDocument(rows, withText, &totals)
			if err != nil {
				return err
			}
			docs = append(docs, doc)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("get gear documents: %w", err)
		}
		return nil
	}); err != nil {
		return nil, gearDocumentTotals{}, err
	}
	return docs, totals, nil
}

// scanGearDocument renders one row and counts its stored amount.
func scanGearDocument(rows pgx.Rows, withText bool, totals *gearDocumentTotals) (map[string]any, error) {
	var (
		docType, originalFilename            string
		documentDate, documentCurrency       *string
		extracted, processingStatus, created *string
		cents                                *int64
	)
	if err := rows.Scan(&docType, &originalFilename, &documentDate, &cents, &documentCurrency, &extracted, &processingStatus, &created); err != nil {
		return nil, fmt.Errorf("scan gear document: %w", err)
	}
	var amount any
	if cents != nil {
		amount = float64(*cents) / 100
	}
	doc := map[string]any{
		"doc_type":          docType,
		"original_filename": originalFilename,
		"document_date":     nullableString(documentDate),
		"document_amount":   amount,
		"document_currency": totals.add(cents, documentCurrency),
		"processing_status": nullableString(processingStatus),
		"date":              nullableString(created),
		"extracted_data":    nil,
		"extract_status":    "unavailable",
	}
	if !withText {
		return doc, nil
	}
	data, err := gearDocumentExtract(extracted)
	if err != nil {
		return nil, err
	}
	doc["extract_status"] = "missing"
	if data != nil {
		doc["extracted_data"], doc["extract_status"] = data, "present"
	}
	return doc, nil
}

// gearDocumentExtract returns a stored extract that is a non-empty object, with
// its numbers as written, and nil for everything else.
func gearDocumentExtract(raw *string) (map[string]any, error) {
	if raw == nil {
		return nil, nil
	}
	var value any
	dec := json.NewDecoder(bytes.NewReader([]byte(*raw)))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		return nil, fmt.Errorf("parse gear document extracted_data: %w", err)
	}
	data, _ := value.(map[string]any)
	if len(data) == 0 {
		return nil, nil
	}
	return data, nil
}
