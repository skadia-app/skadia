package shadowfs

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/storagecleanup"
)

const purgeBatchSize = 20

type purgeFile struct {
	ID, Backend, Kind, Raw string
	Updated                time.Time
	Path                   string `db:"-"`
	Own, Eligible          bool
}

type purgePlace struct {
	storageLocation
	kinds, excluded             []string
	files                       []purgeFile
	count, consecutive, outside int
	marked, skip, logged        bool
}

type accountPurge struct {
	*UnifiedShadowFS
	user        string
	lock        *dbutil.SessionLock
	root        *os.Root
	remote      *S3Backend
	roots       []string
	localNames  registeredNames
	foldedRoots registeredNames
	objects     map[string]map[string]bool
	places      map[storageLocation]*purgePlace
	order       []*purgePlace
	changed     func(string)
	failures    database.PurgeFailures
}

func registryFailure(kind string) error {
	return database.PurgeStorageError{Location: "file registry", Kind: kind, Count: 1}
}

func (s *purgePlace) label() string {
	label := "local library"
	if s.backend == "s3" {
		label = strings.TrimSpace("S3 " + string(s.group))
	}
	return label
}

func (s *purgePlace) failure(n int, kind string) database.PurgeStorageError {
	return database.PurgeStorageError{Location: s.label(), Count: n, Kind: kind}
}

func (p *accountPurge) held(ctx context.Context) error {
	if ok, err := p.lock.Held(ctx); err != nil || !ok {
		return registryFailure("lock failure")
	}
	return nil
}

// DeleteAllForUser uses the session holding the lock for every registry operation.
func (u *UnifiedShadowFS) DeleteAllForUser(ctx context.Context, user string) error {
	return u.deleteAccountFiles(ctx, user, func(string) {})
}

// The callback runs synchronously at each durable storage or registry boundary.
func (u *UnifiedShadowFS) deleteAccountFiles(ctx context.Context, user string, changed func(string)) error {
	if err := u.ensureWritableStorage(ctx); err != nil {
		if errors.Is(err, ErrStorageMaintenance) {
			return database.PurgeStorageError{Location: "library", Kind: "cleanup deferred for maintenance", Count: 1}
		}
		return registryFailure("read failure")
	}
	lock, err := dbutil.AcquireSessionLock(ctx, u.pool, dbutil.AdvisoryLockKey("shadowfs:"+user), "library file purge")
	if err != nil {
		return registryFailure("lock failure")
	}
	defer lock.Unlock()
	name, err := ResolveLibraryDirName(ctx, lock.Conn(), user)
	if err != nil || !isUUID(user) {
		return registryFailure("account lookup failure")
	}
	p := &accountPurge{
		UnifiedShadowFS: u, changed: changed, user: user, lock: lock,
		roots: []string{user}, places: map[storageLocation]*purgePlace{},
		localNames: registeredNames{}, objects: map[string]map[string]bool{},
	}
	if fs.ValidPath(name) && name != "." && !strings.ContainsAny(name, "/\\\x00") && !u.LibraryDirs.Reserved(name) && !isUUID(libraryKey(name)) {
		p.roots = append(p.roots, name)
	}
	for _, dir := range storagecleanup.LegacyUserRoots() {
		p.roots = append(p.roots, dir+"/"+user)
	}
	p.foldedRoots = registeredNames{}
	for _, dir := range p.roots {
		p.foldedRoots.add(dir)
	}
	err = p.openStores()
	if p.root != nil {
		defer p.root.Close()
	}
	if err != nil {
		return err
	}
	if err := p.inventoryFiles(ctx); err != nil {
		return err
	}
	if err := p.prepare(ctx); err != nil {
		return err
	}
	if err := p.run(ctx); err != nil && !p.failures.Collect(err) {
		return err
	}
	if len(p.failures) > 0 {
		return p.failures
	}
	return nil
}

func (p *accountPurge) openStores() error {
	var err error
	if p.local != nil {
		p.root, err = os.OpenRoot(p.basePath)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			p.logFailure(p.place("local", ""), "", "open library", err)
			return p.place("local", "").failure(1, "cannot open library")
		}
		p.place("local", "")
	}
	if p.s3 != nil {
		p.remote, _ = p.s3.(*S3Backend)
		if p.remote == nil {
			return p.place("s3", "").failure(1, "unsupported object store")
		}
		for _, kind := range []string{"activity", "media", ""} {
			p.place("s3", kind)
		}
	}
	return nil
}

func (p *accountPurge) place(backend, kind string) *purgePlace {
	loc := p.storageLocation(backend, kind)
	if p.places[loc] == nil {
		p.places[loc] = &purgePlace{storageLocation: loc}
		p.order = append(p.order, p.places[loc])
	}
	return p.places[loc]
}

