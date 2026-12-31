package handler

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"strings"
	"syscall"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/strava"
)

// maxZIPUploadBytes is the maximum allowed size for an uploaded export ZIP (2 GB).
const maxZIPUploadBytes = 2 << 30

// maxTotalExtractedBytes caps cumulative decompressed bytes across all entries
// in a single ZIP archive to mitigate multi-file zip bombs.
const maxTotalExtractedBytes int64 = 4 << 30

var errInvalidZones = errors.New("privacy zones not recognized")

// extractZipToTempDir reads a ZIP from r (limited to maxZIPUploadBytes),
// extracts it to a newly created temp directory bound to userID and returns
// that directory path. The caller is responsible for removing the directory
// when done.
func extractZipToTempDir(r io.Reader, userID string) (string, error) {
	return extractZipToTempDirWithExtractor(r, userID, extractZipEntry)
}

func extractZipToTempDirWithExtractor(r io.Reader, userID string, extract func(*os.Root, *zip.File, int64) (int64, error)) (string, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxZIPUploadBytes+1))
	if err != nil {
		return "", fmt.Errorf("read upload: %w", err)
	}

	if len(data) > maxZIPUploadBytes {
		return "", importdiag.ErrFileTooLarge
	}
	tmpDir, err := importutil.CreateUserTempImportDir(userID)
	if err != nil {
		return "", err
	}

	source, err := importutil.OpenImportSource(tmpDir, userID, true, nil)
	if err != nil {
		importutil.RemoveUserTempImportDir(tmpDir, userID)
		// The client has not received an upload path to retry yet.
		if errors.Is(err, importutil.ErrUploadDirBusy) {
			return "", importutil.ErrUploadDirUnavailable
		}
		return "", err
	}
	defer source.Close()
	root := source.Root
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		_ = source.RemoveUpload()
		return "", fmt.Errorf("open zip: %w", err)
	}
	var totalExtracted int64
	for i, f := range zr.File {
		normalized := strings.ReplaceAll(f.Name, "\\", "/")
		zone := strings.EqualFold(path.Base(normalized), strava.PrivacyZonesFile)
		if zone && (path.Clean(normalized) != strava.PrivacyZonesFile || !f.Mode().IsRegular()) {
			_ = source.RemoveUpload()
			return "", errInvalidZones
		}
		written, err := extract(root, f, maxTotalExtractedBytes-totalExtracted)
		totalExtracted += written
		if err != nil {
			// Storage exhaustion does not make an otherwise valid zone file invalid.
			if zipStorageUnavailable(err) {
				_ = source.RemoveUpload()
				return "", err
			}
			if zone {
				_ = source.RemoveUpload()
				return "", errInvalidZones
			}
			// Optional corrupt entries must not discard the rest of the export,
			// but entry names that cannot be extracted next to each other do.
			if errors.Is(err, os.ErrExist) || errors.Is(err, syscall.ENAMETOOLONG) ||
				errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.EISDIR) {
				_ = source.RemoveUpload()
				return "", zip.ErrFormat
			}
			if _, local := errors.AsType[*os.PathError](err); local || errors.Is(err, importdiag.ErrFileTooLarge) {
				_ = source.RemoveUpload()
				return "", err
			}
			slog.Warn("skipping unreadable archive entry", "index", i+1)
		}
	}
	return tmpDir, nil
}

// cleanZipEntryPath validates a ZIP entry name and returns a clean relative
// slash-separated path guaranteed not to escape the extraction root.
func cleanZipEntryPath(name string) (string, error) {
	normalized := strings.ReplaceAll(name, "\\", "/")
	if strings.HasPrefix(normalized, "/") {
		return "", zip.ErrInsecurePath
	}
	clean := path.Clean(normalized)
	if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(clean, "/../") {
		return "", zip.ErrInsecurePath
	}
	return clean, nil
}

// extractZipEntry extracts a single zip.File into root with kernel-enforced
// path confinement (os.Root) and symlink/size-budget protection.
func extractZipEntry(root *os.Root, f *zip.File, remainingBudget int64) (int64, error) {
	if f.Mode()&os.ModeSymlink != 0 {
		return 0, zip.ErrInsecurePath
	}

	relPath, err := cleanZipEntryPath(f.Name)
	if err != nil {
		return 0, err
	}

	if f.FileInfo().IsDir() {
		return 0, root.MkdirAll(relPath, 0o755)
	}

	if dir := path.Dir(relPath); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return 0, err
		}
	}

	const maxEntrySize int64 = 500 << 20 // 500 MiB
	limit := min(maxEntrySize, remainingBudget)
	if limit < 0 || f.UncompressedSize64 > uint64(limit) {
		return 0, importdiag.ErrFileTooLarge
	}
	rc, err := f.Open()
	if err != nil {
		return 0, err
	}
	defer rc.Close()

	out, err := root.OpenFile(relPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return 0, err
	}
	// Read through EOF for CRC validation, with a bound even if the
	// declared uncompressed size is incorrect.
	n, err := io.Copy(out, io.LimitReader(rc, limit+1))
	closeErr := out.Close()
	if n > limit || err != nil || closeErr != nil {
		_ = root.Remove(relPath)
	}
	if n > limit {
		return n, importdiag.ErrFileTooLarge
	}
	if err != nil {
		return n, err
	}
	return n, closeErr
}

func zipStorageUnavailable(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) ||
		errors.Is(err, importutil.ErrImportLockUnavailable) || errors.Is(err, importutil.ErrUploadDirUnavailable)
}

func writeZIPProblem(w http.ResponseWriter, path string, err error) {
	if errors.Is(err, errInvalidZones) {
		httputil.WriteProblem(w, 400, "Bad Request", errInvalidZones.Error(), "privacy_zones_invalid", path)
		return
	}
	_, exceeded := errors.AsType[*http.MaxBytesError](err)
	if exceeded || errors.Is(err, importdiag.ErrFileTooLarge) {
		httputil.WriteProblem(w, http.StatusRequestEntityTooLarge, "Payload Too Large", "file too large", "import_file_too_large", path)
		return
	}
	if zipStorageUnavailable(err) {
		writeImportStorageUnavailable(w, path, err)
		return
	}
	if _, local := errors.AsType[*os.PathError](err); local {
		httputil.WriteProblem(w, http.StatusInternalServerError, "Internal Error", importdiag.SafeErrorReason(err), "import_failed", path)
		return
	}
	httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", "invalid archive", "import_invalid_archive", path)
}

// parseUploadedZIP is a helper used by the upload-zip handlers.
// It parses the multipart form, extracts the ZIP to a temp dir bound to userID
// and returns the dir path.
func parseUploadedZIP(w http.ResponseWriter, r *http.Request, userID, path string) (string, bool) {
	httputil.AcceptUpload(w, r)
	r.Body = http.MaxBytesReader(w, r.Body, maxZIPUploadBytes+1<<20)
	defer removeFormFiles(r)
	if err := r.ParseMultipartForm(maxFormMemory); err != nil {
		if httputil.WriteUploadStalled(w, r, err) {
			return "", false
		}
		writeZIPProblem(w, path, err)
		return "", false
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		writeZIPProblem(w, path, err)
		return "", false
	}
	defer file.Close()

	tmpDir, err := extractZipToTempDir(file, userID)
	if err != nil {
		writeZIPProblem(w, path, err)
		return "", false
	}
	return tmpDir, true
}
