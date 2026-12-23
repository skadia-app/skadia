package dataimport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

type archivedOperation struct {
	ID          string          `json:"id"`
	RequestID   string          `json:"request_id"`
	Sequence    int64           `json:"sequence"`
	EffectiveAt time.Time       `json:"effective_at"`
	ExtraNS     int             `json:"extra_ns"`
	Kind        string          `json:"kind"`
	Version     int             `json:"version"`
	Source      string          `json:"source"`
	TargetKind  string          `json:"target_kind"`
	TargetID    string          `json:"target_id"`
	Payload     json.RawMessage `json:"payload"`
	Supersedes  string          `json:"supersedes"`
	BeforeID    string          `json:"before_id"`
}

// operation returns the archived operation with the references of the
// source account, before the restore maps them.
func (r archivedOperation) operation() workshop.Operation {
	return workshop.Operation{
		ID: r.ID, RequestID: r.RequestID, Sequence: r.Sequence, At: r.EffectiveAt.UTC().Add(time.Duration(r.ExtraNS)),
		Kind: r.Kind, Version: r.Version, Source: r.Source, Target: workshop.Target{Kind: r.TargetKind, ID: r.TargetID},
		Data: r.Payload, Supersedes: r.Supersedes, BeforeID: r.BeforeID,
	}
}

// missingDocumentID names a receipt that a restored journal refers to but the
// archive does not contain. The ID is stable per account and source ID, so a
// repeated restore yields the same journal, and never names a real document.
func missingDocumentID(userID, sourceID string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("missing-document:"+userID+":"+sourceID)).String()
}

// archivedEquipment identifies a row of an archived equipment table; name,
// type and review status exist only for gear and parts.
type archivedEquipment struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Review string `json:"review_status"`
	// GarminID is set for gear only.
	GarminID *string `json:"garmin_gear_id"`
}

// workshopArchive holds the archive tables that several steps of a restore
// compare, each decoded once.
type workshopArchive struct {
	source      Source
	manifest    *Manifest
	files       []string
	gear, parts []archivedEquipment
	// operations is the journal. operationsErr says why it cannot be used.
	operations    []archivedOperation
	operationsErr error
}

func openWorkshopArchive(source Source, manifest *Manifest) (*workshopArchive, error) {
	files, err := source.ListFiles()
	if err != nil {
		return nil, err
	}
	a := &workshopArchive{source: source, manifest: manifest, files: files}
	if a.gear, err = readTable[archivedEquipment](a, "gear"); err != nil {
		return nil, err
	}
	if a.parts, err = readTable[archivedEquipment](a, "gear_components"); err != nil {
		return nil, err
	}
	a.operations, a.operationsErr = readCompleteTable[archivedOperation](a, "workshop_operations")
	return a, nil
}

func (a *workshopArchive) has(table string) bool {
	return slices.Contains(a.files, "data/"+table+".json")
}

func (a *workshopArchive) equipment(table string) ([]archivedEquipment, error) {
	switch table {
	case "gear":
		return a.gear, nil
	case "gear_components":
		return a.parts, nil
	}
	return readTable[archivedEquipment](a, table)
}

// readTable decodes a table of the archive, nil when it has none. Ordinary
// exports can mark a table incomplete; its rows are read all the same.
func readTable[T any](a *workshopArchive, table string) ([]T, error) {
	if !a.has(table) {
		return nil, nil
	}
	r, err := a.source.OpenData("data/" + table + ".json")
	if err != nil {
		return nil, err
	}
	defer r.Close()
	dec := json.NewDecoder(io.LimitReader(r, maxDataBytes+1))
	var rows []T
	if err := dec.Decode(&rows); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			// A cut-off file, not a lost database connection.
			err = errors.New("truncated data")
		}
		return nil, fmt.Errorf("%s: %w", table, err)
	}
	if dec.InputOffset() > maxDataBytes || dec.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("invalid %s archive", table)
	}
	return rows, nil
}

