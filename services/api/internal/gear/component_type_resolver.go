package gear

import (
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// ComponentTypeResolver maps recorded part types to catalog keys. Older
// clients, documents and exports store a short key ("chain") or a name in one
// of the supported languages ("Kette") instead of the catalog key.
//
// A text resolves only as a whole and only to a single type: "Kettenführung"
// is a chain guide and never a chain. If all matches belong to one branch of
// the catalog, its most general type is used. Types that the catalog no longer
// offers match only if no offered type does. Everything else stays
// unresolved, so that the original text can be shown for review.
type ComponentTypeResolver struct {
	schema   GearSchema
	hidden   map[string]bool
	registry catalog.Registry
	short    map[string][]string
	names    map[string][]string
	synonyms map[string][]string
}

// ComponentTypeResolver returns a resolver for this schema. It is not safe for
// concurrent use.
func (s GearSchema) ComponentTypeResolver() *ComponentTypeResolver {
	return &ComponentTypeResolver{schema: s, registry: s.WorkshopCatalog()}
}

// Resolve returns the catalog key for a recorded type. ok is false if the text
// names no type or several unrelated ones.
func (r *ComponentTypeResolver) Resolve(text string) (key string, ok bool) {
	text = strings.TrimSpace(text)
	if _, known := r.registry.ComponentTypes[text]; known {
		return text, true
	}
	name := foldTypeName(text)
	if name == "" {
		return "", false
	}
	r.index()
	for _, keys := range [][]string{r.short[text], r.names[name], r.synonyms[name]} {
		if len(keys) == 0 {
			continue
		}
		if offered := slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return r.hidden[key] }); len(offered) > 0 {
			keys = offered
		}
		return r.common(keys)
	}
	return "", false
}

// ResolveFor is Resolve for a part of gear in the given scope. A type that the
// catalog reserves for other gear does not match.
func (r *ComponentTypeResolver) ResolveFor(scope, text string) (key string, ok bool) {
	key, ok = r.Resolve(text)
	if !ok {
		return "", false
	}
	part, _ := r.registry.Part(key)
	if len(part.Scopes) > 0 && !slices.Contains(part.Scopes, scope) {
		return "", false
	}
	return key, true
}

// ResolveOrKeep returns the catalog key, or the trimmed original text of an
// unresolved type.
func (r *ComponentTypeResolver) ResolveOrKeep(text string) string {
	if key, ok := r.Resolve(text); ok {
		return key
	}
	return strings.TrimSpace(text)
}

// Related reports whether one type is the other or a specialization of it.
func (r *ComponentTypeResolver) Related(a, b string) bool {
	return catalog.IsA(r.registry.ComponentTypes, b, a) || catalog.IsA(r.registry.ComponentTypes, a, b)
}

// EntryKind says what an entry of the equipment list is.
type EntryKind string

const (
	EntryGear    EntryKind = "gear"
	EntryPart    EntryKind = "part"
	EntryUnknown EntryKind = "unknown"
)

// EntryKind reports whether the catalog lists a recorded type as whole gear or
// as a part. Older versions kept parts such as chains as entries of their own.
// The catalog lists consumables such as brake pads as gear types. They count as
// parts.
func (r *ComponentTypeResolver) EntryKind(text string) EntryKind {
	text = strings.TrimSpace(text)
	if listed, known := r.registry.GearTypes[text]; known || IsLegacyGearType(text) {
		if listed.Role == "consumable" {
			return EntryPart
		}
		return EntryGear
	}
	if _, known := r.Resolve(text); known {
		return EntryPart
	}
	return EntryUnknown
}

// common returns the match that all other matches specialize.
func (r *ComponentTypeResolver) common(keys []string) (string, bool) {
	for _, candidate := range keys {
		if !slices.ContainsFunc(keys, func(key string) bool {
			return !catalog.IsA(r.registry.ComponentTypes, key, candidate)
		}) {
			return candidate, true
		}
	}
	return "", false
}

func (r *ComponentTypeResolver) index() {
	if r.names != nil {
		return
	}
	r.short, r.names, r.synonyms = map[string][]string{}, map[string][]string{}, map[string][]string{}
	r.hidden = map[string]bool{}
	add := func(index map[string][]string, text, key string) {
		if name := foldTypeName(text); name != "" && !slices.Contains(index[name], key) {
			index[name] = append(index[name], key)
		}
	}
	for _, t := range r.schema.ComponentTypes {
		r.hidden[t.Key] = t.Hidden
		// Clients never stored short forms of personal keys.
		if i := strings.LastIndex(t.Key, "."); i >= 0 && !catalog.IsPersonal(t.Key) {
			r.short[t.Key[i+1:]] = append(r.short[t.Key[i+1:]], t.Key)
		}
		add(r.names, t.LabelDE, t.Key)
		for _, label := range t.Labels {
			add(r.names, label, t.Key)
		}
		if t.Workshop == nil {
			continue
		}
		for _, synonym := range t.Workshop.Synonyms {
			for _, label := range synonym {
				add(r.synonyms, label, t.Key)
			}
		}
	}
}

var germanSpelling = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "ß", "ss")

// foldTypeName ignores case, accents, punctuation and the two spellings of
// German umlauts. Words are neither split nor shortened.
func foldTypeName(text string) string {
	text = germanSpelling.Replace(strings.ToLower(norm.NFC.String(text)))
	var b strings.Builder
	gap := false
	for _, c := range norm.NFD.String(text) {
		switch {
		case unicode.Is(unicode.Mn, c):
		case unicode.IsLetter(c), unicode.IsDigit(c):
			if gap && b.Len() > 0 {
				b.WriteByte(' ')
			}
			gap = false
			b.WriteRune(c)
		default:
			gap = true
		}
	}
	return b.String()
}
