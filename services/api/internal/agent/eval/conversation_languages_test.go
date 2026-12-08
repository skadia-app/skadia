package eval

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

const frontendI18nDir = "../../../../../frontend/src/i18n"

// answerLanguageWords holds function words per UI language (articles,
// pronouns, prepositions, auxiliaries, conjunctions) for the test-only
// answer-language detector. Every UI language needs an entry. A word that
// belongs to several languages is simply listed in each; answerLanguageSets
// drops it for all of them.
var answerLanguageWords = map[string][]string{
	"de": {"der", "die", "das", "und", "ist", "nicht", "ich", "du", "dein", "deine", "mit", "für", "auf", "ein", "eine", "einen", "zu", "von", "hier", "wurde", "hat", "habe", "bei", "dir", "noch", "auch", "kann", "sind", "oder", "möchtest", "dass", "den", "dem", "sich", "wir", "über", "nach", "keine", "kein", "wie", "im", "hast", "bist", "dieses", "diese", "dieser", "gibt", "wird", "aus", "um", "als", "war", "deinem", "deinen", "was", "in", "es"},
	"en": {"the", "and", "is", "are", "you", "your", "with", "for", "of", "to", "this", "that", "here", "was", "have", "has", "can", "it", "on", "be", "not", "in", "my", "were", "he", "we", "they", "but", "from", "what", "which", "their", "there", "been"},
	"fr": {"le", "les", "et", "est", "pour", "avec", "tu", "ton", "ta", "tes", "voici", "une", "des", "du", "été", "pas", "je", "ce", "sur", "à", "au", "aux", "peux", "sont", "vous", "ai", "on", "dans", "mais", "cette", "ces", "mes", "mon", "elle", "nous", "vos", "votre", "ils", "elles", "dont", "avoir", "tout", "autre", "moi", "toi", "où", "très", "aussi", "être", "avez", "avons", "ont", "fait", "sans", "par", "leur", "leurs", "nos", "notre", "lui", "ça", "cela", "qu", "j", "n", "ou"},
	"it": {"il", "gli", "è", "per", "ho", "hai", "sono", "ecco", "della", "dei", "che", "non", "lo", "nel", "alla", "ti", "puoi", "anche", "questo", "questa", "tuo", "tua", "stato", "degli", "tue", "tuoi", "su", "stata", "ancora", "delle", "nella", "sul", "in", "ha", "di", "sei", "più", "come", "nei", "dal", "dalla", "alle", "quest"},
	"es": {"el", "los", "las", "y", "es", "para", "tu", "tus", "aquí", "está", "has", "que", "por", "no", "he", "puedes", "este", "esta", "también", "sido", "son", "tienes", "al", "según", "se", "del", "tiene", "ya", "qué", "pero", "como", "más", "muy", "sus", "esto", "hay", "desde", "sobre", "fue"},
}

// answerLanguageSets builds the lookup sets once. Words listed for more than
// one language are ambiguous and count for none.
var answerLanguageSets = sync.OnceValue(func() map[string]map[string]bool {
	owners := map[string]int{}
	for _, list := range answerLanguageWords {
		for _, w := range slices.Compact(slices.Sorted(slices.Values(list))) {
			owners[w]++
		}
	}
	sets := map[string]map[string]bool{}
	for lang, list := range answerLanguageWords {
		set := map[string]bool{}
		for _, w := range list {
			if owners[w] == 1 {
				set[w] = true
			}
		}
		sets[lang] = set
	}
	return sets
})

// detectAnswerLanguage returns the UI language whose function words occur most
// often in text, or "" when no language wins.
func detectAnswerLanguage(text string) string {
	counts := map[string]int{}
	// Typographic apostrophes count like plain ones.
	text = strings.ReplaceAll(strings.ToLower(text), "\u2019", "'")
	words := strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && r != '\''
	})
	sets := answerLanguageSets()
	for _, word := range words {
		// Both parts of an elision or contraction count: l'aide,
		// dell'anno, don't.
		for _, part := range strings.Split(word, "'") {
			for lang, set := range sets {
				if set[part] {
					counts[lang]++
				}
			}
		}
	}
	best, bestCount, tie := "", 0, false
	for _, lang := range model.SupportedUserLocales {
		switch {
		case counts[lang] > bestCount:
			best, bestCount, tie = lang, counts[lang], false
		case counts[lang] == bestCount && bestCount > 0:
			tie = true
		}
	}
	if tie || bestCount == 0 {
		return ""
	}
	return best
}

func TestUILanguagesMatchBackendLocales(t *testing.T) {
	backend := slices.Clone(model.SupportedUserLocales)
	slices.Sort(backend)

	src, err := os.ReadFile(filepath.Join(frontendI18nDir, "languages.ts"))
	if err != nil {
		t.Fatalf("read languages.ts: %v", err)
	}
	match := regexp.MustCompile(`SUPPORTED_LANGUAGES\s*=\s*\[([^\]]*)\]`).FindSubmatch(src)
	if match == nil {
		t.Fatal("SUPPORTED_LANGUAGES not found in languages.ts")
	}
	frontend := []string{}
	for _, m := range regexp.MustCompile(`'([a-z]{2})'`).FindAllSubmatch(match[1], -1) {
		frontend = append(frontend, string(m[1]))
	}
	slices.Sort(frontend)

	entries, err := os.ReadDir(filepath.Join(frontendI18nDir, "locales"))
	if err != nil {
		t.Fatalf("read locales dir: %v", err)
	}
	catalogs := []string{}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			catalogs = append(catalogs, strings.TrimSuffix(entry.Name(), ".json"))
		}
	}
	slices.Sort(catalogs)

	if !slices.Equal(backend, frontend) {
		t.Errorf("model.SupportedUserLocales %v != SUPPORTED_LANGUAGES %v", backend, frontend)
	}
	if !slices.Equal(backend, catalogs) {
		t.Errorf("model.SupportedUserLocales %v != locale catalogs %v", backend, catalogs)
	}
}

