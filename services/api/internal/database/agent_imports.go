package database

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// ImportKind says what an external program brings from another service.
type ImportKind string

const (
	ImportRecording ImportKind = "recording"
	ImportRoute     ImportKind = "route"
)

// ImportState is what became of an entry of another service.
type ImportState string

const (
	ImportDeleted    ImportState = "deleted"    // the user deleted it, here or before the import
	ImportExists     ImportState = "exists"     // something else already stood for it
	ImportCreated    ImportState = "created"    //
	ImportIncomplete ImportState = "incomplete" // created, but the import broke off too often
	ImportFinishing  ImportState = "finishing"  // created, but the import has not ended yet
	ImportWaiting    ImportState = "waiting"    //
	ImportSimilar    ImportState = "similar"    // not created, something similar exists
	ImportFailed     ImportState = "failed"     //
	ImportCancelled  ImportState = "cancelled"  // the access or its right ended before
)

// Again reports whether an entry in this state can begin once more.
func (s ImportState) Again() bool {
	return s == "" || s == ImportSimilar || s == ImportFailed || s == ImportCancelled
}

var unsettledOriginSQL = `EXISTS (SELECT 1 FROM activities p WHERE p.user_id = o.user_id
 AND (p.id = o.target_id OR p.parent_id = o.target_id) AND ` + unsettledImportGearSQL("p") + `)`

// importStateSQL reads the state of a row o from the stored facts. The target is
// the activity or route t. An import that broke off too often is complete after
// all once the activity no longer waits for the file, for example because the user
// uploaded it.
var importStateSQL = `CASE
	WHEN o.end_reason = 'deleted' OR o.target_id IS NOT NULL AND t.id IS NULL THEN 'deleted'
	WHEN NOT o.target_own THEN 'exists'
	WHEN o.target_own THEN CASE o.end_reason WHEN 'done' THEN 'created'
		WHEN 'incomplete' THEN CASE WHEN ` + unsettledOriginSQL + ` THEN 'finishing' WHEN t.pending = o.file_hash THEN 'incomplete' ELSE 'created' END ELSE 'finishing' END
	ELSE COALESCE(o.end_reason, 'waiting') END`

const importTargetsSQL = `LEFT JOIN LATERAL (
	SELECT a.id, a.import_pending_hash AS pending FROM activities a WHERE o.kind = 'recording' AND a.id = o.target_id AND a.user_id = o.user_id
	UNION ALL SELECT r.id, NULL FROM planned_routes r WHERE o.kind = 'route' AND r.id = o.target_id AND r.user_id = o.user_id) t ON true`

// ImportStatus is the state of an entry with what belongs to it.
type ImportStatus struct {
	ExternalID string
	State      ImportState
	TargetID   string // the activity or route, unless it is gone
	SimilarID  string // what the entry is similar to
	// Detail is a fixed reason for a failure, Notes what was left out.
	Detail string
	Notes  []string

	fileHash, lineHash string
}

// MadeOf reports whether the entry was made of this file, and of this line of it if
// the entry is a route. The line is empty if it is not known.
func (s ImportStatus) MadeOf(fileHash, lineHash string) bool {
	return s.fileHash == fileHash && (lineHash == "" || s.lineHash == "" || s.lineHash == lineHash)
}

