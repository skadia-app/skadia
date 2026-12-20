package garmin

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"io"
	"os"

	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

// maxReadJSONBytes caps JSON reads from export directories to prevent OOM (500 MiB).
const maxReadJSONBytes = 500 << 20

// ExportSource is the interface for reading Garmin export data.
type ExportSource interface {
	importutil.ExportSource
	ReadJSON(relativePath string, target any) error
}

// DirSource reads from a directory on disk.
type DirSource struct {
	importutil.DirSource
}

// NewDirSource creates a DirSource rooted at path.
func NewDirSource(path string) *DirSource {
	return &DirSource{DirSource: importutil.NewDirSource(path)}
}

func (s *DirSource) ReadJSON(relativePath string, target any) error {
	f, err := s.OpenContained(relativePath)
	if err != nil {
		return err
	}
	defer f.Close()
	// Reject oversized regular files before allocating their contents. Keep the
	// read limit as well in case an export is still being written.
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() > maxReadJSONBytes {
		return errors.New("file too large")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReadJSONBytes+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > maxReadJSONBytes {
		return errors.New("file too large")
	}
	return json.Unmarshal(data, target)
}

// ExportZIP owns the open file backing an export archive.
type ExportZIP struct {
	*zip.Reader
	file *os.File
}

func (z *ExportZIP) Close() error { return z.file.Close() }

// OpenExportZIP confines the open itself to the export root. A glob may match a symlink.
func OpenExportZIP(src ExportSource, name string) (*ExportZIP, error) {
	file, err := importutil.OpenSourceFile(src, name)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	zr, err := zip.NewReader(file, info.Size())
	if err != nil {
		file.Close()
		return nil, err
	}
	return &ExportZIP{zr, file}, nil
}
