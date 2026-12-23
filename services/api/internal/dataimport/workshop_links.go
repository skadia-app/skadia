package dataimport

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// workshopLinkColumns are the columns through which records outside the
// workshop history refer to equipment, with the table each one refers to.
// These records restore whenever the account holds their equipment, also
// when the archive's equipment and history stay out.
var workshopLinkColumns = map[string]map[string]string{
	"activity_gear_assignments":   {"gear_id": "gear"},
	"activity_gear_removals":      {"gear_id": "gear"},
	"workshop_assignment_reviews": {"gear_id": "gear"},
	"bike_setups":                 {"gear_id": "gear"},
	"gear_distinct_pairs":         {"gear_a": "gear", "gear_b": "gear"},
	"gear_documents":              optionalRefColumns["gear_documents"],
}

// omitsTable reports whether the restore leaves out a whole archive table.
func (p *workshopRestore) omitsTable(table string) bool {
	return p.reason != "" && slices.Contains(workshopOwnTables, table)
}

// know records that the account holds the archive record old as id.
func (p *workshopRestore) know(table, old string) {
	if p.known[table] == nil {
		p.known[table] = map[string]bool{}
	}
	p.known[table][normalizeIDKey(old)] = true
}

// omitsRow reports whether the restore leaves out an archive row the account
// does not hold yet. An account that keeps its equipment takes no equipment
// from the archive, apart from suggestions still waiting for review, and no
// record of equipment it does not hold.
func (p *workshopRestore) omitsRow(table string, row map[string]any) bool {
	if !p.keep {
		return false
	}
	if slices.Contains(workshopLegacyTables, table) {
		review, _ := stringVal(row["review_status"])
		return p.reason != "" || review != workshop.ReviewPending
	}
	columns, linked := workshopLinkColumns[table]
	if !linked {
		return false
	}
	links, held := 0, 0
	for column, target := range columns {
		if old, _ := stringVal(row[column]); old != "" {
			links++
			if p.known[target][normalizeIDKey(old)] {
				held++
			}
		}
	}
	if table == "gear_documents" {
		// A document belongs to the account and to any of its subjects.
		return links > 0 && held == 0
	}
	return held < links
}

// leaveOut counts a row that stays out.
func (p *workshopRestore) leaveOut(table string, result *ImportResult) {
	p.skipped[table]++
	result.EntitiesSkipped++
}

// relinkDocumentFile gives a document the account kept without its file the
// file from the archive.
func relinkDocumentFile(ctx context.Context, tx pgx.Tx, ids *IDMap, userID, documentID string, row map[string]any) error {
	old, _ := stringVal(row["file_id"])
	fileID, ok := ids.GetIfExists(old)
	if !ok {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE gear_documents SET file_id=$3 WHERE user_id=$1 AND id=$2 AND file_id IS NULL`, userID, documentID, fileID); err != nil {
		return fmt.Errorf("restore document file: %w", err)
	}
	return nil
}

// dropUnusedDocumentFiles deletes the imported files of archived documents
// that no restored record uses: the document stayed out, failed, or the
// account still has it with its file. Nothing would show such a file, but it
// would count towards the storage quota.
func (e *Engine) dropUnusedDocumentFiles(ctx context.Context, archive *workshopArchive, ids *IDMap, userID string, result *ImportResult) error {
	if e.ShadowFS == nil || len(result.importedFileIDs) == 0 {
		return nil
	}
	documents, err := readTable[struct {
		FileID string `json:"file_id"`
	}](archive, "gear_documents")
	if err != nil {
		return err
	}
	var candidates []string
	for _, document := range documents {
		if id, ok := ids.GetIfExists(document.FileID); ok && slices.Contains(result.importedFileIDs, id) {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	var query strings.Builder
	query.WriteString(`SELECT f.id::text, f.size_bytes FROM user_files f WHERE f.user_id=$1 AND f.id=ANY($2::uuid[])`)
	for table, columns := range fileRefColumns {
		for _, column := range columns {
			fmt.Fprintf(&query, ` AND NOT EXISTS (SELECT FROM %s r WHERE r.%s=f.id)`, pgx.Identifier{table}.Sanitize(), pgx.Identifier{column}.Sanitize())
		}
	}
	tx, err := e.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := setImportUserRLS(ctx, tx, userID); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, query.String(), userID, candidates)
	if err != nil {
		return fmt.Errorf("find unused document files: %w", err)
	}
	type file struct {
		ID   string
		Size int64
	}
	unused, err := pgx.CollectRows(rows, pgx.RowToStructByPos[file])
	if err != nil {
		return fmt.Errorf("find unused document files: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	for _, f := range unused {
		if err := e.ShadowFS.Delete(ctx, userID, f.ID); err != nil {
			slog.WarnContext(ctx, "dataimport: delete unused document file failed", "file_id", f.ID, "error", err)
			continue
		}
		result.FilesImported--
		result.BytesImported -= f.Size
		result.importedFileIDs = slices.DeleteFunc(result.importedFileIDs, func(id string) bool { return id == f.ID })
	}
	return nil
}
