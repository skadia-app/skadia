package agent

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// normalizeQuery applies Unicode NFC normalization, trims surrounding
// whitespace, and lowercases the query for deterministic multilingual matching.
func normalizeQuery(query string) string {
	return strings.ToLower(strings.TrimSpace(norm.NFC.String(query)))
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Mn, r)
}

// hasWord returns true if phrase appears in q bounded by non-word runes (or
// string boundaries) on both sides.
func hasWord(q, phrase string) bool {
	if q == "" || phrase == "" {
		return false
	}
	for offset := 0; offset < len(q); {
		rel := strings.Index(q[offset:], phrase)
		if rel < 0 {
			return false
		}
		pos := offset + rel
		end := pos + len(phrase)
		leftOK := pos == 0
		if !leftOK {
			prev, _ := utf8.DecodeLastRuneInString(q[:pos])
			leftOK = !isWordRune(prev)
		}
		rightOK := end == len(q)
		if !rightOK {
			next, _ := utf8.DecodeRuneInString(q[end:])
			rightOK = !isWordRune(next)
		}
		if leftOK && rightOK {
			return true
		}
		_, width := utf8.DecodeRuneInString(q[pos:])
		if width <= 0 {
			width = 1
		}
		offset = pos + width
	}
	return false
}

func hasAnyWord(q string, words ...string) bool {
	for _, word := range words {
		if hasWord(q, word) {
			return true
		}
	}
	return false
}

// hasWordPrefix returns true if prefix appears at a left word boundary in q;
// it may continue into inflected forms or German compounds on the right.
func hasWordPrefix(q, prefix string) bool {
	if q == "" || prefix == "" {
		return false
	}
	for offset := 0; offset < len(q); {
		rel := strings.Index(q[offset:], prefix)
		if rel < 0 {
			return false
		}
		pos := offset + rel
		leftOK := pos == 0
		if !leftOK {
			prev, _ := utf8.DecodeLastRuneInString(q[:pos])
			leftOK = !isWordRune(prev)
		}
		if leftOK {
			return true
		}
		_, width := utf8.DecodeRuneInString(q[pos:])
		if width <= 0 {
			width = 1
		}
		offset = pos + width
	}
	return false
}

func hasAnyWordPrefix(q string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if hasWordPrefix(q, prefix) {
			return true
		}
	}
	return false
}

// hasWordSuffix returns true if suffix appears at a right word boundary in q,
// the enclosing word token has at least minTokenRunes runes, and that token is
// not listed in exclude.
func hasWordSuffix(q, suffix string, minTokenRunes int, exclude ...string) bool {
	if q == "" || suffix == "" {
		return false
	}
	for offset := 0; offset < len(q); {
		rel := strings.Index(q[offset:], suffix)
		if rel < 0 {
			return false
		}
		pos := offset + rel
		end := pos + len(suffix)
		rightOK := end == len(q)
		if !rightOK {
			next, _ := utf8.DecodeRuneInString(q[end:])
			rightOK = !isWordRune(next)
		}
		if rightOK {
			tokStart := pos
			for tokStart > 0 {
				r, w := utf8.DecodeLastRuneInString(q[:tokStart])
				if !isWordRune(r) {
					break
				}
				tokStart -= w
			}
			tok := q[tokStart:end]
			if utf8.RuneCountInString(tok) >= minTokenRunes && !stringSliceContains(exclude, tok) {
				return true
			}
		}
		_, width := utf8.DecodeRuneInString(q[pos:])
		if width <= 0 {
			width = 1
		}
		offset = pos + width
	}
	return false
}

