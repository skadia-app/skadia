package shadowfs

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

// The local library has a single sample. Each S3 group has its own
// sample and request budget even when groups share a bucket.
type storageLocation struct {
	backend, bucket string
	group           bucketGroup
}

type registryInventory map[storageLocation][]string

func (u *UnifiedShadowFS) inventory(ctx context.Context, onlyBackend string) (registryInventory, error) {
	rows, err := u.pool.Query(ctx, `SELECT DISTINCT storage_backend, file_type
		FROM user_files WHERE `+AvailableFileSQL+` AND ($1 = '' OR storage_backend = $1)`, onlyBackend)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	inventory := registryInventory{}
	for rows.Next() {
		var backend, kind string
		if err := rows.Scan(&backend, &kind); err != nil {
			return nil, err
		}
		loc := u.storageLocation(backend, kind)
		inventory[loc] = append(inventory[loc], kind)
	}
	return inventory, rows.Err()
}

func (u *UnifiedShadowFS) storageLocation(backend, kind string) storageLocation {
	loc := storageLocation{backend: backend}
	if backend == "s3" {
		loc.bucket, loc.group = u.bucketAndGroup(kind)
	}
	return loc
}

type sampledFile struct {
	ID, Path, Kind string
	Updated        time.Time
}

// Each sort returns at most twenty rows but can scan every candidate.
// UNION removes overlap and the outer order breaks ties consistently.
func (u *UnifiedShadowFS) sampleFiles(ctx context.Context, loc storageLocation, kinds []string) ([]sampledFile, error) {
	return selectSample(ctx, u.pool, AvailableFileSQL+` AND status = 'active' AND NOT is_renaming AND storage_path NOT LIKE '/%'`, loc.backend, kinds)
}

func selectSample(ctx context.Context, q database.Querier, filter string, args ...any) ([]sampledFile, error) {
	rows, err := q.Query(ctx, `
		WITH candidates AS NOT MATERIALIZED (
			SELECT id, storage_path, file_type, updated_at, created_at FROM user_files
			WHERE storage_backend = $1 AND file_type = ANY($2)
			  AND file_type NOT IN ('thumb','preview') AND (`+filter+`)
		), sample AS (
			(SELECT * FROM candidates ORDER BY created_at, id LIMIT 20)
			UNION
			(SELECT * FROM candidates ORDER BY created_at DESC, id DESC LIMIT 20)
		)
		SELECT id::text, storage_path, file_type, updated_at FROM sample ORDER BY created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[sampledFile])
}

type lookupResult int

const (
	lookupTimeout lookupResult = iota // also the default for an unanswered request
	lookupDenied
	lookupFailed
	lookupPresent
	lookupMissing
	lookupSkipped
)

func lookupFile(ctx context.Context, backend StorageBackend, loc storageLocation, file sampledFile) lookupResult {
	opts := &BackendOpts{Bucket: loc.bucket}
	var exists bool
	var err error
	if remote, ok := backend.(*S3Backend); ok {
		// An SDK retry also counts against the forty object requests.
		exists, err = remote.exists(ctx, file.Path, opts, func(o *s3.Options) { o.RetryMaxAttempts = 1 })
	} else {
		exists, err = backend.Exists(ctx, file.Path, opts)
	}
	if err != nil {
		return lookupError(err)
	}
	if exists {
		return lookupPresent
	}
	return lookupMissing
}

type storageHTTPError interface {
	error
	HTTPStatusCode() int
}

func lookupError(err error) lookupResult {
	netErr, network := errors.AsType[net.Error](err)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || network && netErr.Timeout() {
		return lookupTimeout
	}
	status, ok := errors.AsType[storageHTTPError](err)
	if errors.Is(err, fs.ErrPermission) || ok && (status.HTTPStatusCode() == http.StatusForbidden || status.HTTPStatusCode() == http.StatusUnauthorized) {
		return lookupDenied
	}
	return lookupFailed
}

type lookupCache map[sampledFile]lookupResult

// Keep the request budget across a redraw. A local stat can block even
// after cancellation, so it only sends its answer into a buffered channel.
func (cache lookupCache) probe(ctx context.Context, files []sampledFile, budget int, lookup func(context.Context, sampledFile) lookupResult) {
	type answer struct {
		file   sampledFile
		result lookupResult
	}
	answers := make(chan answer, len(files))
	pending := 0
	for _, file := range files {
		if _, seen := cache[file]; seen {
			continue
		}
		if len(cache) >= budget {
			cache[file] = lookupSkipped
			continue
		}
		cache[file] = lookupTimeout
		if ctx.Err() != nil {
			continue
		}
		pending++
		go func() { answers <- answer{file, lookup(ctx, file)} }()
	}
	for range pending {
		select {
		case a := <-answers:
			cache[a.file] = a.result
		case <-ctx.Done():
			return
		}
	}
}

// A missing file may have moved or been deleted by another instance during
// the lookup. Compare the entire sampled identity, including its revision.
func (u *UnifiedShadowFS) unchangedMissing(ctx context.Context, loc storageLocation, files []sampledFile, cache lookupCache) (map[sampledFile]bool, error) {
	var ids []string
	for _, file := range files {
		if cache[file] == lookupMissing {
			ids = append(ids, file.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := u.pool.Query(ctx, `SELECT id::text, storage_path, file_type, updated_at FROM user_files
		WHERE id = ANY($1::uuid[]) AND storage_backend = $2 AND status = 'active' AND NOT is_renaming AND `+AvailableFileSQL, ids, loc.backend)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	stable := map[sampledFile]bool{}
	for rows.Next() {
		var file sampledFile
		if err := rows.Scan(&file.ID, &file.Path, &file.Kind, &file.Updated); err != nil {
			return nil, err
		}
		stable[file] = true
	}
	return stable, rows.Err()
}
