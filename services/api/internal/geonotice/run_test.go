package geonotice

import (
	"slices"
	"strings"
	"testing"
)

func entry(id string, with func(*Entry)) Entry {
	e := Entry{ID: id, License: License{cc0Name, cc0URI}, Publisher: Party{ID: "3", Name: "Sample valley"}, Notice: &Notice{}}
	if with != nil {
		with(&e)
	}
	return e
}

func TestSort(t *testing.T) {
	s := DigitizeThePlanet(nil, "")
	unreadable := func(e *Entry) { e.Notice, e.Problem = nil, "unknown type" }
	many := func(n int, more ...Entry) []Entry {
		for i := range n {
			more = append(more, entry("filler "+strings.Repeat("i", i), nil))
		}
		return more
	}
	stored := func(st stock) []string {
		var ids []string
		for _, e := range st.store {
			if !strings.HasPrefix(e.ID, "filler") {
				ids = append(ids, e.ID)
			}
		}
		return ids
	}

	st, err := s.sort(many(20,
		entry("good", nil),
		entry("broken", unreadable),
		entry("lifted", func(e *Entry) { e.Notice, e.Lifted = nil, true }),
		entry("unknown", func(e *Entry) { e.License = License{"House rules", "https://rules.example/"} }),
		entry("none", func(e *Entry) { e.License = License{} }),
		entry("same name", func(e *Entry) { e.License.URI = "https://elsewhere.example/" }),
		entry("both", func(e *Entry) { unreadable(e); e.License = License{} }),
		entry("nobody named", func(e *Entry) { e.License, e.Publisher = License{byName, byURI}, Party{ID: "1", Name: s.Name} }),
		entry("named", func(e *Entry) {
			e.License, e.Publisher, e.Organization = License{byName, byURI}, Party{ID: "1", Name: s.Name}, Party{Name: "Sample district"}
		}),
		entry("new publisher", func(e *Entry) {
			e.License, e.Publisher = License{swissName, swissURI}, Party{ID: "77", Name: "New office"}
		}),
	), 5)
	if err != nil {
		t.Fatal(err)
	}
	if got := stored(st); !slices.Equal(got, []string{"good", "named", "new publisher"}) {
		t.Errorf("stored: %v", got)
	}
	if !slices.Contains(st.keep, "broken") || slices.Contains(st.keep, "lifted") || slices.Contains(st.keep, "both") || slices.Contains(st.keep, "unknown") {
		t.Errorf("an unreadable notice keeps its stored form, one that was called off or lost its license does not: %v", st.keep)
	}
	if st.left.skipped != 2 || st.left.unlicensed != 5 {
		t.Errorf("left out: %+v", st.left)
	}
	for _, name := range []string{"House rules https://rules.example/ (Sample valley): 1", "- (Sample valley): 2", "broken: unknown type", "lifted: ends before it starts"} {
		if !strings.Contains(st.left.detail, name) {
			t.Errorf("the admin does not learn about %q: %s", name, st.left.detail)
		}
	}

	if _, err := s.sort(many(18, entry("a", unreadable), entry("b", unreadable)), 0); err != nil {
		t.Errorf("a tenth of the entries may be unreadable: %v", err)
	}
	if _, err := s.sort(many(17, entry("a", unreadable), entry("b", unreadable)), 0); err == nil {
		t.Error("more than a tenth is unreadable")
	}
	// The license does not make a stock look worse or better than it is.
	if _, err := s.sort([]Entry{entry("a", func(e *Entry) { e.License = License{} })}, 9); err != nil {
		t.Errorf("a stock whose licenses are all unknown is still a stock: %v", err)
	}
	if _, err := s.sort(nil, 1); err == nil {
		t.Error("an empty answer deletes everything")
	}
	if _, err := s.sort(nil, 0); err != nil {
		t.Errorf("empty from the start: %v", err)
	}
	s.EmptyIsValid = true
	if _, err := s.sort(nil, 1); err != nil {
		t.Errorf("a source for which nothing is an answer: %v", err)
	}
	if _, err := s.sort([]Entry{entry("a", nil), entry("a", nil)}, 0); err == nil {
		t.Error("the same identifier twice")
	}
}

func TestTerms(t *testing.T) {
	for _, terms := range checked {
		if terms.Checked == "" || len(terms.Licenses) == 0 || !strings.HasPrefix(terms.API, "https://") {
			t.Errorf("%s: incomplete terms", terms.Key)
		}
	}
	terms := termsOf(platformKey)
	titles := func(publisher string, activities ...string) int { return len(terms.datasets(publisher, activities)) }
	if titles("2", ActivityCycling) != 2 || titles("2", ActivityAccess) != 1 || titles("2", ActivityCycling, ActivityAccess) != 2 || titles("4", ActivityAccess) != 0 || titles("77") != 0 {
		t.Error("the datasets of a publisher do not follow the activity")
	}
	c := terms.credit(Party{ID: "1", Name: terms.Name}, Party{Name: "Sample district"}, License{byName, byURI}, nil)
	if c.Author.Name != "Sample district" || !c.Required {
		t.Errorf("what the platform publishes itself is credited to the organization behind it: %+v", c)
	}
	if _, digest := mustReadTerms([]byte(`{"sources":[]}`)); digest == termsDigest {
		t.Error("the digest does not follow the file")
	}
}

func TestDigestCoversThePublisher(t *testing.T) {
	first, err := digestOf(Entry{ID: "a", Publisher: Party{ID: "1", Name: "Trail office"}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := digestOf(Entry{ID: "a", Publisher: Party{ID: "2", Name: "Trail office"}})
	if err != nil || first == second {
		t.Errorf("another number of the publisher is no change: %v", err)
	}
}