func stringSliceContains(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

// precedingWordBefore returns the word token immediately preceding byte offset
// pos in q (skipping non-word separators like spaces or punctuation).
func precedingWordBefore(q string, pos int) string {
	end := pos
	for end > 0 {
		r, w := utf8.DecodeLastRuneInString(q[:end])
		if isWordRune(r) {
			break
		}
		end -= w
	}
	if end == 0 {
		return ""
	}
	start := end
	for start > 0 {
		r, w := utf8.DecodeLastRuneInString(q[:start])
		if !isWordRune(r) {
			break
		}
		start -= w
	}
	return q[start:end]
}

// firstWordOf returns the first word token in normalized query q.
func firstWordOf(q string) string {
	start := 0
	for start < len(q) {
		r, w := utf8.DecodeRuneInString(q[start:])
		if isWordRune(r) {
			break
		}
		start += w
	}
	end := start
	for end < len(q) {
		r, w := utf8.DecodeRuneInString(q[end:])
		if !isWordRune(r) {
			break
		}
		end += w
	}
	return q[start:end]
}

func isLikelyEnglishQuery(q string) bool {
	hasEnglish := hasAnyWord(q,
		"my", "the", "how", "what", "when", "where", "which", "can", "show",
		"find", "have", "did", "between", "from", "for", "with", "all",
		"please", "create", "delete", "update",
	)
	if !hasEnglish {
		return false
	}
	hasGerman := hasAnyWord(q,
		"mein", "meine", "meinen", "meinem", "meiner", "meines",
		"wie", "wann", "welche", "welcher", "welches", "zeige", "zeig",
		"plane", "alle", "allen", "von", "nach", "und", "der", "die", "das",
		"mit", "für", "fuer", "ich", "am", "im", "ein", "eine", "einen",
		"einem", "einer", "bei", "zum", "zur", "über", "ueber", "auf",
		"aus", "nicht", "oder", "sind", "bin", "habe", "ist", "war",
		"kannst", "bitte",
	)
	return !hasGerman
}

// stripQuotedText removes single-, double-, and German/French-quoted literal
// segments so user-provided titles like "Benenne Lauf in 'Alle Mann an Bord' um"
// never trigger bulk or destructive verb matchers.
func stripQuotedText(q string) string {
	var b strings.Builder
	b.Grow(len(q))
	runes := []rune(q)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		var closeR rune
		switch r {
		case '"':
			closeR = '"'
		case '\'':
			// Keep English contractions like "what's" / "i've" intact: only
			// treat '\'' as an opening quote when not preceded by a word rune.
			if i > 0 && isWordRune(runes[i-1]) {
				b.WriteRune(r)
				continue
			}
			closeR = '\''
		case '„':
			closeR = '“'
		case '»':
			closeR = '«'
		case '«':
			closeR = '»'
		default:
			b.WriteRune(r)
			continue
		}
		end := -1
		for j := i + 1; j < len(runes); j++ {
			if runes[j] == closeR {
				end = j
				break
			}
		}
		if end >= 0 {
			b.WriteByte(' ')
			i = end
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// hasGermanLakeWord matches German lake compounds (Waldsee, Bergsee) and
// standalone German "See"/"Seen" while avoiding English "see"/"seen".
func hasGermanLakeWord(q string) bool {
	if hasWordSuffix(q, "see", 5, "oversee", "foresee", "unseen", "chaussee", "odyssee") {
		return true
	}
	if !hasWord(q, "see") && !hasWord(q, "seen") {
		return false
	}
	if isLikelyEnglishQuery(q) {
		return false
	}
	if hasAnyWord(q,
		"i see", "you see", "we see", "they see", "to see", "can see",
		"could see", "let me see", "have seen", "has seen", "had seen",
		"i've seen", "you've seen", "we've seen",
	) {
		return false
	}
	return true
}

// hasGearWatchWord matches watch gear terms while excluding German clock times
// like "um 14 Uhr" or "8:30 Uhr".
func hasGearWatchWord(q string) bool {
	if hasAnyWordPrefix(q, "sportuhr", "pulsuhr", "gps-uhr", "gpsuhr", "smartwatch", "laufuhr") {
		return true
	}
	for _, needle := range []string{"uhr", "uhren"} {
		for offset := 0; offset < len(q); {
			rel := strings.Index(q[offset:], needle)
			if rel < 0 {
				break
			}
			pos := offset + rel
			end := pos + len(needle)
			leftOK := pos == 0
			if !leftOK {
				prev, _ := utf8.DecodeLastRuneInString(q[:pos])
				leftOK = !isWordRune(prev)
			}
			rightOK := end == len(q)
			if !rightOK {
				next, _ := utf8.DecodeRuneInString(q[end:])
				rightOK = !isWordRune(next)
			}
			if leftOK && rightOK {
				prevTok := precedingWordBefore(q, pos)
				isClockTime := false
				if prevTok != "" {
					lastR, _ := utf8.DecodeLastRuneInString(prevTok)
					isClockTime = unicode.IsDigit(lastR)
				}
				if !isClockTime {
					return true
				}
			}
			_, w := utf8.DecodeRuneInString(q[pos:])
			if w <= 0 {
				w = 1
			}
			offset = pos + w
		}
	}
	return false
}

var unambiguousGermanDayPrecedingWords = map[string]bool{
	"pro":        true,
	"am":         true,
	"jeden":      true,
	"jedem":      true,
	"jedes":      true,
	"jeder":      true,
	"letzten":    true,
	"ersten":     true,
	"nächsten":   true,
	"naechsten":  true,
	"guten":      true,
	"ganzen":     true,
	"halben":     true,
	"selben":     true,
	"gleichen":   true,
	"vom":        true,
	"diesem":     true,
	"folgenden":  true,
	"vorherigen": true,
	"vorigen":    true,
	"heutigen":   true,
	"gestrigen":  true,
	"einzelnen":  true,
	"demselben":  true,
	"selbigen":   true,
	"eines":      true,
	"des":        true,
	"der":        true,
	"zum":        true,
	"zur":        true,
	"ab":         true,
	"seit":       true,
	"bis":        true,
	"dem":        true,
	"einem":      true,
}

var accusativeTagArticles = map[string]bool{
	"den":    true,
	"einen":  true,
	"diesen": true,
}

var directTagArticleVerbs = map[string]bool{
	"lösche":       true,
	"loesche":      true,
	"entferne":     true,
	"benenne":      true,
	"ändere":       true,
	"aendere":      true,
	"aktualisiere": true,
	"erstelle":     true,
	"lege":         true,
	"füge":         true,
	"fuege":        true,
	"versehe":      true,
	"setze":        true,
}

// precedingWordSpanBefore returns the word token immediately preceding byte
// offset pos in q along with its start byte offset.
func precedingWordSpanBefore(q string, pos int) (string, int) {
	end := pos
	for end > 0 {
		r, w := utf8.DecodeLastRuneInString(q[:end])
		if isWordRune(r) {
			break
		}
		end -= w
	}
	if end == 0 {
		return "", 0
	}
	start := end
	for start > 0 {
		r, w := utf8.DecodeLastRuneInString(q[:start])
		if !isWordRune(r) {
			break
		}
		start -= w
	}
	return q[start:end], start
}

// hasTagContext matches tag/label intents while excluding German "Tag" meaning
// calendar day ("pro Tag", "am Tag", "vom selben Tag", "von dem Tag", etc.).
func hasTagContext(q string) bool {
	if hasAnyWord(q, "tags", "tagge", "taggen", "taggt", "getaggt", "untag", "label", "labels") ||
		hasAnyWordPrefix(q, "schlagwort", "schlagwört", "schlagwoert") {
		return true
	}
	const needle = "tag"
	for offset := 0; offset < len(q); {
		rel := strings.Index(q[offset:], needle)
		if rel < 0 {
			break
		}
		pos := offset + rel
		end := pos + len(needle)
		leftOK := pos == 0
		if !leftOK {
			prev, _ := utf8.DecodeLastRuneInString(q[:pos])
			leftOK = !isWordRune(prev)
		}
		rightOK := end == len(q)
		if !rightOK {
			next, _ := utf8.DecodeRuneInString(q[end:])
			rightOK = !isWordRune(next)
		}
		if leftOK && rightOK {
			prevTok, prevStart := precedingWordSpanBefore(q, pos)
			if unambiguousGermanDayPrecedingWords[prevTok] {
				// Calendar day ("pro Tag", "vom selben Tag", "von dem Tag").
			} else if accusativeTagArticles[prevTok] {
				// Accusative "den/einen/diesen Tag" only counts as a label when
				// directly governed by a tag-management verb ("Lösche den Tag").
				verbBeforeArticle, _ := precedingWordSpanBefore(q, prevStart)
				if directTagArticleVerbs[verbBeforeArticle] {
					return true
				}
			} else {
				return true
			}
		}
		_, w := utf8.DecodeRuneInString(q[pos:])
		if w <= 0 {
			w = 1
		}
		offset = pos + w
	}
	return false
}
