package database

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Route references are what the assistant hands out for a short time: places
// it found and routes it previewed. Every instance reads them, only for the
// account they were handed to. They never change and are never extended.
//
// Lock order: the account row, the lock of the kind, reference rows. Work
// that removes rows of other accounts takes no account row and never waits
// for a reference row, so a deletion of an account cannot block it.

// RouteReferenceKind tells what a reference stands for.
type RouteReferenceKind string

const (
	RouteReferencePlace   RouteReferenceKind = "place"
	RouteReferencePreview RouteReferenceKind = "preview"
)

// RouteReferenceTTL is how long a reference is valid after it was issued.
const RouteReferenceTTL = 30 * time.Minute

// routeReferenceOverhead is what a stored reference counts on top of its
// payload towards MaxBytes.
const routeReferenceOverhead = 512

// routeReferenceLockTimeout limits each wait for a lock while issuing. One
// stuck process must not stop the others for longer.
const routeReferenceLockTimeout = "1s"

// RouteReferenceLimits bound the stored references of one kind. The oldest
// ones make room for new ones.
type RouteReferenceLimits struct {
	PerAccount int
	Total      int
	MaxBytes   int64 // 0 is no limit
}

type routeReferenceKind struct {
	lock   int64
	limits RouteReferenceLimits
}

var routeReferenceKinds = map[RouteReferenceKind]routeReferenceKind{
	RouteReferencePlace:   {LockRoutePlaceReferences, RouteReferenceLimits{PerAccount: 256, Total: 16_384}},
	RouteReferencePreview: {LockRoutePreviewReferences, RouteReferenceLimits{PerAccount: 32, Total: 2_048, MaxBytes: 128 << 20}},
}

var (
	// ErrRouteReferenceGone covers unknown, expired, displaced and foreign
	// references alike.
	ErrRouteReferenceGone = errors.New("route reference is gone")
	// ErrRouteReferencesFull says that there was no room for the new ones.
	ErrRouteReferencesFull = errors.New("no room for route references")
)

// RouteReference is a reference that was handed out.
type RouteReference struct {
	ID string
	// Label is a short name for the user, unique among the previews of the
	// account. Places have none. It gives no access.
	Label     string
	ExpiresAt time.Time
	Payload   []byte
}

// IssueRouteReferences stores the payloads of one answer together, or none of
// them, and returns them in the same order. ctx belongs to the account.
func (db *DB) IssueRouteReferences(ctx context.Context, userID string, kind RouteReferenceKind, version int, payloads [][]byte) ([]RouteReference, error) {
	return db.issueRouteReferences(ctx, userID, kind, version, payloads, routeReferenceKinds[kind].limits)
}

func (db *DB) issueRouteReferences(ctx context.Context, userID string, kind RouteReferenceKind, version int, payloads [][]byte, limits RouteReferenceLimits) ([]RouteReference, error) {
	known, ok := routeReferenceKinds[kind]
	if !ok {
		return nil, fmt.Errorf("unknown kind of route reference")
	}
	if len(payloads) == 0 {
		return nil, nil
	}
	need := routeReferenceUse{count: len(payloads)}
	for _, payload := range payloads {
		need.bytes += int64(len(payload)) + routeReferenceOverhead
	}
	if !need.fits(limits.PerAccount, limits.MaxBytes) || !need.fits(limits.Total, limits.MaxBytes) {
		return nil, ErrRouteReferencesFull
	}
	refs := make([]RouteReference, len(payloads))
	for i, payload := range payloads {
		refs[i] = RouteReference{ID: uuid.NewString(), Payload: payload}
	}
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		if err := dbaccount.SetLocal(ctx, tx, "lock_timeout", routeReferenceLockTimeout); err != nil {
			return err
		}
		if err := keepActiveAccountTx(ctx, tx, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, known.lock); err != nil {
			return err
		}
		if err := db.makeRouteReferenceRoomTx(ctx, tx, userID, kind, need, limits); err != nil {
			return err
		}
		if kind == RouteReferencePreview {
			if err := labelPreviewsTx(ctx, tx, userID, refs); err != nil {
				return err
			}
		}
		return storeRouteReferencesTx(ctx, tx, userID, kind, version, refs)
	})
	if err != nil {
		return nil, err
	}
	return refs, nil
}

