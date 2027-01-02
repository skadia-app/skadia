package agentimport

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// RouteEntry is a planned route that an external program hands over.
type RouteEntry struct {
	ExternalID string // in the other service
	FileID     string
	// Line is the number of the line in the file, from 1. It can be 0 if the file
	// has only one.
	Line           int
	Title          string
	Description    string
	Sport, SubType string
	TagIDs         []string
	// EvenIfSimilar saves the route although a similar one exists, but never next
	// to one with the same line.
	EvenIfSimilar bool
}

var (
	// ErrNotGPX means that a file of another format was named for a route.
	ErrNotGPX = errors.New("the file is not a GPX file")
	// ErrRouteDetails means that a text or the sport cannot be used.
	ErrRouteDetails = errors.New("the route has no usable title, description or sport")
)

// LineError means that an entry has to say which line of its file it is.
type LineError struct{ Lines []RouteLine }

func (e *LineError) Error() string { return fmt.Sprintf("the file has %d lines", len(e.Lines)) }

// RouteLine describes a line of a file, so that the program can choose.
type RouteLine struct {
	Number    int
	Name      string
	Points    int
	DistanceM float64
}

// RouteBatch holds routes that are read and checked, and can be saved.
type RouteBatch struct {
	db               *database.DB
	userID, accessID string
	entries          []routeCandidate
	hausdorffM       float64
	lengthDiffKm     float64
}

type routeCandidate struct {
	RouteEntry
	err                error
	fileHash, lineHash string
	route              *model.PlannedRoute
	line               orb.LineString
}

// PrepareRoutes reads the files of the entries. That can take a while, so it comes
// before the transaction that saves the routes. What is wrong with a single entry
// shows in its result.
func PrepareRoutes(ctx context.Context, db *database.DB, userID, accessID string, entries []RouteEntry) (*RouteBatch, error) {
	b := &RouteBatch{db: db, userID: userID, accessID: accessID, entries: make([]routeCandidate, len(entries))}
	settings, err := db.GetEnrichmentSettings(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("read limits for similar routes: %w", err)
	}
	b.hausdorffM, b.lengthDiffKm = settings.RouteDuplicateHausdorffM, settings.RouteDuplicateLengthDiffKm
	files := map[string][]int{} // the entries of each file, which is read once
	for i, e := range entries {
		b.entries[i].RouteEntry = e
		files[e.FileID] = append(files[e.FileID], i)
	}
	for id, of := range files {
		file, err := db.AgentFile(ctx, userID, accessID, id)
		if err != nil && !errors.Is(err, database.ErrAgentFileUnknown) {
			return nil, err
		}
		var lines []routing.GPXFileLine
		switch {
		case err != nil:
		case file.Format != "gpx":
			err = ErrNotGPX
		default:
			lines, err = routing.ReadGPXFile(file.Content)
		}
		for _, i := range of {
			c := &b.entries[i]
			if file != nil {
				c.fileHash = file.Hash
			}
			if c.err = err; err == nil {
				c.err = c.read(userID, lines)
			}
		}
	}
	return b, nil
}

// read makes the route of one of the lines.
func (c *routeCandidate) read(userID string, lines []routing.GPXFileLine) error {
	number := c.Line
	if number == 0 && len(lines) == 1 {
		number = 1
	}
	if number < 1 || number > len(lines) {
		e := &LineError{}
		for i, line := range lines {
			e.Lines = append(e.Lines, RouteLine{Number: i + 1, Name: line.Name, Points: len(line.Line), DistanceM: line.Length()})
		}
		return e
	}
	route, err := lines[number-1].Route()
	if err != nil {
		return err
	}
	route.UserID, route.Name, route.SportType = userID, c.Title, c.Sport
	if c.Description != "" {
		route.Description = &c.Description
	}
	if c.SubType != "" {
		route.SubType = &c.SubType
	}
	if c.Sport == "" || !database.StorableText(c.Title, c.Description) || database.NormalizeNewRouteSport(route) != nil {
		return ErrRouteDetails
	}
	route.Profile = routing.ProfileForSport(route.SportType, route.SubType)
	path, err := routing.NormalizeGPXRoute(route)
	if errors.Is(err, routing.ErrGPXSize) {
		return err
	}
	if err != nil {
		return ErrRouteDetails
	}
	c.route, c.line = route, path.Line
	c.lineHash = fmt.Sprintf("%x", sha256.Sum256([]byte(route.GeometryGeoJSON)))
	slices.Sort(c.TagIDs)
	c.TagIDs = slices.Compact(c.TagIDs)
	return nil
}

