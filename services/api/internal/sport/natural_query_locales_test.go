package sport

import (
	"reflect"
	"sort"
	"testing"
	"unicode/utf8"
)

// legacyNaturalSportTerms rebuilds the term list as it was before localized
// names were added: German names, keys and source aliases only.
func legacyNaturalSportTerms() []naturalSportTerm {
	seen := map[string]bool{}
	var terms []naturalSportTerm
	add := func(raw string, tuple Tuple, patch ModifierPatch, alias bool) {
		term := normalizeSportSearchText(raw)
		if term == "" || seen[term] {
			return
		}
		seen[term] = true
		terms = append(terms, naturalSportTerm{term: term, tuple: tuple, patch: patch, aliasMatched: alias})
	}
	for _, def := range generatedSportDefs {
		tuple := Tuple{SportType: def.SportType}
		add(def.SportType, tuple, ModifierPatch{}, false)
		add(def.LabelDE, tuple, ModifierPatch{}, false)
		add(def.AutoTitleDE, tuple, ModifierPatch{}, false)
		for _, subType := range def.SubTypeOrder {
			st := def.SubTypes[subType]
			subTuple := Tuple{SportType: def.SportType, SubType: st.SubType}
			add(st.SubType, subTuple, ModifierPatch{}, false)
			add(st.LabelDE, subTuple, ModifierPatch{}, false)
			add(st.DetailDE, subTuple, ModifierPatch{}, false)
			add(st.AutoTitleDE, subTuple, ModifierPatch{}, false)
		}
	}
	for _, aliases := range generatedSourceAliases {
		for _, alias := range aliases {
			add(alias.RawSport, alias.Tuple, alias.Patch, true)
			if alias.RawSub != "" {
				add(alias.RawSub, alias.Tuple, alias.Patch, true)
				add(alias.RawSport+" "+alias.RawSub, alias.Tuple, alias.Patch, true)
			}
		}
	}
	sort.SliceStable(terms, func(i, j int) bool {
		return utf8.RuneCountInString(terms[i].term) > utf8.RuneCountInString(terms[j].term)
	})
	return terms
}

func TestNaturalSportQueryGermanResultsUnchangedByLocalizedTerms(t *testing.T) {
	legacy := legacyNaturalSportTerms()
	resolveLegacy := func(query string) (NaturalSportMatch, bool) {
		q := normalizeSportSearchText(query)
		for _, term := range legacy {
			if containsSportSearchTerm(q, term.term) {
				return NaturalSportMatch{Query: query, MatchedTerm: term.term, Tuple: term.tuple, Patch: term.patch, AliasMatched: term.aliasMatched}, true
			}
		}
		return NaturalSportMatch{}, false
	}

	var queries []string
	for _, term := range legacy {
		queries = append(queries, term.term, "meine "+term.term+" am Sonntag")
	}
	for _, query := range queries {
		want, wantOK := resolveLegacy(query)
		got, gotOK := ResolveNaturalSportQuery(query)
		if gotOK != wantOK || !reflect.DeepEqual(got, want) {
			t.Fatalf("query %q: got %+v/%v, legacy %+v/%v", query, got, gotOK, want, wantOK)
		}
	}
}

func TestNaturalSportQueryResolvesLocalizedNames(t *testing.T) {
	cases := []struct {
		query string
		want  Tuple
	}{
		{"Cycling", Tuple{SportType: "cycling"}},
		{"Ride", Tuple{SportType: "cycling"}},
		{"Running", Tuple{SportType: "running"}},
		{"Hiking", Tuple{SportType: "hiking"}},
		{"Vélo", Tuple{SportType: "cycling"}},
		{"Course à pied", Tuple{SportType: "running"}},
		{"Randonnée", Tuple{SportType: "hiking"}},
		{"Natation", Tuple{SportType: "swimming"}},
		{"Ciclismo", Tuple{SportType: "cycling"}},
		{"Corsa", Tuple{SportType: "running"}},
		{"Escursionismo", Tuple{SportType: "hiking"}},
		{"Nuoto", Tuple{SportType: "swimming"}},
		{"Senderismo", Tuple{SportType: "hiking"}},
		{"Carrera", Tuple{SportType: "running"}},
		{"Natación", Tuple{SportType: "swimming"}},
	}
	for _, tc := range cases {
		got, ok := ResolveNaturalSportQuery(tc.query)
		if !ok || got.Tuple != tc.want {
			t.Errorf("query %q: got %+v ok=%v, want %+v", tc.query, got.Tuple, ok, tc.want)
		}
	}
}

func TestLocalizedSportTermsAreUnambiguous(t *testing.T) {
	naturalSportOnce.Do(buildNaturalSportTerms)
	seen := map[string]Tuple{}
	for _, term := range naturalSportTerms {
		if prev, ok := seen[term.term]; ok {
			t.Fatalf("duplicate term %q for %+v and %+v", term.term, prev, term.tuple)
		}
		seen[term.term] = term.tuple
	}
}
