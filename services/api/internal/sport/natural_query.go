package sport

import (
	"sort"
	"strings"
	"sync"
	"unicode"
)

type NaturalSportMatch struct {
	Query        string
	MatchedTerm  string
	Tuple        Tuple
	Patch        ModifierPatch
	AliasMatched bool
}

var (
	naturalSportOnce  sync.Once
	naturalSportTerms []naturalSportTerm
)

type naturalSportTerm struct {
	term         string
	tuple        Tuple
	patch        ModifierPatch
	aliasMatched bool
}

func ResolveNaturalSportQuery(query string) (NaturalSportMatch, bool) {
	normalizedQuery := normalizeSportSearchText(query)
	if normalizedQuery == "" {
		return NaturalSportMatch{}, false
	}
	naturalSportOnce.Do(buildNaturalSportTerms)
	for _, term := range naturalSportTerms {
		if containsSportSearchTerm(normalizedQuery, term.term) {
			return NaturalSportMatch{
				Query:        query,
				MatchedTerm:  term.term,
				Tuple:        term.tuple,
				Patch:        term.patch,
				AliasMatched: term.aliasMatched,
			}, true
		}
	}
	return NaturalSportMatch{}, false
}

func QueryContainsKnownSport(query string) bool {
	_, ok := ResolveNaturalSportQuery(query)
	return ok
}

func buildNaturalSportTerms() {
	seen := map[string]bool{}
	add := func(raw string, tuple Tuple, patch ModifierPatch, aliasMatched bool) {
		term := normalizeSportSearchText(raw)
		if term == "" || seen[term] {
			return
		}
		seen[term] = true
		naturalSportTerms = append(naturalSportTerms, naturalSportTerm{
			term:         term,
			tuple:        tuple,
			patch:        patch,
			aliasMatched: aliasMatched,
		})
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
	addLocalizedSportTerms(add, seen)

	sortNaturalSportTerms()
}

// addLocalizedSportTerms feeds the per-locale labels, auto titles and details
// of sports and sub-types. It runs after every older term was added so that
// existing matches keep their precedence. A localized term shared by several
// tuples (for example a generic "indoor" sub-type label) is ambiguous and is
// skipped rather than resolved to an arbitrary tuple.
func addLocalizedSportTerms(add func(string, Tuple, ModifierPatch, bool), seen map[string]bool) {
	locales := generatedSportLocales()
	owners := map[string]map[Tuple]bool{}
	type candidate struct {
		raw   string
		term  string
		tuple Tuple
	}
	var candidates []candidate
	collect := func(tuple Tuple, texts ...map[string]string) {
		for _, locale := range locales {
			for _, texts := range texts {
				raw := texts[locale]
				term := normalizeSportSearchText(raw)
				if term == "" || seen[term] {
					continue
				}
				if owners[term] == nil {
					owners[term] = map[Tuple]bool{}
				}
				owners[term][tuple] = true
				candidates = append(candidates, candidate{raw: raw, term: term, tuple: tuple})
			}
		}
	}
	for _, def := range generatedSportDefs {
		collect(Tuple{SportType: def.SportType}, def.Labels, def.AutoTitles)
		for _, subType := range def.SubTypeOrder {
			st := def.SubTypes[subType]
			collect(Tuple{SportType: def.SportType, SubType: st.SubType}, st.Labels, st.Details, st.AutoTitles)
		}
	}
	for _, c := range candidates {
		if winner, ok := unambiguousOwner(owners[c.term]); ok && winner == c.tuple {
			add(c.raw, c.tuple, ModifierPatch{}, false)
		}
	}
}

// unambiguousOwner picks the tuple a localized term resolves to. A single
// owner wins; when a sport and some of its own sub-types share a term (a
// default sub-type titled like its sport), the sport-level tuple wins, matching
// the German precedence. Terms shared across different sports have no owner.
func unambiguousOwner(owners map[Tuple]bool) (Tuple, bool) {
	var sportLevel Tuple
	hasSportLevel := false
	sportType := ""
	for tuple := range owners {
		if sportType == "" {
			sportType = tuple.SportType
		}
		if tuple.SportType != sportType {
			return Tuple{}, false
		}
		if tuple.SubType == "" {
			sportLevel, hasSportLevel = tuple, true
		}
	}
	if len(owners) == 1 {
		for tuple := range owners {
			return tuple, true
		}
	}
	return sportLevel, hasSportLevel
}

// generatedSportLocales returns the locales present in the generated sport
// labels, excluding "de" whose terms are added by the primary pass.
func generatedSportLocales() []string {
	set := map[string]bool{}
	for _, def := range generatedSportDefs {
		for locale := range def.Labels {
			set[locale] = true
		}
	}
	delete(set, "de")
	locales := make([]string, 0, len(set))
	for locale := range set {
		locales = append(locales, locale)
	}
	sort.Strings(locales)
	return locales
}

func sortNaturalSportTerms() {
	for i := 1; i < len(naturalSportTerms); i++ {
		current := naturalSportTerms[i]
		j := i - 1
		for j >= 0 && len([]rune(naturalSportTerms[j].term)) < len([]rune(current.term)) {
			naturalSportTerms[j+1] = naturalSportTerms[j]
			j--
		}
		naturalSportTerms[j+1] = current
	}
}

func normalizeSportSearchText(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return ""
	}
	replacer := strings.NewReplacer(
		"ä", "ae",
		"ö", "oe",
		"ü", "ue",
		"ß", "ss",
		"_", " ",
		"-", " ",
		"/", " ",
	)
	value = replacer.Replace(value)
	var b strings.Builder
	lastSpace := true
	for _, r := range value {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastSpace = false
			continue
		}
		if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

func containsSportSearchTerm(query, term string) bool {
	if query == term {
		return true
	}
	return strings.Contains(" "+query+" ", " "+term+" ")
}
