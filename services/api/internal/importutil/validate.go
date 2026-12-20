package importutil

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// TempImportDirPrefix is the directory name prefix used for temporary upload
// extraction directories created directly under os.TempDir().
const TempImportDirPrefix = "skadia-import-"

// ErrUploadDirUnavailable is returned when a temporary upload directory is
// missing, expired, legacy-formatted, or not owned by the caller.
var ErrUploadDirUnavailable = errors.New("upload is no longer available; please upload the export again")

// ErrUploadDirBusy signals that an existing upload is already in use.
// Callers must verify ownership before exposing this distinction.
var ErrUploadDirBusy = errors.New("upload is currently in use; try again shortly")

// ErrImportLockUnavailable signals that the server cannot coordinate access
// to uploads, for example when the temporary filesystem lacks locking.
var ErrImportLockUnavailable = errors.New("upload directory locking unavailable")

// RemoveAbandonedImportDir skips busy, modified or replaced directories.
// Both the startup and maintenance sweeps must honor active import claims.
func RemoveAbandonedImportDir(path string, observed fs.FileInfo) error {
	if !observed.IsDir() || observed.Name() != filepath.Base(path) || !strings.HasPrefix(observed.Name(), TempImportDirPrefix) {
		return ErrUploadDirUnavailable
	}
	src, err := claimDir(path)
	if err != nil {
		return err
	}
	defer src.Close()
	info, err := src.lock.Stat()
	if err != nil || !os.SameFile(info, observed) || !info.ModTime().Equal(observed.ModTime()) {
		return ErrUploadDirUnavailable
	}
	return src.RemoveUpload()
}

// ErrImportSourceUnavailable is returned when a configured local import source
// directory does not exist or is not a readable directory.
var ErrImportSourceUnavailable = errors.New("import source directory is not available")

// ResolvedOSTempDir returns os.TempDir() cleaned and with symlinks resolved.
func ResolvedOSTempDir() string {
	tmpDir := filepath.Clean(os.TempDir())
	if resolved, err := filepath.EvalSymlinks(tmpDir); err == nil {
		return resolved
	}
	return tmpDir
}

// userTempDirPrefix returns the fixed-length per-user prefix
// "skadia-import-<sha256(userID)>-" used to bind upload temp directories to
// their creating user across API processes sharing a filesystem.
func userTempDirPrefix(userID string) string {
	sum := sha256.Sum256([]byte(userID))
	return TempImportDirPrefix + hex.EncodeToString(sum[:]) + "-"
}

// CreateUserTempImportDir creates a temporary import directory directly under
// os.TempDir() bound to userID and returns its resolved path.
func CreateUserTempImportDir(userID string) (string, error) {
	if userID == "" {
		return "", fmt.Errorf("user_id is required")
	}
	dir, err := os.MkdirTemp("", userTempDirPrefix(userID)+"*")
	if err != nil {
		return "", fmt.Errorf("create temp dir: %w", err)
	}
	dir = filepath.Join(ResolvedOSTempDir(), filepath.Base(dir))
	src, err := claimDir(dir)
	if err != nil {
		_ = os.Remove(dir)
		return "", err
	}
	defer src.Close()
	identity := src.identity()
	if identity == "" {
		_ = os.Remove(dir)
		return "", ErrImportLockUnavailable
	}
	if err = src.Root.WriteFile(ownerMarker, []byte(identity), 0600); err != nil {
		_ = src.RemoveUpload()
		return "", ErrImportLockUnavailable
	}
	return dir, nil
}

// IsUserTempImportDir reports whether sourcePath is a live Skadia-created
// temporary import directory directly inside os.TempDir() that belongs to
// userID.
func IsUserTempImportDir(sourcePath, userID string) bool {
	if userID == "" {
		return false
	}
	resolved, err := resolveImportPath(sourcePath)
	if err != nil {
		return false
	}
	return isLiveUserTempDir(resolved, filepath.Clean(sourcePath), userID, ResolvedOSTempDir())
}

func RemoveUserTempImportDir(path, userID string) {
	src, err := OpenImportSource(path, userID, true, nil)
	if err == nil {
		defer src.Close()
		_ = src.RemoveUpload()
	}
}

// RequireExistingDir checks that dir exists and can be opened as a directory.
func RequireExistingDir(dir string) error {
	if dir == "" {
		return ErrImportSourceUnavailable
	}
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		return ErrImportSourceUnavailable
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ErrImportSourceUnavailable
	}
	_ = root.Close()
	return nil
}

