package eval

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

const frontendI18nDir = "../../../../../frontend/src/i18n"

// answerLanguageWords holds function words per UI language for the test-only
// answer-language detector. Every UI language needs an entry.
var answerLanguageWords = map[string][]string{
	"de": {"der", "die", "das", "und", "ist", "nicht", "ich", "du", "dein", "deine", "mit", "für", "auf", "ein", "eine", "einen", "zu", "von", "hier", "wurde", "hat", "habe", "bei", "dir", "noch", "auch", "kann", "sind"},
	"en": {"the", "and", "is", "are", "you", "your", "with", "for", "of", "to", "this", "that", "here", "was", "have", "has", "can", "it", "on", "be", "not", "in", "my", "were"},
	"fr": {"le", "les", "et", "est", "pour", "avec", "tu", "ton", "ta", "tes", "voici", "une", "des", "du", "été", "pas", "je", "ce", "sur", "à", "au", "aux", "peux", "sont", "vous", "ai"},
	"it": {"il", "gli", "è", "per", "ho", "hai", "sono", "ecco", "della", "dei", "che", "non", "lo", "nel", "alla", "ti", "puoi", "anche", "questo", "questa", "tuo", "tua", "stato", "degli"},
	"es": {"el", "los", "las", "y", "es", "para", "tu", "tus", "aquí", "está", "has", "ha", "que", "por", "no", "he", "puedes", "este", "esta", "también", "sido", "son", "tienes", "al"},
}

// detectAnswerLanguage returns the UI language whose function words occur most
// often in text, or "" when no language wins.
func detectAnswerLanguage(text string) string {
	counts := map[string]int{}
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && r != '\''
	})
	sets := map[string]map[string]bool{}
	for lang, list := range answerLanguageWords {
		set := map[string]bool{}
		for _, w := range list {
			set[w] = true
		}
		sets[lang] = set
	}
	for _, word := range words {
		// French and Italian elisions: l'aide, dell'anno.
		if idx := strings.IndexRune(word, '\''); idx >= 0 {
			word = word[idx+1:]
		}
		for lang, set := range sets {
			if set[word] {
				counts[lang]++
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
	for lang := range answerLanguageWords {
		if !model.IsSupportedUserLocale(lang) {
			t.Errorf("detector lists unsupported language %q", lang)
		}
	}
}