// Only other accounts need a protection index. A registration of this
// account is removed by name even if the directory walk already saw it.
func (p *accountPurge) inventoryFiles(ctx context.Context) error {
	var after *string
	for {
		rows, err := p.lock.Conn().Query(ctx, `SELECT id::text,storage_backend,file_type,storage_path,updated_at,
 user_id=$1, user_id=$1 OR user_id NOT IN (`+claimedAccountsSQL+`)
 FROM user_files WHERE ($2::uuid IS NULL OR id>$2) ORDER BY user_files.id LIMIT 1000`, p.user, after)
		if err != nil {
			return registryFailure("read failure")
		}
		files, err := pgx.CollectRows(rows, pgx.RowToStructByPos[purgeFile])
		if err != nil {
			return registryFailure("read failure")
		}
		for _, f := range files {
			if err := p.register(f); err != nil {
				return err
			}
		}
		if len(files) < 1000 {
			return nil
		}
		after = &files[len(files)-1].ID
	}
}

func (p *accountPurge) register(f purgeFile) error {
	s := p.place(f.Backend, f.Kind)
	path, ok := libraryPath(p.basePath, f.Raw, f.Backend)
	f.Path = path
	if f.Own {
		s.files = append(s.files, f)
	}
	if !ok {
		s.excluded = append(s.excluded, f.ID)
		if f.Own {
			s.outside++
		} else if filepath.IsAbs(f.Raw) {
			return p.protectPreviousMount(s, f)
		}
		return nil
	}
	if f.Eligible {
		s.count++
		if !slices.Contains(s.kinds, f.Kind) {
			s.kinds = append(s.kinds, f.Kind)
		}
	}
	return p.protect(s, f)
}

// A previous mount may precede any of the directories we sweep.
func (p *accountPurge) protectPreviousMount(s *purgePlace, f purgeFile) error {
	for i, c := range f.Raw {
		if c != '/' {
			continue
		}
		path, ok := libraryPath(p.basePath, f.Raw[i+1:], f.Backend)
		if !ok || !p.inSweep(path, f.Backend) {
			continue
		}
		f.Path = path
		if err := p.protect(s, f); err != nil {
			return err
		}
	}
	return nil
}

func (p *accountPurge) protect(s *purgePlace, f purgeFile) error {
	path := f.Path
	if f.Backend == "local" && p.root != nil {
		if err := p.checkRegistration(f); err != nil {
			p.logFailure(s, f.ID, "registered path or link check", err)
			return s.failure(1, "unsafe or unreadable registered path")
		}
		if !f.Own {
			p.localNames.add(path)
		}
	} else if f.Backend == "s3" && !f.Own {
		if p.objects[s.bucket] == nil {
			p.objects[s.bucket] = map[string]bool{}
		}
		for _, suffix := range purgeSuffixes {
			p.objects[s.bucket][path+suffix] = true
		}
	}
	return nil
}

func (p *accountPurge) prepare(ctx context.Context) error {
	for _, s := range p.order {
		if err := p.verify(ctx, s); err != nil {
			return err
		}
	}
	for _, s := range p.order {
		if s.skip || s.marked || len(s.files) == 0 {
			continue
		}
		if err := p.held(ctx); err != nil {
			return err
		}
		if err := p.writeMarker(ctx, s); err != nil {
			p.logFailure(s, "", "write marker", err)
			return s.failure(1, "marker write failure")
		}
		s.marked = true
		p.changed("marker created")
	}
	for _, s := range p.order {
		if s.marked {
			if err := p.settleMarker(ctx, s); err != nil {
				return err
			}
		}
	}
	return nil
}

// A marker from an earlier run may not have reached the disk yet.
func (p *accountPurge) settleMarker(ctx context.Context, s *purgePlace) error {
	if err := p.confirm(ctx, s); err != nil {
		return err
	}
	if s.backend != "local" {
		return nil
	}
	if err := p.syncMarker(); err != nil {
		p.logFailure(s, "", "sync marker", err)
		return s.failure(1, "marker write failure")
	}
	return nil
}

func (p *accountPurge) verify(ctx context.Context, s *purgePlace) error {
	if s.backend == "local" && p.local == nil || s.backend == "s3" && p.s3 == nil {
		s.skip = true
		if len(s.files) == 0 {
			return nil
		}
		if !p.AllowStorageMismatch {
			return s.failure(len(s.files), "files on unconfigured storage")
		}
		p.warnLoss(s)
		return nil
	}
	return p.verifyStore(ctx, s)
}