// ImportStatuses returns the entries of a source that are known, by their ID there.
func ImportStatuses(ctx context.Context, q Querier, userID string, kind ImportKind, source ImportSource, externalIDs []string) (map[string]ImportStatus, error) {
	rows, err := q.Query(ctx, `SELECT o.external_id, `+importStateSQL+`, COALESCE(t.id::text, ''), COALESCE(o.similar_id::text, ''),
			COALESCE(o.end_detail, ''), o.notes, o.file_hash, COALESCE(o.line_hash, '')
		FROM agent_import_origins o `+importTargetsSQL+`
		WHERE o.user_id = $1 AND o.kind = $2 AND o.source = $3 AND o.external_id = ANY($4)`, userID, kind, source, externalIDs)
	if err != nil {
		return nil, fmt.Errorf("read import states: %w", err)
	}
	known := map[string]ImportStatus{}
	var s ImportStatus
	if _, err := pgx.ForEachRow(rows, []any{&s.ExternalID, &s.State, &s.TargetID, &s.SimilarID, &s.Detail, &s.Notes, &s.fileHash, &s.lineHash}, func() error {
		known[s.ExternalID] = s
		s.Notes = nil
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read import states: %w", err)
	}
	return known, nil
}

// ImportEntry is one recording that an external program hands over.
type ImportEntry struct {
	ExternalID string // in the other service
	FileID     string
	Details    ImportDetails
}

// ImportAcceptance is what became of an offered entry.
type ImportAcceptance struct {
	ImportStatus
	// Ignored means that the file differs from the accepted one and was not
	// taken, because the entry never begins again.
	Ignored bool
	// Err is ErrAgentFileUnknown, ErrNotRecording, ErrImportDetails or an error of
	// ImportEntryError. The entry is unchanged then.
	Err error
}

var (
	// ErrImportEntryTwice means that an entry was named before in the same call.
	ErrImportEntryTwice = errors.New("the entry is named twice")
	// ErrImportEntryName means that no entry can be called like this.
	ErrImportEntryName = errors.New("the entry has no usable ID")
	// ErrImportSource means that no service can be called like this.
	ErrImportSource = errors.New("the service has no usable name")
	// ErrNotRecording means that the file is a document.
	ErrNotRecording = errors.New("the file is no recording")
	// ErrImportDetails means that a text or a tag ID cannot be stored.
	ErrImportDetails = errors.New("the entry has unusable details")
)

// ImportSource is the name of another service as it is stored.
type ImportSource string

// NewImportSource returns the stored form of a name. Its spelling does not matter.
func NewImportSource(name string) (ImportSource, error) {
	if name = importName(name, 64); name == "" {
		return "", ErrImportSource
	}
	return ImportSource(strings.ToLower(name)), nil
}

// StorableText reports whether the database can store the texts.
func StorableText(texts ...string) bool {
	return !slices.ContainsFunc(texts, func(s string) bool { return !utf8.ValidString(s) || strings.ContainsRune(s, 0) })
}

// normalize returns an error if the details cannot be stored. It names each tag
// once and in the same spelling.
func (d *ImportDetails) normalize() error {
	if !StorableText(d.Title, d.Description, d.Sport, d.SubType) {
		return ErrImportDetails
	}
	ids := make([]string, len(d.TagIDs))
	for i, id := range d.TagIDs {
		tag, err := uuid.Parse(id)
		if err != nil {
			return ErrImportDetails
		}
		ids[i] = tag.String()
	}
	slices.Sort(ids)
	d.TagIDs = slices.Compact(ids)
	return nil
}

func importName(name string, most int) string {
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > most || strings.ContainsFunc(name, unicode.IsControl) {
		return ""
	}
	return name
}

// ImportEntryError returns why an entry cannot be used next to those seen before,
// and adds it to them.
func ImportEntryError(seen map[string]bool, externalID string) error {
	switch {
	case externalID == "" || importName(externalID, 200) != externalID:
		return ErrImportEntryName
	case seen[externalID]:
		return ErrImportEntryTwice
	}
	seen[externalID] = true
	return nil
}

// AcceptRecordingsTx takes recordings that an import run will work on. An entry
// that is known already begins again only if nothing was created for it. The
// caller checks the access at the end of the transaction.
func AcceptRecordingsTx(ctx context.Context, tx pgx.Tx, userID, accessID string, source ImportSource, entries []ImportEntry) ([]ImportAcceptance, error) {
	if err := lockImportOriginsTx(ctx, tx, userID); err != nil {
		return nil, err
	}
	ids := make([]string, len(entries))
	for i, e := range entries {
		ids[i] = importName(e.ExternalID, 200)
	}
	known, err := ImportStatuses(ctx, tx, userID, ImportRecording, source, ids)
	if err != nil {
		return nil, err
	}
	results, seen := make([]ImportAcceptance, len(entries)), map[string]bool{}
	for i, e := range entries {
		results[i].ExternalID = e.ExternalID
		if results[i].Err = cmp.Or(ImportEntryError(seen, e.ExternalID), e.Details.normalize()); results[i].Err != nil {
			continue
		}
		file, err := UseAgentFileTx(ctx, tx, userID, accessID, e.FileID)
		if errors.Is(err, ErrAgentFileUnknown) {
			results[i].Err = err
			continue
		}
		if err != nil {
			return nil, err
		}
		if file.Format == "pdf" {
			results[i].Err = ErrNotRecording
			continue
		}
		e.FileID = file.ID
		if before := known[e.ExternalID]; !before.State.Again() {
			results[i].ImportStatus, results[i].Ignored = before, !before.MadeOf(file.Hash, "")
			continue
		}
		if err := acceptRecordingTx(ctx, tx, userID, accessID, source, file.Hash, e); err != nil {
			return nil, err
		}
		results[i].State = ImportWaiting
	}
	return results, nil
}

func acceptRecordingTx(ctx context.Context, tx pgx.Tx, userID, accessID string, source ImportSource, hash string, e ImportEntry) error {
	details, err := json.Marshal(e.Details)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO agent_import_origins (user_id, kind, source, external_id, access_id, file_hash, file_id, details)
		VALUES ($1, 'recording', $2, $3, $4, $5, $6, $7)
		ON CONFLICT (user_id, kind, source, external_id) DO UPDATE SET access_id = EXCLUDED.access_id, accepted_at = clock_timestamp(),
			file_hash = EXCLUDED.file_hash, file_id = EXCLUDED.file_id, details = EXCLUDED.details,
			attempts = 0, attempt_id = NULL, end_reason = NULL, end_detail = NULL, similar_id = NULL, notes = '{}'`,
		userID, source, e.ExternalID, accessID, hash, e.FileID, details); err != nil {
		return fmt.Errorf("accept recording: %w", err)
	}
	return nil
}

// KnownRoutesTx returns the routes of a source that are known, by their ID there.
// Until the transaction ends nobody else can add any.
func KnownRoutesTx(ctx context.Context, tx pgx.Tx, userID string, source ImportSource, externalIDs []string) (map[string]ImportStatus, error) {
	if err := lockImportOriginsTx(ctx, tx, userID); err != nil {
		return nil, err
	}
	return ImportStatuses(ctx, tx, userID, ImportRoute, source, externalIDs)
}

// RouteOrigin says which route stands for a route of another service.
type RouteOrigin struct {
	Source             ImportSource
	ExternalID         string
	RouteID            string
	Own                bool // the import created it
	FileHash, LineHash string
}

// StoreRouteOriginTx belongs after KnownRoutesTx and the creation of the route.
func StoreRouteOriginTx(ctx context.Context, tx pgx.Tx, userID, accessID string, o RouteOrigin) error {
	if _, err := tx.Exec(ctx, `INSERT INTO agent_import_origins (user_id, kind, source, external_id, access_id, file_hash, line_hash, target_id, target_own, end_reason)
		VALUES ($1, 'route', $2, $3, $4, $5, $6, $7, $8, CASE WHEN $8 THEN 'done' END)`,
		userID, o.Source, o.ExternalID, accessID, o.FileHash, o.LineHash, o.RouteID, o.Own); err != nil {
		return fmt.Errorf("store origin of route: %w", err)
	}
	return nil
}

// ForEachAgentImportAccount visits the accounts with handed over files or open
// entries, also those that are deactivated.
func (db *DB) ForEachAgentImportAccount(ctx context.Context, visit func(context.Context, string) error) error {
	return db.forSelectedUsers(ctx, dbaccount.Jobs, `SELECT user_id FROM agent_files UNION ALL
		SELECT user_id FROM agent_import_origins WHERE (end_reason IS NULL OR end_reason = 'incomplete') AND target_own IS NOT false`, visit)
}
