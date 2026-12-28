package shadowfs

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/storagecleanup"
)

var purgeSuffixes = slices.Concat([]string{""}, companionSuffixes)

var errRegisteredLink = errors.New("registered link intersects cleanup")

func (p *accountPurge) inSweep(path, backend string) bool {
	if backend != "local" || p.root == nil {
		for _, dir := range p.roots {
			if path == dir || strings.HasPrefix(path, dir+"/") {
				return true
			}
		}
		return false
	}
	// Only the first component (two for legacy directories) can be a root.
	part, rest, _ := strings.Cut(path, "/")
	key := libraryKey(part)
	if slices.Contains(storagecleanup.LegacyUserRoots(), key) {
		next, _, _ := strings.Cut(rest, "/")
		part += "/" + next
		key += "/" + libraryKey(next)
	}
	found, _ := p.foldedRoots.matches(p.root, part, key, "")
	return found
}

func (p *accountPurge) checkRegistration(f purgeFile) error {
	if err := checkParents(p.root, f.Path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if f.Own {
		return nil
	}
	for _, suffix := range purgeSuffixes {
		name := f.Path + suffix
		info, err := p.root.Lstat(name)
		if absent(err, suffix) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 && p.inSweep(name, "local") {
			return errRegisteredLink
		}
	}
	return nil
}

func absent(err error, suffix string) bool {
	return errors.Is(err, fs.ErrNotExist) || suffix != "" && errors.Is(err, syscall.ENAMETOOLONG)
}

func (p *accountPurge) removeEmpty(dir string) error {
	root := p.root
	info, err := localFileInfo(root, dir)
	if err == nil && info.IsDir() {
		err = root.Remove(dir)
		if err == nil {
			p.changed("directory removed")
		}
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrExist) || errors.Is(err, syscall.EBUSY) {
		return nil
	}
	return err
}

func (p *accountPurge) record(s *purgePlace, id, kind string, cause error) error {
	if cause == nil {
		s.consecutive = 0
		return nil
	}
	p.logFailure(s, id, kind, cause)
	p.failures.Add(s.failure(1, kind))
	s.consecutive++
	if s.consecutive >= 10 {
		return s.failure(1, "cleanup stopped after ten consecutive failures")
	}
	return nil
}

// An incomplete directory or prefix pass leaves every registration in
// that bucket available to the next run, including those of other groups.
func (p *accountPurge) run(ctx context.Context) error {
	if err := p.checkVersions(ctx); err != nil {
		return err
	}
	blocked := map[string]bool{}
	swept := map[string]bool{}
	for _, s := range p.order {
		if s.skip || swept[s.bucket] {
			continue
		}
		swept[s.bucket] = true
		if err := p.held(ctx); err != nil {
			return err
		}
		var err error
		if s.backend == "local" {
			blocked[s.bucket], err = p.clearLocal(ctx, s)
		} else {
			blocked[s.bucket], err = p.clearBucket(ctx, s)
		}
		if err != nil {
			return err
		}
	}
	for _, s := range p.order {
		slices.SortStableFunc(s.files, func(a, b purgeFile) int { return previewOrder(a) - previewOrder(b) })
		if err := p.clearRegistrations(ctx, s, blocked[s.bucket]); err != nil {
			return err
		}
	}
	if len(p.failures) > 0 {
		return nil
	}
	return p.finish(ctx)
}

func (p *accountPurge) clearRegistrations(ctx context.Context, s *purgePlace, blocked bool) error {
	for batch := range slices.Chunk(s.files, purgeBatchSize) {
		if err := p.held(ctx); err != nil {
			return err
		}
		done := batch
		if !s.skip {
			var err error
			done, err = p.removeBatch(ctx, s, batch)
			if err != nil {
				return err
			}
			if err := p.confirm(ctx, s); err != nil {
				return err
			}
		}
		if !blocked && len(done) > 0 {
			if err := p.retire(ctx, done); err != nil {
				return err
			}
			p.changed("registrations removed")
		}
	}
	return nil
}

func previewOrder(f purgeFile) int {
	if f.Kind == "thumb" || f.Kind == "preview" {
		return 0
	}
	return 1
}

func (p *accountPurge) clearLocal(ctx context.Context, s *purgePlace) (bool, error) {
	var failed bool
	record := func(err error) error {
		failed = failed || err != nil
		return p.record(s, "", "directory cleanup failure", err)
	}
	for _, dir := range p.roots {
		if err := p.visitLocal(ctx, dir, record); err != nil {
			return failed, err
		}
	}
	return failed, nil
}

// Read raw directory entries so that all local byte names are accepted.
func (p *accountPurge) visitLocal(ctx context.Context, path string, record func(error) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := localFileInfo(p.root, path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return record(err)
	}
	if !info.IsDir() {
		if slices.Contains(p.roots, path) && info.Mode()&fs.ModeSymlink == 0 {
			return nil
		}
		if err := p.held(ctx); err != nil {
			return err
		}
		return record(p.removeLocal(path, ""))
	}
	dir, err := p.root.Open(path)
	if err != nil {
		return record(err)
	}
	entries, err := dir.ReadDir(-1)
	if err = errors.Join(err, dir.Close()); err != nil {
		return record(err)
	}
	for _, entry := range entries {
		if err := p.visitLocal(ctx, filepath.Join(path, entry.Name()), record); err != nil {
			return err
		}
	}
	if err := p.removeEmpty(path); err != nil {
		return record(err)
	}
	return nil
}

func (p *accountPurge) removeLocal(path, suffix string) error {
	key := path + suffix
	if keep, err := p.localNames.contains(p.root, key); keep || err != nil {
		return err
	}
	err := checkParents(p.root, path)
	if err == nil {
		err = p.root.Remove(key)
		if err == nil {
			p.changed("file removed")
		}
	}
	if absent(err, suffix) {
		return nil
	}
	return err
}

func (p *accountPurge) clearBucket(ctx context.Context, s *purgePlace) (bool, error) {
	var failed bool
	var keys []string
	flush := func() error {
		err := p.flushPrefix(ctx, s, keys, &failed)
		keys = keys[:0]
		return err
	}
	for _, dir := range p.roots {
		prefix := dir + "/"
		var stop error
		err := p.remote.ListFunc(ctx, prefix, &BackendOpts{Bucket: s.bucket}, func(key string) error {
			if !strings.HasPrefix(key, prefix) {
				return errors.New("unexpected object prefix")
			}
			if !p.objects[s.bucket][key] {
				keys = append(keys, key)
			}
			if len(keys) == s3DeleteBatch {
				stop = flush()
			}
			return stop
		})
		if stop != nil {
			return failed, stop
		}
		if err != nil {
			failed = true
			if err := p.record(s, "", "prefix listing failure", err); err != nil {
				return failed, err
			}
		}
	}
	err := flush()
	return failed, err
}

func (p *accountPurge) flushPrefix(ctx context.Context, s *purgePlace, keys []string, failed *bool) error {
	if len(keys) == 0 {
		return nil
	}
	if err := p.held(ctx); err != nil {
		return err
	}
	failures, err := p.remote.deleteKeys(ctx, s.bucket, keys)
	p.changed("objects removed")
	if err != nil {
		*failed = true
		return p.record(s, "", "prefix deletion failure", err)
	}
	for _, key := range keys {
		*failed = *failed || failures[key] != nil
		if err := p.record(s, "", "prefix deletion failure", failures[key]); err != nil {
			return err
		}
	}
	return nil
}

func (p *accountPurge) removeBatch(ctx context.Context, s *purgePlace, batch []purgeFile) ([]purgeFile, error) {
	var failed map[string]error
	if s.backend == "s3" {
		var err error
		failed, err = p.removeObjects(ctx, s, batch)
		if err != nil {
			return nil, p.record(s, "", "file or companion deletion failure", err)
		}
	}
	var done []purgeFile
	for _, f := range batch {
		cause := failed[f.ID]
		if s.backend == "local" && f.Path != "" {
			cause = p.removeRegistered(f.Path)
		}
		if err := p.record(s, f.ID, "file or companion deletion failure", cause); err != nil {
			return nil, err
		}
		if cause == nil {
			done = append(done, f)
		}
	}
	return done, nil
}

func (p *accountPurge) removeRegistered(path string) error {
	var failure error
	for _, suffix := range purgeSuffixes {
		if err := p.removeLocal(path, suffix); err != nil {
			failure = err
		}
	}
	for dir := filepath.Dir(path); dir != "." && !p.LibraryDirs.Reserved(dir); dir = filepath.Dir(dir) {
		if err := p.removeEmpty(dir); err != nil {
			return err
		}
	}
	return failure
}

func (p *accountPurge) removeObjects(ctx context.Context, s *purgePlace, batch []purgeFile) (map[string]error, error) {
	// An object can be a companion and have its own registration.
	owners := map[string][]string{}
	for _, f := range batch {
		if f.Path == "" {
			continue
		}
		for _, suffix := range purgeSuffixes {
			if key := f.Path + suffix; !p.objects[s.bucket][key] {
				owners[key] = append(owners[key], f.ID)
			}
		}
	}
	if len(owners) == 0 {
		return nil, nil
	}
	failures, err := p.remote.deleteKeys(ctx, s.bucket, slices.Sorted(maps.Keys(owners)))
	p.changed("objects removed")
	if err != nil {
		return nil, err
	}
	failed := map[string]error{}
	for key, ids := range owners {
		if failures[key] == nil {
			continue
		}
		for _, id := range ids {
			failed[id] = failures[key]
		}
	}
	return failed, nil
}

// A previous batch may have cleared replaced_by via the foreign key.
const expectedFilesSQL = `unnest($2::uuid[],$3::text[],$4::text[],$5::text[],$6::timestamptz[])
 AS expected(id,backend,kind,path,updated)
 WHERE f.user_id=$1 AND f.id=expected.id AND f.storage_backend=expected.backend
 AND f.file_type=expected.kind AND f.storage_path=expected.path AND f.updated_at=expected.updated`

func (p *accountPurge) versions(files []purgeFile) []any {
	ids, backends, kinds, paths := make([]string, len(files)), make([]string, len(files)), make([]string, len(files)), make([]string, len(files))
	updated := make([]time.Time, len(files))
	for i, f := range files {
		ids[i], backends[i], kinds[i], paths[i], updated[i] = f.ID, f.Backend, f.Kind, f.Raw, f.Updated
	}
	return []any{p.user, ids, backends, kinds, paths, updated}
}

// A file may have moved to another store during the checks, before
// that store has a marker. Stop before sweeping any directories.
func (p *accountPurge) checkVersions(ctx context.Context) error {
	for _, s := range p.order {
		for files := range slices.Chunk(s.files, 1000) {
			var matched int
			if err := p.lock.Conn().QueryRow(ctx, `SELECT count(*) FROM user_files f, `+expectedFilesSQL, p.versions(files)...).Scan(&matched); err != nil {
				return registryFailure("read failure")
			}
			if matched != len(files) {
				return registryFailure("registration changed")
			}
		}
	}
	return nil
}

// Check the versions again at removal and commit only while the lock is held.
func (p *accountPurge) retire(ctx context.Context, files []purgeFile) error {
	err := pgx.BeginFunc(ctx, p.lock.Conn(), func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM user_files f USING `+expectedFilesSQL, p.versions(files)...)
		if err != nil {
			return registryFailure("delete failure")
		}
		if tag.RowsAffected() != int64(len(files)) {
			return registryFailure("registration changed")
		}
		return p.held(ctx)
	})
	if err != nil {
		if failure, ok := errors.AsType[database.PurgeStorageError](err); ok {
			return failure
		}
		return registryFailure("transaction failure")
	}
	return nil
}