// storeRouteReferencesTx writes the references and sets when they expire. The
// clock is read after every wait.
func storeRouteReferencesTx(ctx context.Context, tx pgx.Tx, userID string, kind RouteReferenceKind, version int, refs []RouteReference) error {
	ids, payloads, labels := make([]string, len(refs)), make([][]byte, len(refs)), make([]string, len(refs))
	for i, ref := range refs {
		ids[i], payloads[i], labels[i] = ref.ID, ref.Payload, ref.Label
	}
	rows, err := tx.Query(ctx, `
		INSERT INTO agent_route_references (id, user_id, kind, format_version, issued_at, expires_at, payload, payload_bytes, label)
		SELECT new.id, $1, $2, $3, now.at, now.at + $4::bigint * interval '1 microsecond', new.payload, octet_length(new.payload), NULLIF(new.label, '')
		FROM unnest($5::uuid[], $6::bytea[], $7::text[]) AS new(id, payload, label), (SELECT clock_timestamp() AS at) AS now
		RETURNING expires_at`,
		userID, kind, version, RouteReferenceTTL.Microseconds(), ids, payloads, labels)
	if err != nil {
		return err
	}
	// All of them expire at the same time.
	expires, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		return err
	}
	if len(expires) != len(refs) {
		return errors.New("route references were not stored")
	}
	for i, at := range expires {
		refs[i].ExpiresAt = at
	}
	return nil
}

// Letters that are not taken for a digit or for each other.
const (
	routeLabelLetters = "ABCDEFGHKLMNPRSTUVWXYZ"
	routeLabelCount   = len(routeLabelLetters) * 100
)

// labelPreviewsTx picks a free label for each new preview, at random so that
// the label of a used one does not soon return for another route. It runs
// under the lock of the kind.
func labelPreviewsTx(ctx context.Context, tx pgx.Tx, userID string, refs []RouteReference) error {
	rows, err := tx.Query(ctx, `SELECT label FROM agent_route_references WHERE user_id = $1 AND label IS NOT NULL`, userID)
	if err != nil {
		return err
	}
	taken, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(taken)+len(refs) > routeLabelCount {
		return ErrRouteReferencesFull
	}
	for i := range refs {
		n := rand.IntN(routeLabelCount)
		for ; ; n = (n + 1) % routeLabelCount {
			if label := fmt.Sprintf("%c%02d", routeLabelLetters[n/100], n%100); !slices.Contains(taken, label) {
				refs[i].Label = label
				taken = append(taken, label)
				break
			}
		}
	}
	return nil
}

// keepActiveAccountTx keeps the account from being deleted until tx ends.
func keepActiveAccountTx(ctx context.Context, tx pgx.Tx, userID string) error {
	var active bool
	err := tx.QueryRow(ctx, `
		SELECT is_active AND deleted_at IS NULL AND purge_started_at IS NULL
		FROM users WHERE id = $1 FOR KEY SHARE`, userID).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !active {
		return errors.New("account is not active")
	}
	return err
}

type routeReferenceUse struct {
	count int
	bytes int64
}

func (u routeReferenceUse) fits(count int, bytes int64) bool {
	return u.count <= count && (bytes == 0 || u.bytes <= bytes)
}

// makeRouteReferenceRoomTx removes expired references, then the oldest ones of
// the account, then the oldest ones of all. It runs under the lock of the kind.
func (db *DB) makeRouteReferenceRoomTx(ctx context.Context, tx pgx.Tx, userID string, kind RouteReferenceKind, need routeReferenceUse, limits RouteReferenceLimits) error {
	// The purpose reads no payload and no account.
	shared := func(fn func(context.Context) error) error {
		return db.Accounts.InSystem(ctx, tx, dbaccount.Cleanup, fn)
	}
	if err := shared(func(ctx context.Context) error {
		_, err := deleteExpiredRouteReferences(ctx, tx, kind)
		return err
	}); err != nil {
		return err
	}

	const own = `user_id = $1 AND kind = $2`
	if err := makeRoom(ctx, tx, own, []any{userID, kind}, need, limits.PerAccount, 0); err != nil {
		return err
	}
	return shared(func(ctx context.Context) error {
		return makeRoom(ctx, tx, `kind = $1`, []any{kind}, need, limits.Total, limits.MaxBytes)
	})
}

