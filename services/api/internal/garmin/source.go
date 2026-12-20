package garmin

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync"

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
	probes sync.Map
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
	file   *os.File
	info   os.FileInfo
	probes *sync.Map
	name   string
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
	z := &ExportZIP{Reader: zr, file: file, info: info, name: name, probes: new(sync.Map)}
	if src, ok := src.(interface{ fitProbes() *sync.Map }); ok {
		z.probes = src.fitProbes()
	}
	return z, nil
}

// Cache only classification, never file contents or open archive handles.
// A replacement archive or changed entry must get a fresh probe.
func (s *DirSource) fitProbes() *sync.Map { return &s.probes }

type fitProbe struct {
	info   os.FileInfo
	crc    uint32
	size   uint64
	prefix sync.Once
	mu     sync.Mutex
	kind   uint8
	err    error
}

func (z *ExportZIP) probe(index int) *fitProbe {
	f := z.File[index]
	key := struct {
		name  string
		index int
	}{z.name, index}
	fresh := &fitProbe{info: z.info, crc: f.CRC32, size: f.UncompressedSize64}
	value, _ := z.probes.LoadOrStore(key, fresh)
	p := value.(*fitProbe)
	if !os.SameFile(p.info, z.info) || p.info.Size() != z.info.Size() || !p.info.ModTime().Equal(z.info.ModTime()) || p.crc != f.CRC32 || p.size != f.UncompressedSize64 {
		z.probes.Store(key, fresh)
		p = fresh
	}
	p.prefix.Do(func() { p.kind, p.err = readFITFileTypeFromZipEntry(f) })
	return p
}

// A very late file ID is resolved only on import after ZIP integrity checks.
func (p *fitProbe) classify(data []byte) (uint8, error) {
	if p == nil {
		return peekFITFileType(bytes.NewReader(data))
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if data != nil && p.err == errLateFITID {
		p.kind, p.err = peekFITFileType(bytes.NewReader(data))
		if p.err != nil {
			p.err = errors.New("invalid format")
		}
	}
	return p.kind, p.err
}
