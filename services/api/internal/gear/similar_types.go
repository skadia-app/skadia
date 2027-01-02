package gear

import (
	"cmp"
	"slices"
	"strings"
)

// maxSimilarTypes is how many types a refusal of an unknown one suggests.
const maxSimilarTypes = 5

// SimilarComponentTypes returns the keys of the offered part types whose key or
// names share the most with a text that names no type, the closest first.
func (s GearSchema) SimilarComponentTypes(text string) []string {
	types := similarTypes{text: foldedLetters(text)}
	for _, t := range s.ComponentTypes {
		names := []string{t.Key, t.LabelDE}
		for _, label := range t.Labels {
			names = append(names, label)
		}
		if t.Workshop != nil {
			for _, synonym := range t.Workshop.Synonyms {
				for _, label := range synonym {
					names = append(names, label)
				}
			}
		}
		types.add(t.Key, t.Hidden, names)
	}
	return types.closest()
}

// SimilarGearTypes is SimilarComponentTypes for whole gear.
func (s GearSchema) SimilarGearTypes(text string) []string {
	types, kinds := similarTypes{text: foldedLetters(text)}, s.ComponentTypeResolver()
	for _, t := range s.GearTypes {
		names := []string{t.Key, t.LabelDE}
		for _, label := range t.Labels {
			names = append(names, label)
		}
		types.add(t.Key, t.Hidden || kinds.EntryKind(t.Key) != EntryGear, names)
	}
	return types.closest()
}

type similarTypes struct {
	text  string
	found []similarType
}

type similarType struct {
	key           string
	shared, spare int
}

func foldedLetters(text string) string { return strings.ReplaceAll(foldTypeName(text), " ", "") }

func (s *similarTypes) add(key string, hidden bool, names []string) {
	best := similarType{key: key}
	for _, name := range names {
		name = foldedLetters(name)
		found := similarType{key, sharedLetters(s.text, name), len(name)}
		if found.compare(best) < 0 {
			best = found
		}
	}
	if !hidden && best.shared >= 4 {
		s.found = append(s.found, best)
	}
}

// compare puts the longest common part first, then the shortest name.
func (a similarType) compare(b similarType) int {
	return cmp.Or(cmp.Compare(b.shared, a.shared), cmp.Compare(a.spare, b.spare), cmp.Compare(a.key, b.key))
}

func (s *similarTypes) closest() []string {
	slices.SortFunc(s.found, similarType.compare)
	var keys []string
	for _, t := range s.found[:min(len(s.found), maxSimilarTypes)] {
		keys = append(keys, t.key)
	}
	return keys
}

// sharedLetters is the length of the longest text that both contain.
func sharedLetters(a, b string) (longest int) {
	row := make([]int, len(b)+1)
	for i := range len(a) {
		for j := len(b); j > 0; j-- {
			if a[i] != b[j-1] {
				row[j] = 0
				continue
			}
			row[j] = row[j-1] + 1
			longest = max(longest, row[j])
		}
	}
	return longest
}
