// services/api/internal/osm/osmium.go
package osm

import (
	"bufio"
	"bytes"
	"context"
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
	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
)

//go:embed osmium_filter.txt
var osmiumFilterExpressions string

// OsmiumPreprocess runs osmium tags-filter on each PBF, then merges them.
// Returns the path to the merged+filtered PBF, or "" if osmium is not available (fallback).
// Filtered PBFs are cached alongside raw PBFs — re-filtering is skipped if newer.
func OsmiumPreprocess(ctx context.Context, dataDir string, rawPBFs []string, reporter ProgressReporter) (string, error) {
	if _, err := exec.LookPath("osmium"); err != nil {
		slog.Warn("osm import: osmium not found, skipping preprocessing")
		return "", nil
	}

	filterFile := filepath.Join(dataDir, "skadia-filter.txt")
	if err := os.WriteFile(filterFile, []byte(osmiumFilterExpressions), 0644); err != nil {
		return "", fmt.Errorf("osmium: write filter file: %w", err)
	}

	reporter.SetPhase("filter")
	reporter.SetProgress(0)

	var filteredPBFs []string
	for i, rawPBF := range rawPBFs {
		if err := ctx.Err(); err != nil {
			return "", err
		}

		filteredPBF := strings.TrimSuffix(rawPBF, ".osm.pbf") + "-filtered.osm.pbf"

		rawInfo, _ := os.Stat(rawPBF)
		filtInfo, filtErr := os.Stat(filteredPBF)
		if filtErr == nil && rawInfo != nil && filtInfo.ModTime().After(rawInfo.ModTime()) {
			slog.Info("osm import: reusing filtered PBF", "path", filepath.Base(filteredPBF))
			filteredPBFs = append(filteredPBFs, filteredPBF)
			reporter.SetProgress(int64(i + 1))
			continue
		}

		slog.Info("osm import: filtering PBF", "input", filepath.Base(rawPBF))
		cmd := extproc.Command(ctx, "osmium", "tags-filter",
			rawPBF,
			"--expressions", filterFile,
			"-o", filteredPBF,
			"--overwrite",
			"-f", "pbf,compress=lz4",
		)
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("osmium tags-filter %s: %w", filepath.Base(rawPBF), err)
		}

		filteredPBFs = append(filteredPBFs, filteredPBF)
		reporter.SetProgress(int64(i + 1))
	}

	if len(filteredPBFs) == 1 {
		return filteredPBFs[0], nil
	}

	reporter.SetPhase("merge")
	reporter.SetProgress(0)
	mergedPBF := filepath.Join(dataDir, "import-ready.osm.pbf")
	slog.Info("osm import: merging filtered PBFs", "count", len(filteredPBFs))

	args := []string{"merge"}
	args = append(args, filteredPBFs...)
	args = append(args, "-o", mergedPBF, "--overwrite", "-f", "pbf,compress=lz4")

	cmd := extproc.Command(ctx, "osmium", args...)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("osmium merge: %w", err)
	}

	reporter.SetProgress(1)
	return mergedPBF, nil
}

// CleanupMergedPBF removes the ephemeral merged PBF after import.
func CleanupMergedPBF(dataDir string) {
	os.Remove(filepath.Join(dataDir, "import-ready.osm.pbf"))
}

// ErrTooOld is returned by PatchPBF when the PBF is more than 90 diffs behind
// the replication server, making incremental update impractical.
var ErrTooOld = fmt.Errorf("PBF too old for incremental update (>90 days)")

// extractReplicationInfo reads the replication base URL and sequence number
// from a PBF file's header using osmium fileinfo.
// Returns empty url and seq=0 (no error) if the PBF has no replication info.
func extractReplicationInfo(pbfPath string) (url string, seq int, err error) {
	cmd := exec.Command("osmium", "fileinfo", "-e", "-g",
		"header.option.osmosis_replication_base_url", pbfPath)
	out, cmdErr := cmd.Output()
	if cmdErr != nil {
		return "", 0, nil // PBF without replication info — not an error
	}
	url = strings.TrimSpace(string(out))

	cmd = exec.Command("osmium", "fileinfo", "-e", "-g",
		"header.option.osmosis_replication_sequence_number", pbfPath)
	out, cmdErr = cmd.Output()
	if cmdErr != nil {
		return url, 0, nil
	}
	seq, _ = strconv.Atoi(strings.TrimSpace(string(out)))
	return url, seq, nil
}

// ExtractReplicationTimestamp reads the OSM data date from a PBF header.
// Returns nil (no error) if the timestamp is absent or unparseable.
func ExtractReplicationTimestamp(pbfPath string) (*time.Time, error) {
	cmd := exec.Command("osmium", "fileinfo", "-e", "-g",
		"header.option.osmosis_replication_timestamp", pbfPath)
	out, err := cmd.Output()
	if err != nil {
		return nil, nil
	}
	ts := strings.TrimSpace(string(out))
	if ts == "" {
		return nil, nil
	}
	t, parseErr := time.Parse(time.RFC3339, ts)
	if parseErr != nil {
		t, parseErr = time.Parse("2006-01-02T15:04:05Z", ts)
		if parseErr != nil {
			return nil, nil
		}
	}
	return &t, nil
}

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
	// zero when unknown (the file was already current and the server sent no
	// timestamp).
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
// Returns ErrTooOld when more than 90 diffs are missing. On any error pbfPath
// is unchanged.
func PatchPBFFrom(ctx context.Context, client *httpfetch.Client, pbfPath, replicationURL string, lastSeq int) (PatchResult, error) {
	state, err := FetchReplicationState(ctx, client, replicationURL)
	if err != nil {
		return PatchResult{}, fmt.Errorf("patchPBF: %w", err)
	}
	if state.Sequence <= lastSeq {
		slog.Info("osm patch: PBF already up to date", "seq", lastSeq)
		res := PatchResult{Sequence: lastSeq}
		if state.Sequence == lastSeq {
			res.Timestamp = state.Timestamp
		}
		return res, nil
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

// PatchPBF applies incremental OSM diffs (.osc.gz) to pbfPath, bringing it
// up to date with the replication server at replicationURL.
//
// lastSeq is the sequence number already embedded in the PBF header.
// Returns the new sequence number on success.
// Returns ErrTooOld if the gap exceeds 90 diffs (replication servers typically
// keep ~90 days of daily diffs).
//
// Deprecated: wrapper for the legacy update path; use PatchPBFFrom with the
// shared download client. Only the host of replicationURL is allowed.
func PatchPBF(ctx context.Context, pbfPath, replicationURL string, lastSeq int) (int, error) {
	client := httpfetch.New(httpfetch.Options{AllowedHosts: []string{httpfetch.HostOf(replicationURL)}})
	res, err := PatchPBFFrom(ctx, client, pbfPath, replicationURL, lastSeq)
	if err != nil {
		return 0, err
	}
	return res.Sequence, nil
}