func TestConversationFixturesCoverAllUILanguages(t *testing.T) {
	suite := loadConversationSuite(t)
	for _, lang := range model.SupportedUserLocales {
		if strings.TrimSpace(suite.Answers[lang]) == "" {
			t.Errorf("answers: missing language %q", lang)
		} else if got := detectAnswerLanguage(suite.Answers[lang]); got != lang {
			t.Errorf("answers[%s] is detected as %q", lang, got)
		}
	}
	for _, scenario := range suite.Scenarios {
		for idx, turn := range scenario.Turns {
			for _, lang := range model.SupportedUserLocales {
				if strings.TrimSpace(turn.Messages[lang]) == "" {
					t.Errorf("%s turn %d: missing message for language %q", scenario.ID, idx, lang)
				}
			}
			for lang := range turn.Messages {
				if !model.IsSupportedUserLocale(lang) {
					t.Errorf("%s turn %d: message for unsupported language %q", scenario.ID, idx, lang)
				}
			}
		}
	}
}

func TestAnswerLanguageDetectorCoversAllUILanguages(t *testing.T) {
	samples := map[string]string{
		"de": "Ich habe deine Aktivitäten geprüft, und die Kette ist noch nicht verschlissen.",
		"en": "I have checked your activities, and the chain is not worn yet.",
		"fr": "J'ai vérifié tes activités et la chaîne n'est pas encore usée pour le moment.",
		"it": "Ho controllato le tue attività e la catena non è ancora consumata per ora.",
		"es": "He revisado tus actividades y la cadena no está gastada todavía para el uso.",
	}
	for _, lang := range model.SupportedUserLocales {
		if len(answerLanguageWords[lang]) == 0 {
			t.Errorf("detector has no function words for UI language %q", lang)
			continue
		}
		sample, ok := samples[lang]
		if !ok {
			t.Errorf("no detector sample for UI language %q", lang)
			continue
		}
		if got := detectAnswerLanguage(sample); got != lang {
			t.Errorf("detectAnswerLanguage(%s sample) = %q", lang, got)
		}
	}
	// Short answers as small models give them; each once ended in a tie.
	short := map[string][]string{
		"fr": {"Salut ! Ravi d'avoir pu t'aider. Y a-t-il autre chose dont tu as besoin aujourd'hui ?"},
		"de": {"Du hast dieses Jahr 4210,7 km Rad gefahren (151 Aktivitäten)."},
		"it": {"Quest’anno hai fatto 4210,7 km in bici su 151 attività.", "Ecco le tue ultime tre attività: 1. Morning Ride, ciclismo, 42,3 km", "La tua bici Gravel Two ha ormai 3.120,2 chilometri.", "Il tag \"Saison-2025\" esiste già."},
		"es": {"Según la factura de tu bici Aero One, se montó la cadena Chain X11-Pro.", "¡Hola! ¡Mucho gusto! ¿En qué puedo ayudarte hoy?", "Tu bici Gravel Two tiene ya 3120.2 km recorridos en 87 actividades."},
	}
	for lang, texts := range short {
		for _, text := range texts {
			if got := detectAnswerLanguage(text); got != lang {
				t.Errorf("detectAnswerLanguage(%q) = %q, want %s", text, got, lang)
			}
		}
	}
	for lang := range answerLanguageWords {
		if !model.IsSupportedUserLocale(lang) {
			t.Errorf("detector lists unsupported language %q", lang)
		}
	}
}

func TestAnswerLanguageSharedWordsCountForNoLanguage(t *testing.T) {
	owners := map[string][]string{}
	for lang, list := range answerLanguageWords {
		for _, w := range slices.Compact(slices.Sorted(slices.Values(list))) {
			owners[w] = append(owners[w], lang)
		}
	}
	// Guards against a vacuous test: these overlaps exist in the raw lists.
	for _, w := range []string{"du", "tu", "has"} {
		if len(owners[w]) < 2 {
			t.Errorf("%q should be listed for several languages, got %v", w, owners[w])
		}
	}
	for w, langs := range owners {
		if len(langs) < 2 {
			continue
		}
		for lang, set := range answerLanguageSets() {
			if set[w] {
				t.Errorf("%q is listed for %v but still counts for %s", w, langs, lang)
			}
		}
		if got := detectAnswerLanguage(w); got != "" {
			t.Errorf("detectAnswerLanguage(%q) = %q, want no language", w, got)
		}
	}

	cases := []struct{ text, want string }{
		{"He has been there.", "en"},
		{"Has he been there?", "en"},
		{"Tu peux voir le résumé du trajet pour moi.", "fr"},
		{"Du hast die Kette gewechselt, das ist gut.", "de"},
		{"Was ist das für eine Kette?", "de"},
		{"Tu bici tiene un total de 3.120,2 kilómetros.", "es"},
		{"Tu as du temps", ""},
	}
	for _, c := range cases {
		if got := detectAnswerLanguage(c.text); got != c.want {
			t.Errorf("detectAnswerLanguage(%q) = %q, want %q", c.text, got, c.want)
		}
	}
}
