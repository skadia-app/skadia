package dataimport

import (
	"archive/zip"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// attachmentResolver is scoped to an import phase and its user_files index.
// Source.OpenFile retains its public files/ contract. Only indexed attachments
// can select the exact layout emitted by older native exports.
type attachmentResolver struct {
	source       Source
	entries      map[string][]*zip.File
	root         *os.Root
	registered   map[string]int
	identified   map[string]int
	failed       map[string]bool
	sourceUserID string
	claims       map[string]map[string]bool
}

func newAttachmentResolver(source Source, records map[string]userFileRecord) (*attachmentResolver, error) {
	if err := validateAttachmentMetadata(source); err != nil {
		return nil, err
	}
	manifest, err := source.Manifest()
	if err != nil {
		return nil, err
	}
	r := &attachmentResolver{source: source, registered: make(map[string]int), identified: make(map[string]int), failed: make(map[string]bool), sourceUserID: manifest.UserID, claims: make(map[string]map[string]bool)}
	for key, rec := range records {
		owner := rec.ID
		if owner == "" {
			owner = key
		}
		claim := func(name string) {
			if r.claims[name] == nil {
				r.claims[name] = make(map[string]bool)
			}
			r.claims[name][owner] = true
		}
		claimWithCompanion := func(name string) {
			claim(name)
			if rec.HasSidecar {
				claim(name + ".meta")
			}
		}

		if name, err := shadowfs.ExportAttachmentPath(rec.ID, rec.FileType, rec.FileName, rec.Status); err == nil {
			claimWithCompanion(name)
			r.identified[name]++
			if rec.HasSidecar {
				r.identified[name+".meta"]++
			}
		}
		if name, ok := attachmentLogicalPath(rec); ok {
			claimWithCompanion(name)
			if legacyAttachmentType(rec.FileType) {
				claimWithCompanion(strings.TrimPrefix(name, "files/"))
			}
			r.registered[name]++
			if rec.HasSidecar {
				r.registered[name+".meta"]++
			}
		}
		if name, ok := r.storedAttachmentPath(rec); ok {
			claimWithCompanion(name)
		}
	}
	for _, name := range manifest.FailedFiles {
		r.failed[name] = true
	}
	add := func(files []*zip.File) {
		if r.entries == nil {
			r.entries = make(map[string][]*zip.File)
		}
		for _, file := range files {
			r.entries[file.Name] = append(r.entries[file.Name], file)
		}
	}
	switch s := source.(type) {
	case *ZipSource:
		add(s.zr.File)
	case *ArtifactZipSource:
		add(s.zr.File)
	case *MultiPartSource:
		r.entries = make(map[string][]*zip.File)
		for _, part := range s.parts {
			add(part.zr.File)
		}
	case *ArtifactMultiPartSource:
		r.entries = make(map[string][]*zip.File)
		for _, part := range s.parts {
			add(part.zr.File)
		}
	case *DirSource:
		r.root, err = os.OpenRoot(s.root)
		if err != nil {
			return nil, err
		}
	}
	return r, nil
}

func (r *attachmentResolver) Close() error {
	if r.root != nil {
		return r.root.Close()
	}
	return nil
}

func attachmentLogicalPath(rec userFileRecord) (string, bool) {
	name, err := shadowfs.LegacyExportAttachmentPath(rec.FileType, rec.FileName, rec.Status)
	return name, err == nil
}

func attachmentComponent(s string) bool {
	return s != "" && s != "." && !strings.Contains(s, "..") && !strings.ContainsAny(s, "/\\\x00")
}

var legacyAttachmentTypes = [...]string{"activity", "media", "document", "health", "route", "report", "edit", "chat", "original"}

func legacyAttachmentType(fileType string) bool {
	return slices.Contains(legacyAttachmentTypes[:], fileType)
}

// Open returns the selected physical path as well as its reader. Companions
// must use that same path/layout; their ZIP part may differ at a part boundary.
func (r *attachmentResolver) Open(rec userFileRecord) (io.ReadCloser, string, error) {
	logical, ok := attachmentLogicalPath(rec)
	if !ok {
		return nil, "", fmt.Errorf("dataimport: invalid attachment identity")
	}
	if identified, err := shadowfs.ExportAttachmentPath(rec.ID, rec.FileType, rec.FileName, rec.Status); err == nil {
		if r.identified[identified] != 1 || len(r.claims[identified]) != 1 {
			return nil, "", fmt.Errorf("dataimport: ambiguous attachment identity")
		}
		rc, err := r.openExact(identified)
		if err == nil {
			return rc, identified, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, "", err
		}
	}
	rc, err := r.openRegistered(logical, r.registered[logical])
	if err == nil {
		return rc, logical, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, "", err
	}
	if legacyAttachmentType(rec.FileType) && (rec.Status == "active" || rec.Status == "archived") && (r.entries != nil || r.root != nil) {
		legacy := strings.TrimPrefix(logical, "files/")
		rc, err = r.openRegistered(legacy, r.registered[logical])
		if err == nil {
			return rc, legacy, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, "", err
		}
	}
	if stored, ok := r.storedAttachmentPath(rec); ok {
		rc, err = r.openRegistered(stored, 1)
		return rc, stored, err
	}
	return nil, "", err
}

// A legacy filesystem export copied the source account's physical subtree.
// Only a fully declared local registry path can identify that older layout.
func (r *attachmentResolver) storedAttachmentPath(rec userFileRecord) (string, bool) {
	if _, err := uuid.Parse(rec.ID); err != nil {
		return "", false
	}
	source, err := uuid.Parse(r.sourceUserID)
	if err != nil || rec.StorageBackend != "local" || !legacyAttachmentType(rec.FileType) {
		return "", false
	}
	owner, err := uuid.Parse(rec.UserID)
	if err != nil || owner != source || rec.FileHash == nil {
		return "", false
	}
	hash, err := hex.DecodeString(*rec.FileHash)
	if err != nil || len(hash) != 32 {
		return "", false
	}
	parts := strings.Split(rec.StoragePath, "/")
	if len(parts) < 3 || parts[0] != source.String() {
		return "", false
	}
	for _, component := range parts {
		if !attachmentComponent(component) {
			return "", false
		}
	}
	relative := strings.Join(parts[1:], "/")
	typeDir := shadowfs.DirForType(rec.FileType)
	if typeDir == "other" || !strings.HasPrefix(relative, typeDir+"/") {
		return "", false
	}
	for component := range strings.SplitSeq(strings.TrimPrefix(relative, typeDir+"/"), "/") {
		if component == "_edits" || component == "_thumbs" || component == "_previews" || component == "_cache" {
			return "", false
		}
	}
	archived := slices.Contains(parts[1:len(parts)-1], "_archive")
	if (rec.Status != "active" && rec.Status != "archived") || archived != (rec.Status == "archived") {
		return "", false
	}
	return "files/" + relative, true
}

func (r *attachmentResolver) openRegistered(name string, count int) (io.ReadCloser, error) {
	rc, err := r.openExact(name)
	if err != nil {
		return nil, err
	}
	if count != 1 || len(r.claims[name]) != 1 {
		rc.Close()
		return nil, fmt.Errorf("dataimport: ambiguous attachment identity")
	}
	return rc, nil
}

func (r *attachmentResolver) openCompanion(rec userFileRecord, selected string) (io.ReadCloser, error) {
	if !rec.HasSidecar {
		return nil, fmt.Errorf("dataimport: undeclared companion")
	}
	if identified, err := shadowfs.ExportAttachmentPath(rec.ID, rec.FileType, rec.FileName, rec.Status); err == nil && selected == identified+".meta" {
		if r.identified[selected] != 1 || len(r.claims[selected]) != 1 {
			return nil, fmt.Errorf("dataimport: ambiguous companion identity")
		}
		return r.openExact(selected)
	}
	if stored, ok := r.storedAttachmentPath(rec); ok && selected == stored+".meta" {
		return r.openRegistered(selected, 1)
	}
	logical, ok := attachmentLogicalPath(rec)
	if !ok || r.registered[logical+".meta"] != 1 || len(r.claims[selected]) != 1 {
		return nil, fmt.Errorf("dataimport: ambiguous companion identity")
	}
	if selected != logical+".meta" && selected != strings.TrimPrefix(logical, "files/")+".meta" {
		return nil, fmt.Errorf("dataimport: invalid companion identity")
	}
	return r.openExact(selected)
}

func (r *attachmentResolver) openExact(name string) (io.ReadCloser, error) {
	if r.failed[name] {
		return nil, fmt.Errorf("dataimport: attachment is marked incomplete in the export")
	}
	if r.entries != nil {
		files := r.entries[name]
		if len(files) == 0 {
			return nil, fs.ErrNotExist
		}
		if len(files) != 1 {
			return nil, fmt.Errorf("dataimport: ambiguous attachment entry")
		}
		file := files[0]
		if !file.Mode().IsRegular() {
			return nil, fmt.Errorf("dataimport: attachment is not a regular file")
		}
		return file.Open()
	}
	if r.root != nil {
		return openRegularAttachment(r.root, name)
	}
	// Custom sources retain only their existing logical-path contract.
	return r.source.OpenFile(name)
}

// Keep the directory traversal pinned to the opened export root. Each path
// component is checked without following links and compared after opening.
func openRegularAttachment(root *os.Root, name string) (io.ReadCloser, error) {
	parts := strings.Split(name, "/")
	current := root
	for _, component := range parts[:len(parts)-1] {
		if !attachmentComponent(component) {
			return nil, fs.ErrInvalid
		}
		before, err := current.Lstat(component)
		if err != nil {
			return nil, err
		}
		if !before.IsDir() || before.Mode()&fs.ModeSymlink != 0 {
			return nil, fs.ErrInvalid
		}
		next, err := current.OpenRoot(component)
		if err != nil {
			return nil, err
		}
		defer next.Close()
		after, err := next.Stat(".")
		if err != nil {
			return nil, err
		}
		if !os.SameFile(before, after) {
			return nil, fs.ErrInvalid
		}
		current = next
	}
	base := parts[len(parts)-1]
	if !attachmentComponent(base) {
		return nil, fs.ErrInvalid
	}
	before, err := current.Lstat(base)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fs.ErrInvalid
	}
	file, err := current.Open(base)
	if err != nil {
		return nil, err
	}
	after, err := file.Stat()
	if err != nil || !os.SameFile(before, after) {
		file.Close()
		if err != nil {
			return nil, err
		}
		return nil, fs.ErrInvalid
	}
	return file, nil
}

// Metadata identity must not depend on which duplicate ZIP entry was indexed
// last. For multipart exports only the metadata part supplies user_files.
func validateAttachmentMetadata(source Source) error {
	var entries []*zip.File
	single := false
	switch s := source.(type) {
	case *ZipSource:
		entries, single = s.zr.File, true
	case *ArtifactZipSource:
		entries, single = s.zr.File, true
	case *MultiPartSource:
		entries = s.meta.zr.File
	case *ArtifactMultiPartSource:
		entries = s.meta.zr.File
	}
	counts := make(map[string]int)
	for _, entry := range entries {
		if entry.Name != "data/user_files.json" && (!single || entry.Name != "manifest.json") {
			continue
		}
		counts[entry.Name]++
		if !entry.Mode().IsRegular() {
			return fmt.Errorf("dataimport: attachment metadata is not a regular file")
		}
		if counts[entry.Name] > 1 {
			return fmt.Errorf("dataimport: duplicate attachment metadata entry")
		}
	}
	if single && counts["manifest.json"] != 1 {
		return fmt.Errorf("dataimport: missing export manifest")
	}
	return nil
}
