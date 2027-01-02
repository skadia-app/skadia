package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/timezone"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Receipts that external programs hand over. The origin of a receipt is the seller
// and the number on it. Unlike recordings and routes, a receipt only gets a row
// once it is recorded, together with its document, bookings and equipment.

// ReceiptState is what became of a receipt that was handed over.
type ReceiptState string

const (
	ReceiptRecorded ReceiptState = "recorded"
	// ReceiptKnown means that an earlier call recorded it.
	ReceiptKnown ReceiptState = "already_recorded"
	// ReceiptDeleted means that the user deleted the document of a recorded one.
	ReceiptDeleted ReceiptState = "deleted"
	// ReceiptConflict means that seller and number belong to another recorded
	// receipt than the file.
	ReceiptConflict ReceiptState = "conflict"
	// ReceiptStored means that the user has a document of the same file.
	ReceiptStored ReceiptState = "document_exists"
	// ReceiptSimilar means that the day, the amount and the currency are those of
	// another document or booked receipt.
	ReceiptSimilar ReceiptState = "similar"
)

// Receipt is what identifies a receipt and its document.
type Receipt struct {
	Source ImportSource // the seller
	Number string
	// Document has the file, the day, the amount and the currency.
	Document model.GearDocument
	// EvenIfSimilar records a receipt that only resembles another one.
	EvenIfSimilar bool
}

// ReceiptOutcome is the state of a receipt with what belongs to it.
type ReceiptOutcome struct {
	State      ReceiptState
	DocumentID string
	// Entries are those of the recorded receipt, where they are now.
	Entries [][]ReceiptEntry
	// OtherFile means that the recorded receipt came with another file.
	OtherFile bool
	// Charged says whether bookings refer to an existing document.
	Charged bool
}

// ErrReceiptFileGone means that the stored file was removed before its document
// was created. The whole change begins again.
var ErrReceiptFileGone = errors.New("the stored file of the receipt is gone")

// NewReceiptNumber returns a number as it is stored, or ErrImportEntryName.
func NewReceiptNumber(number string) (string, error) {
	if number = importName(number, 200); number == "" {
		return "", ErrImportEntryName
	}
	return number, nil
}

type receiptOrigin struct {
	documentID, hash string
	exists           bool
	entries          [][]ReceiptEntry
}

func receiptOrigins(ctx context.Context, q Querier, userID string, r Receipt) ([]receiptOrigin, error) {
	rows, err := q.Query(ctx, `SELECT o.target_id::text, o.file_hash, o.entries, EXISTS (SELECT FROM gear_documents d WHERE d.id = o.target_id AND d.user_id = o.user_id)
		FROM agent_import_origins o WHERE o.user_id = $1 AND o.kind = 'receipt' AND (o.source = $2 AND o.external_id = $3 OR o.file_hash = $4)`,
		userID, r.Source, r.Number, r.Document.FileHash)
	if err != nil {
		return nil, fmt.Errorf("read recorded receipts: %w", err)
	}
	origins, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (o receiptOrigin, err error) {
		var entries []byte
		if err := row.Scan(&o.documentID, &o.hash, &entries, &o.exists); err != nil {
			return o, err
		}
		return o, json.Unmarshal(entries, &o.entries)
	})
	if err != nil {
		return nil, fmt.Errorf("read recorded receipts: %w", err)
	}
	return origins, nil
}

// storedReceipt returns the oldest document with this file, or nothing.
func storedReceipt(ctx context.Context, q Querier, userID string, hash *string) (id string, err error) {
	err = q.QueryRow(ctx, `SELECT COALESCE((SELECT id::text FROM gear_documents WHERE user_id = $1 AND file_hash = $2 ORDER BY created_at, id LIMIT 1), '')`, userID, hash).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("find document of receipt: %w", err)
	}
	return id, nil
}

// ReceiptNeedsFile reports whether the receipt would get a document now. The
// answer only saves storing a file in vain: BeginReceiptTx decides.
func (db *DB) ReceiptNeedsFile(ctx context.Context, userID string, r Receipt) (bool, error) {
	origins, err := receiptOrigins(ctx, db.Pool, userID, r)
	if err != nil || len(origins) > 0 {
		return false, err
	}
	stored, err := storedReceipt(ctx, db.Pool, userID, r.Document.FileHash)
	return stored == "" && err == nil, err
}

// BeginReceiptTx decides what becomes of a receipt and creates its document if it
// is new, which the state ReceiptRecorded says. The transaction holds the origins
// and the workshop of the account from then on. EndReceiptTx has to follow after
// the bookings.
func BeginReceiptTx(ctx context.Context, tx pgx.Tx, userID string, r Receipt) (ReceiptOutcome, error) {
	if err := lockImportOriginsTx(ctx, tx, userID); err != nil {
		return ReceiptOutcome{}, err
	}
	// Documents are deleted under this lock, so it comes before looking for them.
	if err := lockWorkshop(ctx, tx, userID); err != nil {
		return ReceiptOutcome{}, err
	}
	origins, err := receiptOrigins(ctx, tx, userID, r)
	if err != nil {
		return ReceiptOutcome{}, err
	}
	switch {
	case len(origins) > 1:
		return ReceiptOutcome{State: ReceiptConflict}, nil
	case len(origins) == 1 && !origins[0].exists:
		return ReceiptOutcome{State: ReceiptDeleted, OtherFile: origins[0].hash != *r.Document.FileHash}, nil
	}
	s, err := loadWorkshopEvidence(ctx, tx, userID)
	if err != nil {
		return ReceiptOutcome{}, err
	}
	if len(origins) == 1 {
		return origins[0].outcome(s.projection, *r.Document.FileHash), nil
	}
	if found, err := findReceipt(ctx, tx, s, userID, r); err != nil || found.State != "" {
		return found, err
	}
	// The file must not be removed before the document refers to it.
	var file string
	err = tx.QueryRow(ctx, `SELECT id::text FROM user_files WHERE id = $1 AND user_id = $2 FOR KEY SHARE`, r.Document.FileID, userID).Scan(&file)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReceiptOutcome{}, ErrReceiptFileGone
	}
	if err != nil {
		return ReceiptOutcome{}, fmt.Errorf("hold file of receipt: %w", err)
	}
	doc, err := insertGearDocument(ctx, tx, &r.Document)
	if err != nil {
		return ReceiptOutcome{}, fmt.Errorf("store document of receipt: %w", err)
	}
	return ReceiptOutcome{State: ReceiptRecorded, DocumentID: doc.ID}, nil
}

