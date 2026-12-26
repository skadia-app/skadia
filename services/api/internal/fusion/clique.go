package fusion

import (
	"cmp"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Clique ist eine Gruppe von Aktivitäten, die paarweise einen Overlap ≥ threshold haben.
type Clique []string

// pairKey gibt einen deterministischen Schlüssel für ein Paar zurück (sortiert).
func pairKey(a, b string) string {
	if a <= b {
		return a + "\x00" + b
	}
	return b + "\x00" + a
}

// BuildCliques greedily groups pairs with enough mutual coverage. A recording
// must match every member, and two cliques are never joined. Callers supply
// eligible pairs in canonical order (the smaller activity ID first).
func BuildCliques(pairs []model.PairData, threshold float64) []Clique {
	// Look up coverage in either direction.
	overlapMap := make(map[string]float64, len(pairs))
	for _, p := range pairs {
		overlapMap[pairKey(p.ActivityIDA, p.ActivityIDB)] = p.OverlapPercent
	}

	// The first competing pair wins. Resolve ties independently of row order.
	sorted := slices.Clone(pairs)
	slices.SortFunc(sorted, func(a, b model.PairData) int {
		return cmp.Or(cmp.Compare(b.OverlapPercent, a.OverlapPercent),
			cmp.Compare(a.ActivityIDA, b.ActivityIDA), cmp.Compare(a.ActivityIDB, b.ActivityIDB))
	})

	// Zuordnung: Aktivitäts-ID → Clique-Index
	assignment := make(map[string]int)
	var cliques []Clique

	// overlapWith gibt den Overlap zwischen zwei IDs zurück (0 wenn nicht vorhanden).
	overlapWith := func(a, b string) float64 {
		return overlapMap[pairKey(a, b)]
	}

	// fitsInClique prüft ob candidate mit ALLEN Mitgliedern der Clique Overlap ≥ threshold hat.
	fitsInClique := func(candidate string, cliqueIdx int) bool {
		for _, member := range cliques[cliqueIdx] {
			if member == candidate {
				continue
			}
			if overlapWith(candidate, member) < threshold {
				return false
			}
		}
		return true
	}

	// Visit the strongest pairs first.
	for _, p := range sorted {
		if p.OverlapPercent < threshold {
			break // Liste ist sortiert, alle folgenden liegen darunter
		}

		idxA, inA := assignment[p.ActivityIDA]
		idxB, inB := assignment[p.ActivityIDB]

		switch {
		case inA && inB:
			// Beide bereits zugewiesen
			if idxA != idxB {
				// Verschiedene Cliquen → nicht verschmelzen
				continue
			}
			// Gleiche Clique → nichts zu tun

		case inA && !inB:
			// A hat eine Clique, B noch nicht → B hinzufügen wenn es passt
			if fitsInClique(p.ActivityIDB, idxA) {
				cliques[idxA] = append(cliques[idxA], p.ActivityIDB)
				assignment[p.ActivityIDB] = idxA
			}

		case !inA && inB:
			// B hat eine Clique, A noch nicht → A hinzufügen wenn es passt
			if fitsInClique(p.ActivityIDA, idxB) {
				cliques[idxB] = append(cliques[idxB], p.ActivityIDA)
				assignment[p.ActivityIDA] = idxB
			}

		default:
			// Keines in einer Clique → neue Clique erstellen
			newIdx := len(cliques)
			cliques = append(cliques, Clique{p.ActivityIDA, p.ActivityIDB})
			assignment[p.ActivityIDA] = newIdx
			assignment[p.ActivityIDB] = newIdx
		}
	}

	return cliques
}