// readCompleteTable decodes a table that is worthless with rows missing.
func readCompleteTable[T any](a *workshopArchive, table string) ([]T, error) {
	if slices.Contains(a.manifest.IncompleteTables, table) || slices.ContainsFunc(a.manifest.ExportErrors, func(e ManifestExportError) bool { return e.Table == table }) {
		return nil, fmt.Errorf("incomplete %s", table)
	}
	count, known := a.manifest.EntityCounts[table]
	if !a.has(table) && count != 0 {
		return nil, fmt.Errorf("missing %s", table)
	}
	rows, err := readTable[T](a, table)
	if err == nil && a.has(table) && known && count != len(rows) {
		err = fmt.Errorf("invalid %s archive", table)
	}
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// restoreWorkshopJournal restores the archive's journal, if it has one, into
// an account without a history. Then the equipment and the restored evidence
// follow the history of the account, whether it came from the archive or was
// kept.
func (e *Engine) restoreWorkshopJournal(ctx context.Context, input ImportInput, archive *workshopArchive, ids *IDMap, result *ImportResult) error {
	if result.workshop != nil && result.workshop.keep {
		return e.followKeptHistory(ctx, input.TargetUserID, archive, result)
	}
	requests, err := readCompleteTable[database.WorkshopReceipt](archive, "workshop_requests")
	if err != nil {
		return err
	}
	if archive.operationsErr != nil {
		return archive.operationsErr
	}
	if len(archive.operations) == 0 && len(requests) == 0 {
		return nil
	}
	if result.EntitiesFailed > 0 {
		return fmt.Errorf("cannot restore workshop after incomplete import")
	}
	return e.withWorkshopRestoreTx(ctx, input.TargetUserID, func(tx pgx.Tx) error {
		history, err := remapArchivedJournal(ctx, tx, input.TargetUserID, archive.operations, ids)
		if err != nil {
			return err
		}
		aligned, err := database.RestoreWorkshopJournal(ctx, tx, input.TargetUserID, requests, history)
		if err != nil {
			return err
		}
		summary, err := restoreTakeoverSummary(ctx, tx, archive, input.TargetUserID, result)
		if err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		result.EntitiesImported += len(history) + len(requests) + summary
		result.warnAligned(aligned)
		return nil
	})
}

// followKeptHistory makes the restored activities and documents follow the
// history the account kept.
func (e *Engine) followKeptHistory(ctx context.Context, userID string, archive *workshopArchive, result *ImportResult) error {
	journal, err := archive.rowCounts([]string{"workshop_requests", "workshop_operations", "workshop_takeover_checks"})
	if err != nil {
		return err
	}
	for _, n := range journal {
		result.EntitiesSkipped += n
	}
	err = e.withWorkshopRestoreTx(ctx, userID, func(tx pgx.Tx) error {
		aligned, err := database.AlignWorkshopTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		result.warnAligned(aligned)
		return nil
	})
	if errors.Is(err, database.ErrWorkshopInvalid) {
		// The account's own history does not fit its equipment. That is
		// older than this restore, which has nothing left to add.
		result.Warnings = append(result.Warnings, fmt.Sprintf("equipment does not follow the workshop history: %v", err))
		return nil
	}
	return err
}

func (e *Engine) withWorkshopRestoreTx(ctx context.Context, userID string, fn func(pgx.Tx) error) error {
	tx, err := e.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := setImportUserRLS(ctx, tx, userID); err != nil {
		return err
	}
	if err := database.LockWorkshopRestoreTx(ctx, tx, userID); err != nil {
		return err
	}
	return fn(tx)
}

// warnAligned reports what the restore changed to follow the history.
func (result *ImportResult) warnAligned(aligned database.WorkshopAlignment) {
	if aligned.Realigned > 0 {
		result.Warnings = append(result.Warnings, fmt.Sprintf("%d equipment record(s) had another place or state than the workshop history and now follow it", aligned.Realigned))
	}
	if aligned.Released > 0 {
		result.Warnings = append(result.Warnings, fmt.Sprintf("%d activity assignment(s) not restored: their equipment was merged or converted to a part since", aligned.Released))
	}
}

// remapArchivedJournal returns the archived operations with the references
// of the account userID.
func remapArchivedJournal(ctx context.Context, tx pgx.Tx, userID string, entries []archivedOperation, ids *IDMap) ([]workshop.Operation, error) {
	owners := map[string]map[string]bool{"account": {userID: true}}
	resolve := func(kind, id string) (string, error) {
		if kind == "activity" {
			if mapped, ok := ids.GetIfExists(id); ok {
				return mapped, nil
			}
			// Deleted source activities remain missing evidence. Never link an
			// unresolved reference to an unrelated local activity by raw ID.
			return uuid.NewSHA1(uuid.NameSpaceOID, []byte("missing-activity:"+userID+":"+id)).String(), nil
		}
		if _, ok := owners[kind]; !ok {
			table := kind
			if kind == workshop.PartTarget {
				table = "gear_components"
			}
			index, err := loadWorkshopOrigins(ctx, tx, table, userID)
			if err != nil {
				return "", err
			}
			if index == nil {
				return "", fmt.Errorf("invalid workshop reference kind %q", kind)
			}
			owners[kind] = index.existing
		}
		mapped, ok := ids.GetIfExists(id)
		if ok && owners[kind][mapped] {
			return mapped, nil
		}
		if kind == "gear_documents" {
			// A receipt deleted in the source account, or left out of the
			// archive, stays a missing receipt; the booking keeps its amount.
			return missingDocumentID(userID, id), nil
		}
		return "", fmt.Errorf("unresolved workshop reference to %s", kind)
	}
	history := make([]workshop.Operation, 0, len(entries))
	for _, r := range entries {
		if r.ExtraNS < 0 || r.ExtraNS >= 1000 || r.EffectiveAt.Nanosecond()%1000 != 0 {
			return nil, fmt.Errorf("invalid workshop precision")
		}
		op, err := workshop.RemapOperation(r.operation(), resolve)
		if err != nil {
			return nil, err
		}
		history = append(history, op)
	}
	return history, restoreTakeoverPartNumbers(ctx, tx, userID, history)
}

// restoreTakeoverSummary restores what the switch to the restored history
// compared. The history is complete without it, so a summary the archive
// holds damaged only leaves a warning.
func restoreTakeoverSummary(ctx context.Context, tx pgx.Tx, archive *workshopArchive, userID string, result *ImportResult) (int, error) {
	summaries, err := readCompleteTable[database.WorkshopTakeoverSummary](archive, "workshop_takeover_checks")
	if err == nil && len(summaries) > 1 {
		err = errors.New("more than one summary")
	}
	if err != nil {
		result.Warnings = append(result.Warnings, fmt.Sprintf("workshop takeover summary not restored: %v", err))
		return 0, nil
	}
	if len(summaries) == 0 {
		return 0, nil
	}
	restored, err := database.RestoreWorkshopTakeoverSummary(ctx, tx, userID, summaries[0])
	if err != nil || !restored {
		return 0, err
	}
	return 1, nil
}

// A converted row is deliberately hidden from inventory and retained only
// for import provenance. Check both directions before writing files or
// reserving any destination IDs, including archives missing the journal.
func validateConversionOrigins(archive *workshopArchive) error {
	exists := map[workshop.Target]bool{}
	converted := map[workshop.Target]bool{}
	for kind, rows := range map[string][]archivedEquipment{workshop.GearTarget: archive.gear, workshop.PartTarget: archive.parts} {
		for _, row := range rows {
			t := workshop.Target{Kind: kind, ID: row.ID}
			exists[t] = true
			if row.Review == workshop.ReviewConverted {
				converted[t] = true
			}
		}
	}
	// Only enforce a complete journal for conversions, which cannot be
	// reconstructed from their names.
	if len(converted) == 0 && !archive.has("workshop_operations") {
		return nil
	}
	if archive.operationsErr != nil {
		return archive.operationsErr
	}
	for _, r := range archive.operations {
		if r.Kind != "conversion" && r.Kind != "merge" {
			continue
		}
		op := r.operation()
		e, err := workshop.DecodeEffects(op)
		if err != nil {
			return err
		}
		if e.Conversion != nil && e.Conversion.Action == "keep" {
			continue
		}
		if e.Merge != nil && !exists[workshop.Target{Kind: op.Target.Kind, ID: e.Merge.PrimaryID}] {
			return fmt.Errorf("missing merge destination")
		}
		if !converted[op.Target] {
			return fmt.Errorf("unmatched conversion operation")
		}
		delete(converted, op.Target)
	}
	if len(converted) != 0 {
		return fmt.Errorf("missing conversion history")
	}
	return nil
}

// restoreTakeoverPartNumbers gives the parts in the evidence of a restored
// takeover the numbers they hold in this account. A restore into an account
// that numbered parts before assigns local numbers; the evidence would
// otherwise show the numbers of the source account.
func restoreTakeoverPartNumbers(ctx context.Context, tx pgx.Tx, userID string, history []workshop.Operation) error {
	var numbers map[string]int64
	for i, op := range history {
		if op.Kind != "takeover" {
			continue
		}
		if numbers == nil {
			rows, err := tx.Query(ctx, `SELECT id::text, part_number FROM gear_components WHERE user_id=$1`, userID)
			if err != nil {
				return fmt.Errorf("read restored part numbers: %w", err)
			}
			numbers = map[string]int64{}
			for rows.Next() {
				var id string
				var n int64
				if err := rows.Scan(&id, &n); err != nil {
					rows.Close()
					return err
				}
				numbers[id] = n
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(op.Data, &payload); err != nil {
			return fmt.Errorf("invalid workshop takeover: %w", err)
		}
		var legacy map[string]json.RawMessage
		if raw, ok := payload["legacy"]; !ok || json.Unmarshal(raw, &legacy) != nil {
			continue
		}
		var evidence map[string]json.RawMessage
		if raw, ok := legacy["evidence"]; !ok || json.Unmarshal(raw, &evidence) != nil {
			continue
		}
		var items []map[string]json.RawMessage
		if raw, ok := evidence["items"]; !ok || json.Unmarshal(raw, &items) != nil {
			continue
		}
		changed := false
		for _, item := range items {
			var target workshop.Target
			if json.Unmarshal(item["target"], &target) != nil || target.Kind != workshop.PartTarget {
				continue
			}
			number, err := json.Marshal(numbers[target.ID])
			if err != nil {
				return err
			}
			if _, known := numbers[target.ID]; !known {
				if _, had := item["number"]; had {
					delete(item, "number")
					changed = true
				}
				continue
			}
			if string(item["number"]) != string(number) {
				item["number"] = number
				changed = true
			}
		}
		if !changed {
			continue
		}
		var err error
		if evidence["items"], err = json.Marshal(items); err != nil {
			return err
		}
		if legacy["evidence"], err = json.Marshal(evidence); err != nil {
			return err
		}
		if payload["legacy"], err = json.Marshal(legacy); err != nil {
			return err
		}
		if history[i].Data, err = json.Marshal(payload); err != nil {
			return err
		}
	}
	return nil
}