// ValidateImportSourcePathForUser checks that sourcePath is either:
//   - a live temporary import directory created for userID directly under
//     os.TempDir() (returns isTemp=true), or
//   - a path within one of allowedDirs that does not lie inside any temporary
//     import directory (returns isTemp=false).
//
// Relative paths, ".." path segments, dangling symlinks, symlinks escaping the
// permitted root, bare os.TempDir(), missing/legacy upload directories, and
// another user's temp directories are always rejected.
func ValidateImportSourcePathForUser(sourcePath, userID string, allowedDirs []string) (cleaned string, isTemp bool, err error) {
	resolved, err := resolveImportPath(sourcePath)
	if err != nil {
		return "", false, err
	}

	tmpDir := ResolvedOSTempDir()
	// Never allow os.TempDir() itself as an import source so cleanup helpers can
	// never target the system temp root.
	if resolved == tmpDir {
		return "", false, fmt.Errorf("source_path is not in an allowed import directory")
	}

	// Any path at or beneath <tmpDir>/skadia-import-* is exclusively governed by
	// user ownership and never falls through to allowedDirs.
	if isUnderAnyTempImportDir(resolved, tmpDir) {
		rawCleaned := filepath.Clean(sourcePath)
		if isLiveUserTempDir(resolved, rawCleaned, userID, tmpDir) {
			return resolved, true, nil
		}
		// Give a uniform re-upload message for missing, legacy, or non-owned
		// direct upload directories without exposing whether a foreign dir exists.
		if isDirectTempImportDir(resolved, tmpDir) && !isSymlinkPath(rawCleaned) && !isSymlinkPath(resolved) {
			return "", false, ErrUploadDirUnavailable
		}
		return "", false, fmt.Errorf("source_path is not in an allowed import directory")
	}

	within := func(dir string) bool {
		return resolved == dir || strings.HasPrefix(resolved, dir+string(filepath.Separator))
	}
	for _, dir := range allowedDirs {
		if dir == "" {
			continue
		}
		resolvedDir, dirErr := resolveAllowedDir(dir)
		if dirErr != nil {
			continue
		}
		if within(resolvedDir) {
			return resolved, false, nil
		}
	}

	return "", false, fmt.Errorf("source_path is not in an allowed import directory")
}

func hasParentDirSegment(raw string) bool {
	normalized := strings.ReplaceAll(raw, "\\", "/")
	for seg := range strings.SplitSeq(normalized, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

// resolveImportPath validates that raw is non-empty, absolute, contains no ".."
// segments, and resolves symlinks (including resolving the deepest existing
// ancestor when the leaf does not exist yet). Dangling symlinks are rejected.
func resolveImportPath(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("source_path is required")
	}
	if hasParentDirSegment(raw) || !filepath.IsAbs(raw) {
		return "", fmt.Errorf("source_path is not in an allowed import directory")
	}
	cleaned := filepath.Clean(raw)
	return resolveSymlinksOrAncestor(cleaned)
}

func resolveAllowedDir(dir string) (string, error) {
	if dir == "" || !filepath.IsAbs(dir) {
		return "", fmt.Errorf("invalid allowed dir")
	}
	cleaned := filepath.Clean(dir)
	return resolveSymlinksOrAncestor(cleaned)
}

func resolveSymlinksOrAncestor(cleaned string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return resolved, nil
	}

	cur := cleaned
	var tail []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolved, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				return "", fmt.Errorf("source_path is not in an allowed import directory")
			}
			parts := make([]string, 0, 1+len(tail))
			parts = append(parts, resolved)
			parts = append(parts, tail...)
			return filepath.Join(parts...), nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("source_path is not in an allowed import directory")
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return cleaned, nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
	}
}

func isUnderAnyTempImportDir(resolved, tmpDir string) bool {
	sep := string(filepath.Separator)
	if !strings.HasPrefix(resolved, tmpDir+sep) {
		return false
	}
	rel := strings.TrimPrefix(resolved, tmpDir+sep)
	firstSeg, _, _ := strings.Cut(rel, sep)
	return strings.HasPrefix(firstSeg, TempImportDirPrefix)
}

func isDirectTempImportDir(resolved, tmpDir string) bool {
	if filepath.Dir(resolved) != tmpDir {
		return false
	}
	base := filepath.Base(resolved)
	return strings.HasPrefix(base, TempImportDirPrefix) && len(base) > len(TempImportDirPrefix)
}

func isSymlinkPath(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}

