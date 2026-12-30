// services/api/internal/osm/osmium.go
package osm

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/extproc"
	"github.com/skadia-app/skadia/services/api/internal/fileutil"
	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
)

//go:embed osmium_filter.txt
var osmiumFilterExpressions string

var filterGenerator = fmt.Sprintf("skadia-%x", sha256.Sum256([]byte(osmiumFilterExpressions)))

// FilteredCopyStatus reports whether a filtered copy occupies space and
// whether the import can reuse it. A stale copy stays until its replacement
// is complete, so the disk estimate needs both answers.
func FilteredCopyStatus(rawPBF string) (exists, fresh bool) {
	path := FilteredPath(rawPBF)
	filtered, err := os.Stat(path)
	if err != nil || !filtered.Mode().IsRegular() || filtered.Size() == 0 {
		return false, false
	}
	raw, err := os.Stat(rawPBF)
	if err != nil || !raw.Mode().IsRegular() || raw.Size() == 0 || !filtered.ModTime().After(raw.ModTime()) {
		return true, false
	}
	header, err := ReadPBFHeader(path)
	return true, err == nil && header.Generator == filterGenerator
}

// mergedInputPattern names the merged input of an import of several sources
// (os.CreateTemp replaces the "*" with a random number).
const mergedInputPattern = "import-ready-*.osm.pbf"

// OsmiumPreprocess runs osmium tags-filter on each PBF, then merges them.
// Returns the path to the merged+filtered PBF, or "" if osmium is not available (fallback).
// A cached copy must be newer than its source and match the current filter.
// The filter writes to a temporary name and the result is renamed into place
// only after osmium succeeded, so a filter that was stopped or killed never
// leaves a truncated file under the cached name.
//
// cleanup is never nil and removes what the call created for this import
// alone: the merged input of several sources, under a name of its own. A
// single source needs no merge and cleanup removes nothing; the filtered
// copies are a cache and stay.
func OsmiumPreprocess(ctx context.Context, dataDir string, rawPBFs []string, reporter ProgressReporter) (path string, cleanup func(), err error) {
	cleanup = func() {}
	if _, err := exec.LookPath("osmium"); err != nil {
		slog.Warn("osm import: osmium not found, skipping preprocessing")
		return "", cleanup, nil
	}

	reporter.SetPhase("filter")
	reporter.SetProgress(0)

	var filteredPBFs []string
	for i, rawPBF := range rawPBFs {
		if err := ctx.Err(); err != nil {
			return "", cleanup, err
		}

		filteredPBF := FilteredPath(rawPBF)

		if _, fresh := FilteredCopyStatus(rawPBF); fresh {
			slog.Info("osm import: reusing filtered PBF", "path", filepath.Base(filteredPBF))
		} else if err := filterPBF(ctx, rawPBF, filteredPBF); err != nil {
			return "", cleanup, err
		}
		filteredPBFs = append(filteredPBFs, filteredPBF)
		reporter.SetProgress(int64(i + 1))
	}

	if len(filteredPBFs) == 1 {
		return filteredPBFs[0], cleanup, nil
	}

	reporter.SetPhase("merge")
	reporter.SetProgress(0)
	// The merged file gets a name this call creates, so that neither a file
	// someone else put into the directory nor the merge of another running
	// import is overwritten or removed. A killed import leaves it behind.
	file, err := os.CreateTemp(dataDir, mergedInputPattern)
	if err != nil {
		return "", cleanup, fmt.Errorf("osmium merge: create output: %w", err)
	}
	mergedPBF := file.Name()
	removeMerged := func() {
		if _, err := fileutil.RemoveRegular(mergedPBF, filepath.Base(mergedPBF)); err != nil {
			slog.Warn("osm import: removing the merged input failed", "path", mergedPBF, "error", err)
		}
	}
	if err := file.Close(); err != nil {
		removeMerged()
		return "", cleanup, fmt.Errorf("osmium merge: create output: %w", err)
	}
	slog.Info("osm import: merging filtered PBFs", "count", len(filteredPBFs))

	// Sources of different states can hold different versions of an object
	// at their common border; a plain merge keeps both, which the importer
	// refuses. Keep one version per object.
	if err := mergeLatest(ctx, filteredPBFs, mergedPBF, "pbf,compress=lz4"); err != nil {
		removeMerged()
		return "", cleanup, fmt.Errorf("osmium merge: %w", err)
	}

	reporter.SetProgress(1)
	return mergedPBF, removeMerged, nil
}