func (o receiptOrigin) outcome(p workshop.Projection, hash string) ReceiptOutcome {
	for _, pieces := range o.entries {
		for i, e := range pieces {
			if e.Kind != workshop.PartTarget && e.Kind != workshop.GearTarget {
				continue
			}
			now := p.Holder(workshop.Target{Kind: e.Kind, ID: e.ID})
			pieces[i] = ReceiptEntry{Kind: now.Kind, ID: now.ID}
		}
	}
	return ReceiptOutcome{State: ReceiptKnown, DocumentID: o.documentID, Entries: o.entries, OtherFile: o.hash != hash}
}

// findReceipt looks for the receipt among documents and bookings that no program
// recorded, or whose origin is lost.
func findReceipt(ctx context.Context, tx pgx.Tx, s *workshopSnapshot, userID string, r Receipt) (ReceiptOutcome, error) {
	id, err := storedReceipt(ctx, tx, userID, r.Document.FileHash)
	if err != nil || id != "" {
		return ReceiptOutcome{State: stateIf(id, ReceiptStored), DocumentID: id, Charged: s.projection.Costs.Charged(id)}, err
	}
	if r.EvenIfSimilar {
		return ReceiptOutcome{}, nil
	}
	day, amount, currency := *r.Document.DocumentDate, *r.Document.DocumentAmount, *r.Document.DocumentCurrency
	if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT id::text FROM gear_documents WHERE user_id = $1 AND document_date = $2::text::date
			AND document_amount = $3::numeric AND upper(btrim(document_currency)) = $4 ORDER BY created_at, id LIMIT 1), '')`, userID, day, amount, currency).Scan(&id); err != nil {
		return ReceiptOutcome{}, fmt.Errorf("find similar document: %w", err)
	}
	if id == "" {
		zone, err := workshop.LoadZone(s.zone)
		if err != nil {
			return ReceiptOutcome{}, err
		}
		from, until, err := timezone.CivilRange(day, day, zone)
		if err != nil {
			return ReceiptOutcome{}, ErrReceiptDay
		}
		id, _ = s.projection.Costs.SimilarReceipt(fmt.Sprintf("%.2f", amount), currency, func(at time.Time) bool { return !at.Before(from) && at.Before(until) })
	}
	return ReceiptOutcome{State: stateIf(id, ReceiptSimilar), DocumentID: id, Charged: s.projection.Costs.Charged(id)}, nil
}

func stateIf(id string, state ReceiptState) ReceiptState {
	if id == "" {
		return ""
	}
	return state
}

// EndReceiptTx remembers a receipt whose bookings are recorded, and which entry
// each piece became. The caller checks the access last, like for every import.
func EndReceiptTx(ctx context.Context, tx pgx.Tx, userID, accessID string, r Receipt, fileID, documentID string, entries [][]ReceiptEntry) error {
	raw, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO agent_import_origins (user_id, kind, source, external_id, access_id, file_hash, target_id, target_own, end_reason, entries)
		VALUES ($1, 'receipt', $2, $3, $4, $5, $6, true, 'done', $7)`, userID, r.Source, r.Number, accessID, r.Document.FileHash, documentID, raw); err != nil {
		return fmt.Errorf("store origin of receipt: %w", err)
	}
	return DoneWithReceiptFileTx(ctx, tx, userID, accessID, fileID)
}

// DoneWithReceiptFileTx lets the handed over file go soon. It may be gone already.
func DoneWithReceiptFileTx(ctx context.Context, tx pgx.Tx, userID, accessID, fileID string) error {
	if _, err := UseAgentFileTx(ctx, tx, userID, accessID, fileID); err != nil && !errors.Is(err, ErrAgentFileUnknown) {
		return err
	}
	return nil
}

// InsertEvaluatedDocument is InsertGearDocument for a document that the document
// service is going to evaluate. The evaluation would propose the parts and costs
// of a receipt that a program recorded already, so such a file is stored without
// one. The result tells whether to start it.
func (db *DB) InsertEvaluatedDocument(ctx context.Context, doc *model.GearDocument) (stored *model.GearDocument, evaluate bool, err error) {
	err = db.withImportOrigins(ctx, doc.UserID, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM agent_import_origins WHERE user_id = $1 AND kind = 'receipt' AND file_hash = $2)`, doc.UserID, doc.FileHash).Scan(&evaluate); err != nil {
			return fmt.Errorf("look for recorded receipt: %w", err)
		}
		doc := *doc
		if !evaluate {
			doc.ProcessingStatus = "idle"
		}
		var err error
		stored, err = insertGearDocument(ctx, tx, &doc)
		return err
	})
	return stored, evaluate && err == nil, err
}
