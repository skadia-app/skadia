package sport

import (
	"errors"
	"reflect"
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
	sportNameReadings map[string]*sportNameReading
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

// Why ResolveSportName cannot name one sport.
var (
	ErrSportNameUnknown   = errors.New("unknown sport")
	ErrSportNameAmbiguous = errors.New("the name fits several sports")
)

// ResolveSportName returns the sport a complete name stands for. Unlike
// ResolveNaturalSportQuery it does not look for a sport inside a longer text
// and does not choose between several sports of the same name. The patch holds
// every modifier the name settles, including those of the subtype.
func ResolveSportName(name string) (NaturalSportMatch, error) {
	term := normalizeSportSearchText(name)
	naturalSportOnce.Do(buildNaturalSportTerms)
	reading := sportNameReadings[term]
	// Devices also number their sports; a bare number is no name.
	if reading == nil || !strings.ContainsFunc(term, unicode.IsLetter) {
		return NaturalSportMatch{}, ErrSportNameUnknown
	}
	match := NaturalSportMatch{Query: name, MatchedTerm: term}
	switch {
	case reading.isSportID:
		match.Tuple = Tuple{SportType: reading.sportID}
	case len(reading.taxonomy) > 0:
		tuple, ok := unambiguousOwner(reading.taxonomy)
		if !ok {
			return NaturalSportMatch{}, ErrSportNameAmbiguous
		}
		match.Tuple = tuple
	case len(reading.aliases) == 1:
		match.Tuple, match.Patch, match.AliasMatched = reading.aliases[0].tuple, reading.aliases[0].patch, true
	default:
		return NaturalSportMatch{}, ErrSportNameAmbiguous
	}
	match.Patch = mergeModifierPatch(modifierDefaultsToPatch(ModifierDefaultsForTuple(match.Tuple.SportType, match.Tuple.SubType)), match.Patch)
	return match, nil
}

// sportNameReading collects everything a name can stand for. The ID of a
// sport comes first, then the names of the taxonomy, then those of devices.
type sportNameReading struct {
	isSportID bool
	sportID   string
	taxonomy  map[Tuple]bool
	aliases   []naturalSportTerm
}

func recordSportName(term string, tuple Tuple, patch ModifierPatch, alias bool) {
	reading := sportNameReadings[term]
	if reading == nil {
		reading = &sportNameReading{taxonomy: map[Tuple]bool{}}
		sportNameReadings[term] = reading
	}
	if !alias {
		reading.taxonomy[tuple] = true
		if tuple.SubType == "" && term == normalizeSportSearchText(tuple.SportType) {
			reading.isSportID, reading.sportID = true, tuple.SportType
		}
		return
	}
	for _, known := range reading.aliases {
		if known.tuple == tuple && reflect.DeepEqual(known.patch, patch) {
			return
		}
	}
	reading.aliases = append(reading.aliases, naturalSportTerm{term: term, tuple: tuple, patch: patch})
}

func QueryContainsKnownSport(query string) bool {
	_, ok := ResolveNaturalSportQuery(query)
	return ok
}

func buildNaturalSportTerms() {
	seen := map[string]bool{}
	sportNameReadings = map[string]*sportNameReading{}
	add := func(raw string, tuple Tuple, patch ModifierPatch, aliasMatched bool) {
		term := normalizeSportSearchText(raw)
		if term == "" {
			return
		}
		recordSportName(term, tuple, patch, aliasMatched)
		if seen[term] {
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
			// The pair as other tools write it, such as "cycling/mountain".
			recordSportName(normalizeSportSearchText(def.SportType+" "+st.SubType), subTuple, ModifierPatch{}, false)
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
				if term == "" {
					continue
				}
				recordSportName(term, tuple, ModifierPatch{}, false)
				if seen[term] {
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