func filterPBF(ctx context.Context, rawPBF, filteredPBF string) error {
	slog.Info("osm import: filtering PBF", "input", filepath.Base(rawPBF))
	file, err := os.CreateTemp("", "skadia-filter-*.txt")
	if err != nil {
		return fmt.Errorf("osmium: create filter file: %w", err)
	}
	defer os.Remove(file.Name())
	_, writeErr := file.WriteString(osmiumFilterExpressions)
	closeErr := file.Close()
	if writeErr != nil {
		return fmt.Errorf("osmium: write filter file: %w", writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("osmium: close filter file: %w", closeErr)
	}

	tmpPBF := FilteredTempPath(filteredPBF)
	cmd := extproc.Command(ctx, "osmium", "tags-filter", rawPBF,
		"--expressions", file.Name(),
		"--output-header=generator="+filterGenerator,
		"-o", tmpPBF, "--overwrite", "-f", "pbf,compress=lz4",
	)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		os.Remove(tmpPBF)
		return fmt.Errorf("osmium tags-filter %s: %w", filepath.Base(rawPBF), err)
	}
	if err := os.Rename(tmpPBF, filteredPBF); err != nil {
		os.Remove(tmpPBF)
		return fmt.Errorf("osmium tags-filter %s: move result: %w", filepath.Base(rawPBF), err)
	}
	return nil
}

// FilteredPath returns the path of the filtered copy beside its source.
func FilteredPath(rawPBF string) string {
	return strings.TrimSuffix(rawPBF, ".osm.pbf") + "-filtered.osm.pbf"
}

// FilteredTempPath is the name the filter writes to before the result is
// renamed to filteredPBF. The ".tmp" suffix keeps it out of every "*.osm.pbf"
// match; the explicit "-f pbf" tells osmium the format.
func FilteredTempPath(filteredPBF string) string {
	return filteredPBF + ".tmp"
}

// ErrTooOld is returned by PatchPBFFrom when the PBF is more than
// maxPatchDiffs diffs behind the replication server, making incremental
// update impractical; the file must be downloaded again.
var ErrTooOld = fmt.Errorf("PBF too old for incremental update (more than %d diffs behind the replication server)",
	maxPatchDiffs)

// formatSequence converts an integer sequence number to the replication
// server's three-level directory path format, e.g. 4722 → "000/004/722".
func formatSequence(seq int) string {
	a := seq / 1_000_000
	b := (seq / 1_000) % 1_000
	c := seq % 1_000
	return fmt.Sprintf("%03d/%03d/%03d", a, b, c)
}

// ReplicationState is the content of a replication server's state.txt.
type ReplicationState struct {
	Sequence int
	// Timestamp is the time of the newest data in the diff of Sequence; zero
	// when the state file has none.
	Timestamp time.Time
}

