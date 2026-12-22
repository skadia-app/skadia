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
func RemoveAbandonedImportDir(parent *os.Root, name string, observed fs.FileInfo) error {
	if parent == nil || observed == nil || !observed.IsDir() || observed.Name() != name || filepath.Base(name) != name || !strings.HasPrefix(name, TempImportDirPrefix) {
		return ErrUploadDirUnavailable
	}
	pinnedParent, err := parent.OpenRoot(".")
	if err != nil {
		return ErrUploadDirUnavailable
	}
	src, err := openDirAt(pinnedParent, name, filepath.Join(parent.Name(), name))
	if err != nil {
		return err
	}
	defer src.Close()
	if err := lockUpload(src.lock); err != nil {
		if errors.Is(err, ErrUploadDirBusy) {
			return ErrUploadDirUnavailable
		}
		return err
	}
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
	if !uploadDirectorySupported {
		return "", ErrImportLockUnavailable
	}
	dir, err := os.MkdirTemp("", userTempDirPrefix(userID)+"*")
	if err != nil {
		return "", fmt.Errorf("create temp dir: %w", err)
	}
	dir = filepath.Join(ResolvedOSTempDir(), filepath.Base(dir))
	src, err := claimCreatedDir(dir)
	if err != nil {
		return "", err
	}
	defer src.Close()
	identity := src.identity()
	if identity == "" {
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
	cleaned, err := cleanImportPath(sourcePath)
	if err != nil {
		return false
	}
	return isLiveUserTempDir(cleaned, userID)
}

func RemoveUserTempImportDir(path, userID string) {
	src, err := OpenImportSource(path, userID, true, nil)
	if err == nil {
		defer src.Close()
		_ = src.RemoveUpload()
	}
}

// RequireExistingDir opens a directory only through its configured authority.
func RequireExistingDir(dir string, allowedDirs []string) error {
	src, err := OpenImportSource(dir, "", false, allowedDirs)
	if err != nil {
		return ErrImportSourceUnavailable
	}
	src.Close()
	return nil
}

// ValidateImportSourcePathForUser accepts an owned direct upload or a path
// lexically inside a configured root (including the root's trusted canonical
// spelling). Request-relative symlinks are resolved only inside that root.
// A configured source never acquires access to the protected upload namespace.
func ValidateImportSourcePathForUser(sourcePath, userID string, allowedDirs []string) (cleaned string, isTemp bool, err error) {
	cleaned, err = cleanImportPath(sourcePath)
	if err != nil {
		return "", false, err
	}
	tmpDir := ResolvedOSTempDir()
	if rel, ok := tempRelativePath(cleaned, tmpDir); ok {
		if rel == "." {
			return "", false, invalidImportPath()
		}
		canonical := filepath.Join(tmpDir, rel)
		if isUnderAnyTempImportDir(canonical, tmpDir) {
			if !isDirectTempImportDir(canonical, tmpDir) {
				return "", false, invalidImportPath()
			}
			if isLiveUserTempDir(canonical, userID) {
				return canonical, true, nil
			}
			return "", false, ErrUploadDirUnavailable
		}
	}
	for _, configured := range allowedDirs {
		base, err := resolveAllowedDir(configured)
		if err != nil {
			continue
		}
		rel, ok := allowedRelativePath(cleaned, configured, base)
		if !ok {
			continue
		}
		candidate := filepath.Join(base, rel)
		if includesProtectedTemp(candidate, tmpDir) {
			return "", false, invalidImportPath()
		}
		parent, err := os.OpenRoot(base)
		if err != nil {
			// Preserve validation of a configured but currently unavailable source;
			// RequireExistingDir reports its availability after the capability gate.
			return filepath.Join(base, rel), false, nil
		}
		resolved, pinned, resolveErr := resolveWithinRoot(parent, base, configured, rel, tmpDir)
		parent.Close()
		if pinned != nil {
			pinned.Close()
		}
		if resolveErr != nil && !errors.Is(resolveErr, fs.ErrNotExist) && !errors.Is(resolveErr, ErrImportSourceUnavailable) {
			return "", false, invalidImportPath()
		}
		canonical := filepath.Join(base, resolved)
		if includesProtectedTemp(canonical, tmpDir) {
			return "", false, invalidImportPath()
		}
		return canonical, false, nil
	}
	return "", false, invalidImportPath()
}

func invalidImportPath() error {
	return fmt.Errorf("source_path is not in an allowed import directory")
}

func relativeWithin(base, path string) (string, bool) {
	rel, err := filepath.Rel(base, path)
	return rel, err == nil && filepath.IsLocal(rel)
}

func allowedRelativePath(path, configured, canonical string) (string, bool) {
	if rel, ok := relativeWithin(filepath.Clean(configured), path); ok {
		return rel, true
	}
	return relativeWithin(canonical, path)
}

func tempRelativePath(path, canonical string) (string, bool) {
	return allowedRelativePath(path, os.TempDir(), canonical)
}

// Resolve and pin every directory component beneath the authorized root.
// Relative symlinks restart from this same root after their target is checked.
// No configured path may enter the upload namespace, including through a link.
func resolveWithinRoot(root *os.Root, base, configured, rel, tmpDir string) (string, *os.Root, error) {
	if !filepath.IsLocal(rel) || isUnderAnyTempImportDir(base, tmpDir) {
		return "", nil, invalidImportPath()
	}
	current, err := root.OpenRoot(".")
	if err != nil {
		return "", nil, err
	}
	defer func() {
		if current != nil {
			current.Close()
		}
	}()
	type component struct {
		name     string
		required bool // A symlink target must exist; an ordinary selection may not yet.
	}
	components := func(path string, required bool) []component {
		var result []component
		for name := range strings.SplitSeq(path, string(filepath.Separator)) {
			if name != "." {
				result = append(result, component{name: name, required: required})
			}
		}
		return result
	}
	pending := components(rel, false)
	resolved := "."
	links := 0
	for len(pending) > 0 {
		part := pending[0]
		pending = pending[1:]
		candidate := filepath.Join(resolved, part.name)
		if isUnderAnyTempImportDir(filepath.Join(base, candidate), tmpDir) {
			return "", nil, invalidImportPath()
		}
		info, err := current.Lstat(part.name)
		if errors.Is(err, fs.ErrNotExist) && !part.required {
			tail := []string{candidate}
			for _, next := range pending {
				tail = append(tail, next.name)
			}
			return filepath.Join(tail...), nil, fs.ErrNotExist
		}
		if err != nil {
			return "", nil, invalidImportPath()
		}
		if info.Mode()&os.ModeSymlink != 0 {
			links++
			if links > 8 {
				return "", nil, invalidImportPath()
			}
			target, err := current.Readlink(part.name)
			if err != nil {
				return "", nil, invalidImportPath()
			}
			target, err = relativeLinkTarget(resolved, target, configured, base)
			if err != nil || isUnderAnyTempImportDir(filepath.Join(base, target), tmpDir) {
				return "", nil, invalidImportPath()
			}
			pending = append(components(target, true), pending...)
			current.Close()
			current, err = root.OpenRoot(".")
			if err != nil {
				return "", nil, err
			}
			resolved = "."
			continue
		}
		if !info.IsDir() {
			if len(pending) == 0 {
				return candidate, nil, ErrImportSourceUnavailable
			}
			return "", nil, invalidImportPath()
		}
		child, err := current.OpenRoot(part.name)
		if err != nil {
			return "", nil, invalidImportPath()
		}
		pinnedInfo, err := child.Stat(".")
		if err != nil || !os.SameFile(info, pinnedInfo) {
			child.Close()
			return "", nil, invalidImportPath()
		}
		current.Close()
		current = child
		resolved = candidate
	}
	if includesProtectedTemp(filepath.Join(base, resolved), tmpDir) {
		return "", nil, invalidImportPath()
	}
	pinned := current
	current = nil
	return resolved, pinned, nil
}

// A general source cannot expose the reserved upload namespace to scanners.
// A disjoint child of the same configured parent remains selectable.
func includesProtectedTemp(selected, tmpDir string) bool {
	_, containsTemp := relativeWithin(selected, tmpDir)
	return containsTemp || isUnderAnyTempImportDir(selected, tmpDir)
}

// Fixed absolute links are translated into this already-authorized root.
// For relative targets, leading parent components refer to the physically
// resolved prefix. Parent components after an unresolved name are ambiguous:
// cleaning them could silently select a different export, so reject them.
func relativeLinkTarget(resolved, target, configured, base string) (string, error) {
	if filepath.IsAbs(target) {
		if hasParentDirSegment(target) {
			return "", invalidImportPath()
		}
		if rel, ok := allowedRelativePath(target, configured, base); ok {
			return rel, nil
		}
		return "", invalidImportPath()
	}
	named := false
	for part := range strings.SplitSeq(target, string(filepath.Separator)) {
		if part == ".." && named {
			return "", invalidImportPath()
		}
		if part != "" && part != "." && part != ".." {
			named = true
		}
	}
	rel := filepath.Join(resolved, target)
	if !filepath.IsLocal(rel) {
		return "", invalidImportPath()
	}
	return rel, nil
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

// cleanImportPath performs no filesystem access before root authorization.
func cleanImportPath(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("source_path is required")
	}
	if hasParentDirSegment(raw) || !filepath.IsAbs(raw) {
		return "", invalidImportPath()
	}
	return filepath.Clean(raw), nil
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

func isLiveUserTempDir(path, userID string) bool {
	if userID == "" {
		return false
	}
	name, _, err := tempDirName(path)
	if err != nil || !strings.HasPrefix(name, userTempDirPrefix(userID)) || len(name) <= len(userTempDirPrefix(userID)) {
		return false
	}
	src, err := openDir(path)
	if err != nil {
		return false
	}
	defer src.Close()
	return src.ownedBy(userID)
}

const ownerMarker = ".skadia-owner"

func (s DirSource) identity() string {
	if s.Root == nil || s.parent == nil || s.name == "" {
		return ""
	}
	info, err := s.Root.Stat(".")
	if err != nil {
		return ""
	}
	current, err := s.parent.Lstat(s.name)
	if err != nil || !os.SameFile(current, info) {
		return ""
	}
	return uploadIdentity(info, s.name)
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

func tempDirName(path string) (name, base string, err error) {
	cleaned, err := cleanImportPath(path)
	if err != nil {
		return "", "", ErrUploadDirUnavailable
	}
	base = ResolvedOSTempDir()
	rel, ok := tempRelativePath(cleaned, base)
	if !ok || filepath.Base(rel) != rel || strings.ContainsAny(rel, "/\\") || rel == "." || !strings.HasPrefix(rel, TempImportDirPrefix) || len(rel) <= len(TempImportDirPrefix) {
		return "", "", ErrUploadDirUnavailable
	}
	return rel, base, nil
}

func openDir(path string) (DirSource, error) {
	name, base, err := tempDirName(path)
	if err != nil {
		return DirSource{}, err
	}
	parent, err := os.OpenRoot(base)
	if err != nil {
		return DirSource{}, ErrUploadDirUnavailable
	}
	return openDirAt(parent, name, filepath.Join(base, name))
}

// openDirAt takes ownership of parent and pins a direct, non-symlink child.
func openDirAt(parent *os.Root, name, displayPath string) (DirSource, error) {
	observed, err := parent.Lstat(name)
	if err != nil || !observed.IsDir() {
		parent.Close()
		return DirSource{}, ErrUploadDirUnavailable
	}
	root, err := parent.OpenRoot(name)
	if err != nil {
		parent.Close()
		return DirSource{}, ErrUploadDirUnavailable
	}
	info, err := root.Stat(".")
	if err != nil || !os.SameFile(observed, info) {
		root.Close()
		parent.Close()
		return DirSource{}, ErrUploadDirUnavailable
	}
	lock, err := root.Open(".")
	if err != nil {
		root.Close()
		parent.Close()
		return DirSource{}, ErrUploadDirUnavailable
	}
	return DirSource{Dir: displayPath, Root: root, lock: lock, parent: parent, name: name}, nil
}

func claimCreatedDir(path string) (DirSource, error) {
	src, err := openDir(path)
	if err != nil {
		return DirSource{}, err
	}
	if err = lockUpload(src.lock); err != nil {
		discardUnpublishedUpload(src, err)
		src.Close()
		// A busy or unverifiable slot is left untouched. A verified fresh empty
		// directory can be rolled back before any path is returned to a caller.
		if errors.Is(err, ErrUploadDirBusy) {
			return DirSource{}, ErrUploadDirUnavailable
		}
		return DirSource{}, err
	}
	return src, nil
}

// Only creation calls this before publishing its newly generated upload path.
// Unsupported locking must not accumulate verified empty upload directories.
// Unknown identity, busy state, and nonempty directories are left untouched.
func discardUnpublishedUpload(src DirSource, lockErr error) {
	if errors.Is(lockErr, ErrUploadDirBusy) || src.identity() == "" {
		return
	}
	_ = removeUploadDirectory(src.parent, src.name)
}

// OpenImportSource pins the validated root for detection, scans and jobs.
// Configured roots are trusted, their descendants may change concurrently.
func OpenImportSource(path, userID string, temp bool, allowed []string) (DirSource, error) {
	cleaned, err := cleanImportPath(path)
	if err != nil {
		return DirSource{}, ErrImportSourceUnavailable
	}
	path = cleaned
	if temp {
		name, _, err := tempDirName(path)
		if err != nil || userID == "" || !strings.HasPrefix(name, userTempDirPrefix(userID)) || len(name) <= len(userTempDirPrefix(userID)) {
			return DirSource{}, ErrUploadDirUnavailable
		}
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
	tmpDir := ResolvedOSTempDir()
	for _, dir := range allowed {
		base, err := resolveAllowedDir(dir)
		if err != nil {
			continue
		}
		rel, ok := allowedRelativePath(path, dir, base)
		if !ok {
			continue
		}
		candidate := filepath.Join(base, rel)
		if includesProtectedTemp(candidate, tmpDir) {
			continue
		}
		parent, err := os.OpenRoot(base)
		if err != nil {
			continue
		}
		resolved, root, err := resolveWithinRoot(parent, base, dir, rel, tmpDir)
		parent.Close()
		if err == nil {
			return DirSource{Dir: filepath.Join(base, resolved), Root: root}, nil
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
	if s.parent != nil {
		s.parent.Close()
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
	// The service owns this generated name and every application cleanup holds
	// the same lock. This is directory-only and nonrecursive, not an atomic
	// inode-conditioned unlink against independent local filesystem changes.
	return removeUploadDirectory(s.parent, s.name)
}