func isLiveUserTempDir(resolved, rawCleaned, userID, tmpDir string) bool {
	if userID == "" {
		return false
	}
	if filepath.Dir(resolved) != tmpDir {
		return false
	}
	base := filepath.Base(resolved)
	prefix := userTempDirPrefix(userID)
	if !strings.HasPrefix(base, prefix) || len(base) <= len(prefix) {
		return false
	}
	if strings.ContainsAny(base, "/\\") {
		return false
	}
	// Require a live, non-symlink directory at both the raw and resolved paths.
	fiRaw, err := os.Lstat(rawCleaned)
	if err != nil || !fiRaw.IsDir() {
		return false
	}
	fiResolved, err := os.Lstat(resolved)
	if err != nil || !fiResolved.IsDir() {
		return false
	}
	root, err := os.OpenRoot(resolved)
	if err != nil {
		return false
	}
	defer root.Close()
	return (DirSource{Dir: resolved, Root: root}).ownedBy(userID)
}

const ownerMarker = ".skadia-owner"

func (s DirSource) identity() string {
	info, err := s.Root.Stat(".")
	if err != nil {
		return ""
	}
	current, err := os.Lstat(s.Dir)
	if err != nil || !os.SameFile(current, info) {
		return ""
	}
	return uploadIdentity(info, filepath.Base(s.Dir))
}

func (s DirSource) ownedBy(userID string) bool {
	if userID == "" || !isDirectTempImportDir(s.Dir, ResolvedOSTempDir()) || !strings.HasPrefix(filepath.Base(s.Dir), userTempDirPrefix(userID)) {
		return false
	}
	id := s.identity()
	info, err := s.Root.Lstat(ownerMarker)
	if id == "" || err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(id)) {
		return false
	}
	data, err := s.Root.ReadFile(ownerMarker)
	return err == nil && string(data) == id
}

func openDir(path string) (DirSource, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return DirSource{}, ErrUploadDirUnavailable
	}
	lock, err := root.Open(".")
	if err != nil {
		root.Close()
		return DirSource{}, ErrUploadDirUnavailable
	}
	return DirSource{Dir: path, Root: root, lock: lock}, nil
}

func claimDir(path string) (DirSource, error) {
	src, err := openDir(path)
	if err != nil {
		return DirSource{}, err
	}
	if err = lockUpload(src.lock); err != nil {
		src.Close()
		// Cleanup skips an active directory; creation cannot offer a retry
		// against an upload path it has not returned yet.
		if errors.Is(err, ErrUploadDirBusy) {
			return DirSource{}, ErrUploadDirUnavailable
		}
		return DirSource{}, err
	}
	return src, nil
}

// OpenImportSource pins the validated root for detection, scans and jobs.
// Configured roots are trusted, their descendants may change concurrently.
func OpenImportSource(path, userID string, temp bool, allowed []string) (DirSource, error) {
	if temp {
		src, err := openDir(path)
		if err != nil {
			return DirSource{}, err
		}
		if !src.ownedBy(userID) {
			src.Close()
			return DirSource{}, ErrUploadDirUnavailable
		}
		err = lockUpload(src.lock)
		// Revalidate the pinned directory before returning either its claim or
		// its availability. An ownership change keeps the uniform response.
		if !src.ownedBy(userID) {
			src.Close()
			return DirSource{}, ErrUploadDirUnavailable
		}
		if err != nil {
			src.Close()
			return DirSource{}, err
		}
		return src, nil
	}
	for _, dir := range allowed {
		base, err := resolveAllowedDir(dir)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(base, path)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		parent, err := os.OpenRoot(base)
		if err != nil {
			continue
		}
		root, err := parent.OpenRoot(rel)
		parent.Close()
		if err == nil {
			return DirSource{Dir: path, Root: root}, nil
		}
	}
	return DirSource{}, ErrImportSourceUnavailable
}

func (s DirSource) Close() {
	if s.Root != nil {
		s.Root.Close()
	}
	if s.lock != nil {
		s.lock.Close()
	}
}

// Only recurse through the locked handle. Never recursively delete a
// replacement at the original path after a concurrent rename.
func (s DirSource) RemoveUpload() error {
	if s.lock == nil {
		return nil
	}
	if s.identity() == "" {
		return ErrUploadDirUnavailable
	}
	names, err := s.lock.Readdirnames(-1)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := s.Root.RemoveAll(name); err != nil {
			return err
		}
	}
	if s.identity() == "" {
		return ErrUploadDirUnavailable
	}
	return os.Remove(s.Dir)
}
