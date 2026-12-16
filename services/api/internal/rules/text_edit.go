package rules

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// TextEdit holds the rendered fragment and its write guards. Conditions
// and templates read a rule's input, but edits compose on the current text.
type TextEdit struct {
	Text            string
	OverwriteManual bool
	OnlyIfEmpty     bool
}

func titleBoundary(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune("-:|/])", r)
}

func hasTitleFragment(current, fragment string, appendToEnd bool) bool {
	if current == fragment {
		return true
	}
	if appendToEnd {
		head, found := strings.CutSuffix(current, fragment)
		if !found {
			return false
		}
		a, _ := utf8.DecodeLastRuneInString(head)
		b, _ := utf8.DecodeRuneInString(fragment)
		return titleBoundary(a) || titleBoundary(b)
	}
	tail, found := strings.CutPrefix(current, fragment)
	if !found {
		return false
	}
	a, _ := utf8.DecodeLastRuneInString(fragment)
	b, _ := utf8.DecodeRuneInString(tail)
	return titleBoundary(a) || titleBoundary(b)
}

// Resolve computes the stored value and, for skipped edits, the reason.
// Keep the suffix when trimming a long title so a retry stays idempotent.
func (edit TextEdit) Resolve(field, current string, manual bool) (string, string) {
	if strings.TrimSpace(edit.Text) == "" {
		return current, "empty_template"
	}
	next := edit.Text
	if field == "set_description" {
		if edit.OnlyIfEmpty && strings.Trim(current, " ") != "" {
			return current, "description_not_empty"
		}
	} else {
		if manual && !edit.OverwriteManual {
			return current, "manual_title"
		}
		if field == "prepend_title" || field == "append_title" {
			suffix := field == "append_title"
			if hasTitleFragment(current, edit.Text, suffix) {
				return current, "unchanged"
			}
			if suffix {
				next = current + " " + edit.Text
			} else {
				next = edit.Text + " " + current
			}
			next = strings.Join(strings.Fields(next), " ")
			if r := []rune(next); len(r) > 255 {
				if suffix {
					r = r[len(r)-255:]
				} else {
					r = r[:255]
				}
				next = strings.TrimSpace(string(r))
			}
		}
	}
	if current == next {
		return current, "unchanged"
	}
	return next, ""
}
