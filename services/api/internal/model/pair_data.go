package model

// PairData enthält die Overlap-Daten eines Paares aus fusion_candidates.
// Definiert in model (nicht fusion) um Import-Cycle database↔fusion zu vermeiden.
type PairData struct {
	ActivityIDA string
	ActivityIDB string
	// OverlapPercent is the mutual route coverage min(A→B, B→A) stored in
	// fusion_candidates.overlap_percent.
	OverlapPercent float64
	FieldRichnessA int
	FieldRichnessB int
	TimeDiffSec    float64
}