// SaveTx saves the routes of the batch. One that cannot be saved does not stop the
// others. The errors of a result are those of database.ImportEntryError and
// PrepareRoutes, a *routing.GPXFileError and database.ErrGPXTags. An error of the
// whole call means that nothing must be kept. What a file said when the batch was
// prepared counts, also if the file has gone since. The caller checks the access at
// the end of the transaction.
func (b *RouteBatch) SaveTx(ctx context.Context, tx pgx.Tx, source database.ImportSource) ([]database.ImportAcceptance, error) {
	ids := make([]string, 0, len(b.entries))
	results, seen := make([]database.ImportAcceptance, len(b.entries)), map[string]bool{}
	for i, c := range b.entries {
		results[i].ExternalID = c.ExternalID
		if results[i].Err = database.ImportEntryError(seen, c.ExternalID); results[i].Err == nil {
			ids = append(ids, c.ExternalID)
		}
	}
	known, err := database.KnownRoutesTx(ctx, tx, b.userID, source, ids)
	if err != nil {
		return nil, err
	}
	for i := range b.entries {
		c, result := &b.entries[i], &results[i]
		if result.Err != nil {
			continue
		}
		if before := known[c.ExternalID]; c.fileHash != "" && !before.State.Again() {
			result.ImportStatus, result.Ignored = before, !before.MadeOf(c.fileHash, c.lineHash)
		} else if result.Err = c.err; result.Err == nil {
			if err := b.save(ctx, tx, source, c, result); err != nil {
				return nil, err
			}
		}
		if result.Err != nil {
			continue // the file stays for a corrected entry
		}
		if _, _, err := database.UseAgentFileTx(ctx, tx, b.userID, b.accessID, c.FileID); err != nil && !errors.Is(err, database.ErrAgentFileUnknown) {
			return nil, err
		}
	}
	return results, nil
}

func (b *RouteBatch) save(ctx context.Context, tx pgx.Tx, source database.ImportSource, c *routeCandidate, result *database.ImportAcceptance) error {
	in := database.GPXImport{Route: *c.route, Line: c.line, OperationID: uuid.NewString(), InputHash: c.lineHash, TagIDs: c.TagIDs}
	if !c.EvenIfSimilar {
		in.Admit = func(ctx context.Context, tx pgx.Tx) error {
			similar, err := importer.FindSimilarRoute(ctx, tx, b.userID, c.route.GeometryGeoJSON, *c.route.TotalDistanceM, b.hausdorffM, b.lengthDiffKm)
			if err != nil || similar == nil {
				return err
			}
			return &similarError{similar.ExistingRouteID}
		}
	}
	origin := database.RouteOrigin{Source: source, ExternalID: c.ExternalID, FileHash: c.fileHash, LineHash: c.lineHash}
	err := pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error { // a savepoint
		route, _, err := b.db.SaveGPXRouteTx(ctx, tx, in)
		if err != nil {
			return err
		}
		origin.RouteID, origin.Own = route.ID, true
		return nil
	})
	result.State = database.ImportCreated
	if duplicate, ok := errors.AsType[*database.GPXDuplicateError](err); ok {
		result.State, origin.RouteID = database.ImportExists, duplicate.RouteID
	} else if similar, ok := errors.AsType[*similarError](err); ok {
		result.State, result.SimilarID = database.ImportSimilar, similar.id
		return nil
	} else if errors.Is(err, database.ErrGPXTags) {
		result.State, result.Err = "", database.ErrGPXTags
		return nil
	} else if err != nil {
		return err
	}
	result.TargetID = origin.RouteID
	return database.StoreRouteOriginTx(ctx, tx, b.userID, b.accessID, origin)
}