// parseReplicationState reads sequenceNumber and timestamp from a state.txt
// body. Values use Java properties escaping ("2026-12-07T20\:21\:56Z").
func parseReplicationState(body []byte) (ReplicationState, error) {
	var st ReplicationState
	found := false
	scanner := bufio.NewScanner(bytes.NewReader(body))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		val = strings.ReplaceAll(strings.TrimSpace(val), `\`, "")
		switch strings.TrimSpace(key) {
		case "sequenceNumber":
			seq, err := strconv.Atoi(val)
			if err != nil {
				return ReplicationState{}, fmt.Errorf("parse sequenceNumber %q: %w", val, err)
			}
			st.Sequence = seq
			found = true
		case "timestamp":
			if ts, err := time.Parse(time.RFC3339, val); err == nil {
				st.Timestamp = ts.UTC()
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return ReplicationState{}, fmt.Errorf("read state.txt: %w", err)
	}
	if !found {
		return ReplicationState{}, fmt.Errorf("sequenceNumber not found in state.txt")
	}
	return st, nil
}

// FetchReplicationState reads state.txt of the replication server at
// replicationURL through client.
func FetchReplicationState(ctx context.Context, client *httpfetch.Client, replicationURL string) (ReplicationState, error) {
	stateURL := strings.TrimRight(replicationURL, "/") + "/state.txt"
	body, err := client.GetMetadata(ctx, stateURL)
	if err != nil {
		return ReplicationState{}, fmt.Errorf("fetch replication state: %w", err)
	}
	st, err := parseReplicationState(body)
	if err != nil {
		return ReplicationState{}, fmt.Errorf("fetch replication state %s: %w", stateURL, err)
	}
	return st, nil
}

// maxPatchDiffs is the largest gap PatchPBFFrom closes with diffs; replication
// servers keep about 90 daily diffs.
const maxPatchDiffs = 90

// PatchResult is the outcome of PatchPBFFrom.
type PatchResult struct {
	// Sequence is the replication sequence the file is at now.
	Sequence int
	// Timestamp is the data time of Sequence from the server's state file;
	// zero when the server sent no timestamp.
	Timestamp time.Time
	// Patched is true when diffs were applied and the file was replaced.
	Patched bool
	// Diffs is the number of diffs applied.
	Diffs int
}

// PatchPBFFrom applies the replication diffs after lastSeq to pbfPath. URL and
// sequence come from the caller (the stored source record), not from the
// file. Diffs are downloaded through client into a temporary directory next
// to pbfPath (same volume as the file). The patched file carries the
// replication base URL, sequence and timestamp in its header, and replaces
// pbfPath by rename.
//
// Returns ErrTooOld when more than maxPatchDiffs diffs are missing. A server
// whose sequence is below lastSeq (a mirror or cache briefly behind) leaves
// the file as it is, reported up to date at lastSeq without timestamp; the
// caller resets the stored sequence when the feed itself changes. On any
// error pbfPath is unchanged.
func PatchPBFFrom(ctx context.Context, client *httpfetch.Client, pbfPath, replicationURL string, lastSeq int) (PatchResult, error) {
	state, err := FetchReplicationState(ctx, client, replicationURL)
	if err != nil {
		return PatchResult{}, fmt.Errorf("patchPBF: %w", err)
	}
	if state.Sequence < lastSeq {
		// Behind the file on the same feed: nothing to apply. Its
		// timestamp belongs to the older state and is not returned.
		slog.Warn("osm patch: replication server is behind the file, keeping the file as it is",
			"server_seq", state.Sequence, "file_seq", lastSeq)
		return PatchResult{Sequence: lastSeq}, nil
	}
	if state.Sequence == lastSeq {
		slog.Info("osm patch: PBF already up to date", "seq", lastSeq)
		return PatchResult{Sequence: lastSeq, Timestamp: state.Timestamp}, nil
	}
	gap := state.Sequence - lastSeq
	if gap > maxPatchDiffs {
		return PatchResult{}, ErrTooOld
	}

	slog.Info("osm patch: applying diffs", "from_seq", lastSeq, "to_seq", state.Sequence, "count", gap)

	dir := filepath.Dir(pbfPath)
	tmpDir, err := os.MkdirTemp(dir, ".osm-patch-*")
	if err != nil {
		return PatchResult{}, fmt.Errorf("patchPBF: create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	base := strings.TrimRight(replicationURL, "/")
	diffPaths := make([]string, 0, gap)
	for seq := lastSeq + 1; seq <= state.Sequence; seq++ {
		if err := ctx.Err(); err != nil {
			return PatchResult{}, err
		}
		diffURL := base + "/" + formatSequence(seq) + ".osc.gz"
		diffPath := filepath.Join(tmpDir, fmt.Sprintf("%09d.osc.gz", seq))
		if err := downloadDiff(ctx, client, diffURL, diffPath); err != nil {
			return PatchResult{}, fmt.Errorf("patchPBF: download diff seq %d: %w (URL: %s — replication server may have purged old diffs)", seq, err, diffURL)
		}
		diffPaths = append(diffPaths, diffPath)
	}

	newPBFPath := filepath.Join(dir, strings.TrimSuffix(filepath.Base(pbfPath), ".osm.pbf")+"-patched.osm.pbf")
	args := []string{"apply-changes",
		pbfPath,
		"-o", newPBFPath,
		"--overwrite",
		"-f", "pbf,compress=lz4",
		"--output-header=osmosis_replication_base_url=" + replicationURL,
		"--output-header=osmosis_replication_sequence_number=" + strconv.Itoa(state.Sequence),
	}
	if !state.Timestamp.IsZero() {
		args = append(args, "--output-header=osmosis_replication_timestamp="+state.Timestamp.Format(time.RFC3339))
	}
	args = append(args, diffPaths...)

	cmd := extproc.Command(ctx, "osmium", args...)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		os.Remove(newPBFPath)
		return PatchResult{}, fmt.Errorf("patchPBF: osmium apply-changes: %w", err)
	}

	// Validate output size: must be at least 50% of original to catch truncation
	origInfo, origErr := os.Stat(pbfPath)
	newInfo, newErr := os.Stat(newPBFPath)
	if newErr != nil {
		return PatchResult{}, fmt.Errorf("patchPBF: stat patched file: %w", newErr)
	}
	if origErr == nil && newInfo.Size() < origInfo.Size()/2 {
		os.Remove(newPBFPath)
		return PatchResult{}, fmt.Errorf("patchPBF: patched file implausibly small (%d bytes, original %d bytes)",
			newInfo.Size(), origInfo.Size())
	}

	if err := os.Rename(newPBFPath, pbfPath); err != nil {
		os.Remove(newPBFPath)
		return PatchResult{}, fmt.Errorf("patchPBF: rename patched PBF: %w", err)
	}

	slog.Info("osm patch: PBF updated", "path", filepath.Base(pbfPath), "new_seq", state.Sequence)
	return PatchResult{Sequence: state.Sequence, Timestamp: state.Timestamp, Patched: true, Diffs: gap}, nil
}

func downloadDiff(ctx context.Context, client *httpfetch.Client, diffURL, diffPath string) error {
	f, err := os.Create(diffPath)
	if err != nil {
		return err
	}
	_, dlErr := client.Download(ctx, diffURL, f, nil)
	closeErr := f.Close()
	if dlErr != nil {
		return dlErr
	}
	return closeErr
}
