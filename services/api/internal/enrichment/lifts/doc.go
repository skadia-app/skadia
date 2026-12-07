// Package lifts detects lift rides (ski and bike-park lifts) in activity
// streams.
//
// Maintainers check behaviour changes against a curated lift corpus before
// merging. scripts/lift_eval_diff.sh compares the detector in detect.go
// against a baseline ref. Changes to other files in this package, or to the
// production lift path in package enrichment (lift_*.go: OSM snap, OSM-only
// matches, deduplication, candidate storage), need a replay of the corpus
// activities through the full enrichment path instead. The corpus is not
// part of this repository.
package lifts
