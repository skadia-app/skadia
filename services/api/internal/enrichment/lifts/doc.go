// Package lifts detects lift rides (ski and bike-park lifts) in activity
// streams.
//
// Behaviour changes are evaluated against a user-supplied lift corpus.
// scripts/lift_eval_diff.sh compares the heuristic sources (detect.go and
// non-test detect_*.go) against a baseline ref. Changes to other files in
// this package, or to the lift path
// in package enrichment (lift_enrich.go: OSM snap, OSM-only matches,
// deduplication, candidate storage), need a replay of the corpus activities
// through the full enrichment path instead.
package lifts