// makeRoom removes the oldest references of a scope until need fits. One of
// them that somebody else holds is not waited for and not replaced by a
// younger one: then there is no room.
func makeRoom(ctx context.Context, tx pgx.Tx, scope string, args []any, need routeReferenceUse, count int, bytes int64) error {
	used := func() (routeReferenceUse, error) {
		var u routeReferenceUse
		err := tx.QueryRow(ctx, `
			SELECT count(*), COALESCE(sum(payload_bytes + `+fmt.Sprint(routeReferenceOverhead)+`::bigint), 0)::bigint
			FROM agent_route_references WHERE `+scope, args...).Scan(&u.count, &u.bytes)
		u.count += need.count
		u.bytes += need.bytes
		return u, err
	}
	have, err := used()
	if err != nil || have.fits(count, bytes) {
		return err
	}
	if bytes == 0 {
		have.bytes = 0
	}
	overCount, overBytes := fmt.Sprintf("$%d::bigint", len(args)+1), fmt.Sprintf("$%d::bigint", len(args)+2)
	// "before" is what the older ones free; a row goes while that is too little.
	if _, err = tx.Exec(ctx, `
		WITH oldest AS MATERIALIZED (
			SELECT id FROM (
				SELECT id, row_number() OVER age - 1 AS rows_before,
				       COALESCE(sum(payload_bytes + `+fmt.Sprint(routeReferenceOverhead)+`::bigint) OVER (age ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING), 0) AS bytes_before
				FROM agent_route_references WHERE `+scope+`
				WINDOW age AS (ORDER BY issued_at, id)
			) aged
			WHERE rows_before < `+overCount+` OR bytes_before < `+overBytes+`
		), free AS MATERIALIZED (
			SELECT id FROM agent_route_references WHERE id IN (SELECT id FROM oldest) FOR UPDATE SKIP LOCKED
		)
		DELETE FROM agent_route_references WHERE id IN (SELECT id FROM free)`,
		append(slices.Clone(args), max(have.count-count, 0), max(have.bytes-bytes, 0))...); err != nil {
		return err
	}
	have, err = used()
	if err == nil && !have.fits(count, bytes) {
		return ErrRouteReferencesFull
	}
	return err
}

// routeReferenceSweepRows is how many expired references one step removes.
const routeReferenceSweepRows = 500

func deleteExpiredRouteReferences(ctx context.Context, tx pgx.Tx, kind RouteReferenceKind) (int64, error) {
	tag, err := tx.Exec(ctx, `
		WITH free AS MATERIALIZED (
			SELECT id FROM agent_route_references
			WHERE kind = $1 AND expires_at <= clock_timestamp()
			ORDER BY expires_at LIMIT $2 FOR UPDATE SKIP LOCKED
		)
		DELETE FROM agent_route_references WHERE id IN (SELECT id FROM free)`, kind, routeReferenceSweepRows)
	return tag.RowsAffected(), err
}

// SweepRouteReferences removes expired references. A kind that is being
// issued is left out: issuing removes expired ones itself.
func SweepRouteReferences(ctx context.Context, pool *pgxpool.Pool) error {
	ctx = dbaccount.System(ctx, dbaccount.Cleanup)
	var errs []error
	for kind, known := range routeReferenceKinds {
		for more := true; more; {
			err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				more = false
				var alone bool
				if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, known.lock).Scan(&alone); err != nil || !alone {
					return err
				}
				removed, err := deleteExpiredRouteReferences(ctx, tx, kind)
				more = removed == routeReferenceSweepRows
				return err
			})
			if err != nil {
				more = false
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// RouteReference returns a valid reference of the account.
func (db *DB) RouteReference(ctx context.Context, userID string, kind RouteReferenceKind, version int, id string) (RouteReference, error) {
	return readRouteReference(ctx, db.Pool, userID, kind, version, id, "")
}

// TakeRouteReferenceTx removes a valid reference and returns its payload, both
// in tx: if tx does not commit, the reference stays. The first of two takers
// gets it.
func (db *DB) TakeRouteReferenceTx(ctx context.Context, tx pgx.Tx, userID string, kind RouteReferenceKind, version int, id string) ([]byte, error) {
	if err := keepActiveAccountTx(ctx, tx, userID); err != nil {
		return nil, err
	}
	// The lock can take time. The validity is checked once it is held.
	if _, err := readRouteReference(ctx, tx, userID, kind, version, id, " FOR UPDATE"); err != nil {
		return nil, err
	}
	ref, err := readRouteReference(ctx, tx, userID, kind, version, id, "")
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `DELETE FROM agent_route_references WHERE id = $1 AND user_id = $2`, id, userID)
	return ref.Payload, err
}

func readRouteReference(ctx context.Context, q Querier, userID string, kind RouteReferenceKind, version int, id, lock string) (RouteReference, error) {
	ref := RouteReference{ID: id}
	if !model.IsCanonicalUUID(id) {
		return ref, ErrRouteReferenceGone
	}
	err := q.QueryRow(ctx, `
		SELECT payload, expires_at, COALESCE(label, '') FROM agent_route_references
		WHERE id = $1 AND user_id = $2 AND kind = $3 AND format_version = $4 AND expires_at > clock_timestamp()`+lock,
		id, userID, kind, version).Scan(&ref.Payload, &ref.ExpiresAt, &ref.Label)
	if errors.Is(err, pgx.ErrNoRows) {
		return ref, ErrRouteReferenceGone
	}
	return ref, err
}
