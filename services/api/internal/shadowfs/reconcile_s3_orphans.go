package shadowfs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/google/uuid"
)

const (
	// s3OrphanPageSize is the number of listed keys looked up in one query.
	s3OrphanPageSize = 1000
	// s3OrphanLogLimit is the number of files, and of directories with and
	// without an account, named in the log for one bucket. The rest is only
	// counted.
	s3OrphanLogLimit = 1000
)

// moreLegacyRoots are further directories of earlier versions, laid out as
// legacyUserRoots.
var moreLegacyRoots = []string{"gear-component", "import-queue", "media-temp"}

// companionSuffixes are the sidecar suffixes written next to a registered
// main file (PutCompanion). Sidecars have no user_files row of their own.
var companionSuffixes = []string{".meta.json", ".meta"}

// ---------- Check 11: S3 orphan warnings ----------
// S3 objects with no corresponding registry entry. Log only — does NOT delete.
//
// Every bucket of the library is listed as a whole: the objects of an account
// that no longer exists cannot be found through the registry, its rows went
// with the account. An account that this database does not know can also belong
// to another installation that uses the same bucket.
func (j *ReconcileJob) checkS3Orphans(ctx context.Context, r *ReconcileResult) error {
	if j.s3 == nil {
		return nil
	}
	// S3 can be configured for other data alone, without the library buckets.
	// Then a bucket that cannot be listed at all is no failure.
	var inUse bool
	if err := j.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM user_files WHERE storage_backend = 's3')`).Scan(&inUse); err != nil {
		return fmt.Errorf("query s3 records: %w", err)
	}
	var errs []error
	for _, bucket := range DistinctBuckets(j.bucketFn) {
		listed, err := j.checkS3Bucket(ctx, bucket, r)
		if ctx.Err() != nil {
			return errors.Join(append(errs, ctx.Err())...)
		}
		if err != nil && !inUse && listed == 0 {
			slog.Warn("reconcile: S3 bucket without registered files not checked", "bucket", bucket, "error", err)
			err = nil
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("bucket %s not fully checked: %w", bucket, err))
		}
	}
	return errors.Join(errs...)
}

// checkS3Bucket reports the orphans of one bucket and returns the number of
// listed objects. An error ends the check of the bucket; what was found before
// is reported.
func (j *ReconcileJob) checkS3Bucket(ctx context.Context, bucket string, r *ReconcileResult) (listed int, err error) {
	type directory struct {
		prefix        string
		accountExists bool
	}
	directories := map[directory]int{} // without any registered file → objects
	named := map[bool]int{}            // accountExists → directories
	outside, files, unnamed := 0, 0, 0
	page := make([]string, 0, s3OrphanPageSize)
	flush := func() error {
		orphans, err := j.s3Orphans(ctx, page)
		if err != nil {
			return err
		}
		page = page[:0]
		for _, o := range orphans {
			r.OrphanWarnings++
			if !o.accountExists {
				r.UnknownAccounts++
			}
			dir := directory{o.prefix, o.accountExists}
			_, seen := directories[dir]
			switch {
			case o.accountUsesS3 && files < s3OrphanLogLimit:
				files++
				slog.Warn("reconcile: orphan S3 object", "bucket", bucket, "key", o.key)
			case !o.accountUsesS3 && (seen || named[o.accountExists] < s3OrphanLogLimit):
				if !seen {
					named[o.accountExists]++
				}
				directories[dir]++
			default:
				unnamed++
			}
		}
		return nil
	}

	err = j.s3.ListFunc(ctx, "", &BackendOpts{Bucket: bucket}, func(key string) error {
		listed++
		if _, _, ok := userPrefix(key); !ok {
			outside++
			return nil
		}
		page = append(page, key)
		if len(page) < s3OrphanPageSize {
			return nil
		}
		return flush()
	})
	if len(page) < s3OrphanPageSize { // A full page is one whose lookup failed.
		err = errors.Join(err, flush())
	}

	for dir, objects := range directories {
		msg := "reconcile: S3 objects of an account that does not exist"
		if dir.accountExists { // for example after a move to local storage
			msg = "reconcile: S3 objects of an account without registered files in S3"
		}
		slog.Warn(msg, "bucket", bucket, "prefix", dir.prefix, "objects", objects)
	}
	if unnamed > 0 {
		slog.Warn("reconcile: more orphan S3 objects, not named", "bucket", bucket, "objects", unnamed)
	}
	if outside > 0 {
		slog.Info("reconcile: S3 objects outside the library not checked", "bucket", bucket, "objects", outside)
	}
	return listed, err
}

type s3Orphan struct {
	key, prefix                  string
	accountExists, accountUsesS3 bool
}

// s3Orphans returns the keys nothing in the database refers to. Every key
// must have a userPrefix.
func (j *ReconcileJob) s3Orphans(ctx context.Context, keys []string) ([]s3Orphan, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	known, err := j.queryStrings(ctx,
		`SELECT storage_path FROM user_files WHERE storage_backend = 's3' AND storage_path = ANY($1)
		 UNION
		 SELECT storage_path FROM import_queue WHERE storage_backend = 's3' AND storage_path = ANY($1)`,
		registryLookupKeys(keys))
	if err != nil {
		return nil, fmt.Errorf("look up registered files: %w", err)
	}
	keys = s3OrphanKeys(keys, known)

	var activityIDs, userIDs []string
	for _, key := range keys {
		if id, ok := pathOnlySidecarActivity(key); ok {
			activityIDs = append(activityIDs, id)
		}
	}
	sidecars, err := j.pathOnlySidecars(ctx, activityIDs)
	if err != nil {
		return nil, err
	}
	keys = slices.DeleteFunc(keys, func(key string) bool { _, ok := sidecars[key]; return ok })

	for _, key := range keys {
		_, userID, _ := userPrefix(key)
		userIDs = append(userIDs, userID)
	}
	slices.Sort(userIDs)
	userIDs = slices.Compact(userIDs)
	accounts, err := j.queryStrings(ctx, `SELECT id::text FROM users WHERE id = ANY($1::uuid[])`, userIDs)
	if err != nil {
		return nil, fmt.Errorf("look up accounts: %w", err)
	}
	withS3, err := j.queryStrings(ctx, `
		SELECT id::text FROM users u WHERE id = ANY($1::uuid[])
		   AND EXISTS (SELECT 1 FROM user_files WHERE user_id = u.id AND storage_backend = 's3')`, userIDs)
	if err != nil {
		return nil, fmt.Errorf("look up accounts with files in S3: %w", err)
	}

	orphans := make([]s3Orphan, len(keys))
	for i, key := range keys {
		prefix, userID, _ := userPrefix(key)
		_, exists := accounts[userID]
		_, usesS3 := withS3[userID]
		orphans[i] = s3Orphan{key: key, prefix: prefix, accountExists: exists, accountUsesS3: usesS3}
	}
	return orphans, nil
}

// queryStrings returns the text values of a query on a list, none for an
// empty one.
func (j *ReconcileJob) queryStrings(ctx context.Context, sql string, list []string) (map[string]struct{}, error) {
	found := make(map[string]struct{}, len(list))
	if len(list) == 0 {
		return found, nil
	}
	rows, err := j.pool.Query(ctx, sql, list)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		found[s] = struct{}{}
	}
	return found, rows.Err()
}

// userPrefix returns the directory of the account an object key belongs to
// and the account. ok is false for objects that are not library files, such as
// those of another application in the same bucket.
func userPrefix(key string) (prefix, userID string, ok bool) {
	first, rest, found := strings.Cut(key, "/")
	if !found {
		return "", "", false
	}
	if isUUID(first) {
		return first + "/", first, true
	}
	if !slices.Contains(legacyUserRoots, first) && !slices.Contains(moreLegacyRoots, first) {
		return "", "", false
	}
	userID, _, found = strings.Cut(rest, "/")
	if !found || !isUUID(userID) {
		return "", "", false
	}
	return first + "/" + userID + "/", userID, true
}

// isUUID reports whether s is a UUID as the database prints it.
func isUUID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id.String() == s
}

// pathOnlySidecarActivity returns the activity of a key with the layout of
// pathOnlyActivitySidecarPath.
func pathOnlySidecarActivity(key string) (string, bool) {
	userID, name, _ := strings.Cut(key, "/")
	id := strings.TrimSuffix(strings.TrimPrefix(name, "activity-"), ".meta")
	return id, isUUID(id) && key == pathOnlyActivitySidecarPath(userID, id)
}

// pathOnlySidecars returns the sidecar keys of those activities that have no
// file of their own. The sidecar of an activity with a file is next to it.
func (j *ReconcileJob) pathOnlySidecars(ctx context.Context, activityIDs []string) (map[string]struct{}, error) {
	keys := make(map[string]struct{}, len(activityIDs))
	if len(activityIDs) == 0 {
		return keys, nil
	}
	err := forEachPathOnlySidecar(ctx, j.pool, migrateScope{}, activityIDs, func(key string) error {
		keys[key] = struct{}{}
		return nil
	})
	return keys, err
}

// companionBase returns the main-file key a sidecar key belongs to.
func companionBase(key string) (string, bool) {
	for _, suffix := range companionSuffixes {
		if base, ok := strings.CutSuffix(key, suffix); ok && base != "" && !strings.HasSuffix(base, "/") {
			return base, true
		}
	}
	return "", false
}

// registryLookupKeys returns the keys to look up in user_files for a page of
// listed S3 keys: every key plus the main-file key of each sidecar.
func registryLookupKeys(page []string) []string {
	lookup := make([]string, 0, len(page))
	for _, key := range page {
		lookup = append(lookup, key)
		if base, ok := companionBase(key); ok {
			lookup = append(lookup, base)
		}
	}
	return lookup
}

// s3OrphanKeys returns the listed keys that have no registry entry. A sidecar
// counts as registered when its main file is registered; a sidecar whose main
// file is unknown is still reported.
func s3OrphanKeys(page []string, known map[string]struct{}) []string {
	var orphans []string
	for _, key := range page {
		if _, ok := known[key]; ok {
			continue
		}
		if base, ok := companionBase(key); ok {
			if _, ok := known[base]; ok {
				continue
			}
		}
		orphans = append(orphans, key)
	}
	return orphans
}
