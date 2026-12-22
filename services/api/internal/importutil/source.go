package importutil

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ExportSource is the common base interface for reading export data.
// Platform-specific interfaces (garmin.ExportSource, strava.ExportSource) embed
// this and add their own methods (ReadJSON, ReadCSV, etc.).
type ExportSource interface {
	BaseDir() string
	FindFiles(pattern string) ([]string, error)
	Exists(relativePath string) bool
}

// DirSource reads from a directory on disk.
// Platform-specific sources embed this and add format-specific readers.
type DirSource struct {
	Dir    string
	Root   *os.Root
	lock   *os.File
	parent *os.Root
	name   string
}

// NewDirSource creates a DirSource rooted at path.
func NewDirSource(path string) DirSource {
	return DirSource{Dir: path}
}

func (s DirSource) BaseDir() string { return s.Dir }

// cleanLocalPath validates that rel is a safe relative path strictly within
// the root (non-empty, non-absolute, no ".." traversal segments) and returns
// its cleaned OS-native form.
func cleanLocalPath(rel string) (string, error) {
	if rel == "" {
		return "", fmt.Errorf("relative path is required")
	}
	if hasParentDirSegment(rel) || filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "\\") {
		return "", fmt.Errorf("path outside import root")
	}
	cleaned := filepath.Clean(rel)
	if cleaned == "" || cleaned == "." || !filepath.IsLocal(cleaned) {
		return "", fmt.Errorf("path outside import root")
	}
	return cleaned, nil
}

// cleanRelativeGlobPattern validates that pattern is a safe relative glob
// pattern inside the root and returns it in slash-separated form for io/fs.
func cleanRelativeGlobPattern(pattern string) (string, error) {
	if pattern == "" {
		return "", fmt.Errorf("glob pattern is required")
	}
	slash := strings.ReplaceAll(pattern, "\\", "/")
	if hasParentDirSegment(slash) || filepath.IsAbs(pattern) || strings.HasPrefix(slash, "/") {
		return "", fmt.Errorf("glob pattern outside import root")
	}
	slash = strings.TrimPrefix(slash, "./")
	if slash == "" || slash == "." || !fs.ValidPath(slash) {
		return "", fmt.Errorf("invalid relative glob pattern")
	}
	return slash, nil
}

// OpenContained opens relativePath inside s.Dir via os.Root so traversal and
// symlink escapes are rejected by the OS.
func (s DirSource) OpenContained(relativePath string) (*os.File, error) {
	cleaned, err := cleanLocalPath(relativePath)
	if err != nil {
		return nil, err
	}
	root, err := s.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Open(cleaned)
}

// FindFiles opens s.Dir and evaluates pattern strictly as a relative glob
// inside that root. Directory names containing glob metacharacters are never
// interpreted as glob patterns, and any match outside the root is rejected.
func (s DirSource) FindFiles(pattern string) ([]string, error) {
	slashPattern, err := cleanRelativeGlobPattern(pattern)
	if err != nil {
		return nil, err
	}
	root, err := s.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()

	matches, err := fs.Glob(root.FS(), slashPattern)
	if err != nil {
		return nil, err
	}
	result := make([]string, 0, len(matches))
	for _, m := range matches {
		if !fs.ValidPath(m) {
			continue
		}
		native := filepath.FromSlash(m)
		if !filepath.IsLocal(native) || hasParentDirSegment(native) {
			continue
		}
		result = append(result, native)
	}
	return result, nil
}

func (s DirSource) Exists(relativePath string) bool {
	cleaned, err := cleanLocalPath(relativePath)
	if err != nil {
		return false
	}
	root, err := s.openRoot()
	if err != nil {
		return false
	}
	defer root.Close()
	_, err = root.Stat(cleaned)
	return err == nil
}

func (s DirSource) openRoot() (*os.Root, error) {
	if s.Root != nil {
		return s.Root.OpenRoot(".")
	}
	return os.OpenRoot(s.Dir)
}

func (s DirSource) Lstat(name string) (os.FileInfo, error) {
	rel, err := cleanLocalPath(name)
	if err != nil {
		return nil, err
	}
	root, err := s.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Lstat(rel)
}

func OpenSourceFile(src ExportSource, name string) (*os.File, error) {
	if reader, ok := src.(interface {
		OpenContained(string) (*os.File, error)
	}); ok {
		return reader.OpenContained(name)
	}
	return NewDirSource(src.BaseDir()).OpenContained(name)
}
