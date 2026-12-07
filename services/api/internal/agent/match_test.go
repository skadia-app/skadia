package agent

import "testing"

func TestNormalizeQueryNFC(t *testing.T) {
	// Decomposed "a\u0308" (NFD) must normalize to composed "ä" (NFC).
	nfd := "A\u0308ndere meine Aktivita\u0308t"
	got := normalizeQuery(nfd)
	want := "ändere meine aktivität"
	if got != want {
		t.Fatalf("normalizeQuery(%q) = %q, want %q", nfd, got, want)
	}
}

func TestWordAndBoundaryMatchers(t *testing.T) {
	q := normalizeQuery("Wie weit ist der Weg wegen meiner Bewegung auf dem Segment?")
	if !hasWord(q, "weg") {
		t.Fatal("expected exact word 'weg'")
	}
	if hasWord(q, "wegen") != true {
		t.Fatal("expected exact word 'wegen'")
	}
	if hasWord(q, "pr") {
		t.Fatal("unexpected match for 'pr'")
	}
	if hasWordSuffix(normalizeQuery("Das war wegen der Bewegung"), "weg", 6, "wegen", "bewegung", "bewegen", "abwegig", "überwiegend", "ueberwiegend") {
		t.Fatal("excluded suffix word should not match")
	}
	if !hasWordSuffix(normalizeQuery("Finde einen schoenen Rundweg"), "weg", 6, "wegen", "bewegung") {
		t.Fatal("expected suffix match for Rundweg")
	}
	if hasWord(normalizeQuery("Wie viel bin ich im April gelaufen?"), "pr") {
		t.Fatal("'pr' must not match inside 'April'")
	}
	if hasWord(normalizeQuery("Was ist mein Sport?"), "ort") {
		t.Fatal("'ort' must not match inside 'Sport'")
	}
	if hasWord(normalizeQuery("Wann war der letzte Marathon?"), "rad") {
		t.Fatal("'rad' must not match inside 'Marathon'")
	}
}

func TestHasGermanLakeWord(t *testing.T) {
	for _, wantTrue := range []string{
		"Plane eine Route an einem See vorbei",
		"Direkte Route zum Waldsee",
		"Welche Seen habe ich besucht?",
		"Was ist am See los?",
	} {
		if !hasGermanLakeWord(normalizeQuery(wantTrue)) {
			t.Errorf("hasGermanLakeWord(%q) = false, want true", wantTrue)
		}
	}
	for _, wantFalse := range []string{
		"Can I see my last run?",
		"Let me see all activities from May",
		"Have you seen my heart rate?",
		"Please oversee the training plan",
		"Die lange Chaussee entlang",
		"Meine kleine Odyssee gestern",
	} {
		if hasGermanLakeWord(normalizeQuery(wantFalse)) {
			t.Errorf("hasGermanLakeWord(%q) = true, want false", wantFalse)
		}
	}
}

func TestHasGearWatchWord(t *testing.T) {
	if hasGearWatchWord(normalizeQuery("Wie war das Wetter an diesem GPS-Punkt um 14 Uhr?")) {
		t.Fatal("'14 Uhr' must not match gear watch")
	}
	if hasGearWatchWord(normalizeQuery("Start um 8:30 Uhr")) {
		t.Fatal("'8:30 Uhr' must not match gear watch")
	}
	if !hasGearWatchWord(normalizeQuery("Wie viele km hat meine Uhr?")) {
		t.Fatal("'meine Uhr' should match gear watch")
	}
	if !hasGearWatchWord(normalizeQuery("Lege meine neue Sportuhr an")) {
		t.Fatal("'Sportuhr' should match gear watch")
	}
}

func TestHasTagContext(t *testing.T) {
	for _, wantFalse := range []string{
		"Wie viele Kilometer laufe ich pro Tag?",
		"Was habe ich am Tag danach gemacht?",
		"Ich trainiere jeden Tag",
		"Einen guten Tag noch",
		"Lösche die doppelte Aktivität vom selben Tag",
		"Lösche den Lauf von dem Tag, an dem es regnete",
		"Entferne das Foto über diesen Tag",
	} {
		if hasTagContext(normalizeQuery(wantFalse)) {
			t.Errorf("hasTagContext(%q) = true, want false", wantFalse)
		}
	}
	for _, wantTrue := range []string{
		"Fuege Tag Kurz bei allen Radfahrten hinzu",
		"Erstelle einen neuen Tag Intervall",
		"Lösche den Tag Alt",
		"Benenne den Tag Pendeln um",
		"Zeige mir alle Tags",
		"Tag umbenennen",
		"Zeige pro Tag alle Aktivitäten mit Tag Pendeln",
	} {
		if !hasTagContext(normalizeQuery(wantTrue)) {
			t.Errorf("hasTagContext(%q) = false, want true", wantTrue)
		}
	}
}