func (p *accountPurge) verifyStore(ctx context.Context, s *purgePlace) error {
	if err := p.available(ctx, s); err != nil {
		if s.count == 0 && len(s.files) == 0 && (s.backend == "s3" || errors.Is(err, fs.ErrNotExist)) {
			slog.Warn("library without registrations unavailable", "user_id", p.user, "location", s.label())
			s.skip = true
			return nil
		}
		p.logFailure(s, "", "access storage", err)
		return s.failure(1, "storage unavailable, restore access or create an empty folder or bucket after confirmed loss")
	}
	var err error
	s.marked, err = p.readMarker(ctx, s)
	if err != nil {
		p.logFailure(s, "", "read marker", err)
		return s.markerFailure("invalid or unreadable marker")
	}
	if s.outside > 0 && !p.AllowStorageMismatch {
		return s.failure(s.outside, "paths outside library")
	}
	match := true
	if s.count > 0 && !s.marked {
		match, err = p.prove(ctx, s)
		if err != nil {
			return err
		}
		if !match && !p.AllowStorageMismatch {
			return s.failure(1, "sample mismatch, check storage location")
		}
	}
	if !match || s.outside > 0 {
		p.warnLoss(s)
	}
	return nil
}

func (p *accountPurge) warnLoss(s *purgePlace) {
	slog.Warn("account cleanup with SKADIA_ALLOW_STORAGE_MISMATCH=true", "user_id", p.user, "location", s.label(), "registrations", len(s.files))
}

func (p *accountPurge) prove(ctx context.Context, s *purgePlace) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cache := lookupCache{}
	sample := func(filter string, args ...any) (sampleCounts, error) {
		files, err := selectSample(ctx, p.lock.Conn(), filter, append([]any{s.backend, s.kinds}, args...)...)
		if err != nil {
			return sampleCounts{}, registryFailure("sample read failure")
		}
		stable := map[sampledFile]bool{}
		for i := range files {
			files[i].Path, _ = libraryPath(p.basePath, files[i].Path, s.backend)
			stable[files[i]] = true
		}
		cache.probe(ctx, files, len(cache)+len(files), func(ctx context.Context, f sampledFile) lookupResult {
			return p.lookup(ctx, s, f)
		})
		c := countSample(files, cache, stable)
		if n := c.failed + c.denied + c.skipped + c.timedOut; n > 0 {
			slog.Error("library cleanup failed", "user_id", p.user, "location", s.label(), "operation", "check file sample",
				"failed", c.failed, "denied", c.denied, "skipped", c.skipped, "timed_out", c.timedOut)
			return c, s.failure(n, "inconclusive file lookups")
		}
		return c, nil
	}
	all, err := sample(`(user_id=$3 OR user_id NOT IN (`+claimedAccountsSQL+`)) AND NOT(id=ANY($4::uuid[]))`, p.user, append([]string{}, s.excluded...))
	if err != nil {
		return false, err
	}
	match := (all.older == 0 || all.olderFound > 0) && (all.newer == 0 || all.newerFound > 0)
	for _, ids := range s.sampleGroups() {
		c, err := sample(`id=ANY($3::uuid[])`, ids)
		if err != nil {
			return false, err
		}
		if 2*(c.olderMissing+c.newerMissing) > c.older+c.newer {
			match = false
		}
	}
	return match, nil
}

// Check each top-level directory independently, even if it is too small
// to appear in the sample for the whole library.
func (s *purgePlace) sampleGroups() map[string][]string {
	groups := map[string][]string{}
	for _, f := range s.files {
		path := f.Path
		if path == "" {
			continue
		}
		dir := ""
		if s.backend == "local" {
			dir, _, _ = strings.Cut(path, "/")
		}
		groups[dir] = append(groups[dir], f.ID)
	}
	return groups
}

func (p *accountPurge) lookup(ctx context.Context, s *purgePlace, f sampledFile) lookupResult {
	if s.backend == "s3" {
		return lookupFile(ctx, p.remote, s.storageLocation, f)
	}
	info, err := localFileInfo(p.root, f.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return lookupMissing
	}
	if err != nil {
		return lookupError(err)
	}
	if info.IsDir() {
		return lookupFailed
	}
	return lookupPresent
}

func (p *accountPurge) logFailure(s *purgePlace, id, operation string, err error) {
	if s.logged {
		return
	}
	s.logged = true
	reason := importdiag.LogReason(err)
	switch {
	case err == storagecleanup.ErrUnconfirmed || err == errMarker || err == errRegisteredLink:
		reason = err.Error()
	case errors.Is(err, errParent) || errors.Is(err, syscall.ENOTDIR):
		reason = errParent.Error()
	case errors.Is(err, fs.ErrNotExist):
		reason = "file or marker missing"
	case errors.Is(err, fs.ErrExist):
		reason = "name exists or directory not empty"
	case s.backend == "s3" && !errors.Is(err, fs.ErrPermission):
		reason = bucketFailure(err)
	}
	args := []any{"user_id", p.user, "location", s.label(), "operation", operation, "reason", reason}
	if id != "" {
		args = append(args, "file_id", id)
	}
	slog.Error("library cleanup failed", args...)
}
