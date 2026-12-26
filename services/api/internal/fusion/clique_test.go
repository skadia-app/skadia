package fusion

import (
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TestBuildCliques_ThreeDevices: 3 vollständig verbundene Geräte → 1 Clique mit 3 Mitgliedern
func TestBuildCliques_ThreeDevices(t *testing.T) {
	pairs := []model.PairData{
		{ActivityIDA: "A", ActivityIDB: "B", OverlapPercent: 95.0},
		{ActivityIDA: "B", ActivityIDB: "C", OverlapPercent: 90.0},
		{ActivityIDA: "A", ActivityIDB: "C", OverlapPercent: 88.0},
	}

	cliques := BuildCliques(pairs, 80.0)

	if len(cliques) != 1 {
		t.Fatalf("expected 1 clique, got %d", len(cliques))
	}
	if len(cliques[0]) != 3 {
		t.Fatalf("expected 3 members in clique, got %d: %v", len(cliques[0]), cliques[0])
	}
	for _, id := range []string{"A", "B", "C"} {
		if !slices.Contains(cliques[0], id) {
			t.Errorf("expected %q in clique, but not found: %v", id, cliques[0])
		}
	}
}

// TestBuildCliques_NoTransitiveChaining: A↔B 90%, B↔C 80%, A↔C 15% → A und C dürfen NICHT in derselben Clique sein
func TestBuildCliques_NoTransitiveChaining(t *testing.T) {
	pairs := []model.PairData{
		{ActivityIDA: "A", ActivityIDB: "B", OverlapPercent: 90.0},
		{ActivityIDA: "B", ActivityIDB: "C", OverlapPercent: 80.0},
		{ActivityIDA: "A", ActivityIDB: "C", OverlapPercent: 15.0},
	}

	cliques := BuildCliques(pairs, 70.0)

	// A und C müssen in unterschiedlichen Cliquen sein (oder C komplett ausgelassen)
	for _, cl := range cliques {
		hasA := slices.Contains(cl, "A")
		hasC := slices.Contains(cl, "C")
		if hasA && hasC {
			t.Errorf("A and C must NOT be in the same clique (no transitive chaining), but got: %v", cl)
		}
	}
}

// TestBuildCliques_SixDevices: 6 vollständig verbundene Geräte → 1 Clique mit 6 Mitgliedern
func TestBuildCliques_SixDevices(t *testing.T) {
	ids := []string{"A", "B", "C", "D", "E", "F"}
	var pairs []model.PairData
	for i := range len(ids) {
		for j := i + 1; j < len(ids); j++ {
			pairs = append(pairs, model.PairData{
				ActivityIDA:    ids[i],
				ActivityIDB:    ids[j],
				OverlapPercent: 85.0,
			})
		}
	}

	cliques := BuildCliques(pairs, 80.0)

	if len(cliques) != 1 {
		t.Fatalf("expected 1 clique, got %d: %v", len(cliques), cliques)
	}
	if len(cliques[0]) != 6 {
		t.Fatalf("expected 6 members in clique, got %d: %v", len(cliques[0]), cliques[0])
	}
	for _, id := range ids {
		if !slices.Contains(cliques[0], id) {
			t.Errorf("expected %q in clique, but not found: %v", id, cliques[0])
		}
	}
}

func TestBuildCliques_TiedPairsUseActivityIDs(t *testing.T) {
	ab := model.PairData{ActivityIDA: "A", ActivityIDB: "B", OverlapPercent: 100}
	bc := model.PairData{ActivityIDA: "B", ActivityIDB: "C", OverlapPercent: 100}
	ac := model.PairData{ActivityIDA: "A", ActivityIDB: "C", OverlapPercent: 100}
	for _, pairs := range [][]model.PairData{{bc, ab}, {ab, bc}, {ac, ab}, {ab, ac}} {
		before := slices.Clone(pairs)
		got := BuildCliques(pairs, 75)
		if len(got) != 1 || !slices.Equal(got[0], Clique{"A", "B"}) || !slices.Equal(before, pairs) {
			t.Errorf("BuildCliques(%v) = %v, want only A and B and unchanged input", before, got)
		}
	}
}
