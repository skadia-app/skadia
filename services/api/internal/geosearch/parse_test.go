package geosearch

import "testing"

func TestParseQuery(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want parsedQuery
	}{
		{"Example Street", parsedQuery{name: "Example Street"}},
		{"Example Street 4", parsedQuery{name: "Example Street", housenumber: "4"}},
		{"Example Street 12a", parsedQuery{name: "Example Street", housenumber: "12a"}},
		{"Example Street 12 a", parsedQuery{name: "Example Street", housenumber: "12 a"}},
		{"Via Esempio 3/5", parsedQuery{name: "Via Esempio", housenumber: "3/5"}},
		{"Via Esempio, 3", parsedQuery{name: "Via Esempio", housenumber: "3"}},
		{"12 Rue Exemple", parsedQuery{name: "Rue Exemple", housenumber: "12"}},
		{"Examplestr. 4", parsedQuery{name: "Examplestr", housenumber: "4"}},
		{"Examplestr.4", parsedQuery{name: "Examplestr", housenumber: "4"}},
		{"Examplestr.", parsedQuery{name: "Examplestr"}},
		{"Example Street, Exampletown", parsedQuery{name: "Example Street", locality: "Exampletown"}},
		{"Example Street 4, Exampletown", parsedQuery{name: "Example Street", housenumber: "4", locality: "Exampletown"}},
		{"Example Street 4, 12345 Exampletown", parsedQuery{name: "Example Street", housenumber: "4", postcode: "12345", locality: "Exampletown"}},
		{"Example Street, 1234 Exampletown", parsedQuery{name: "Example Street", postcode: "1234", locality: "Exampletown"}},
		{"Example Street, 1234", parsedQuery{name: "Example Street", postcode: "1234"}},
		{"Example Street, Upper, Exampletown", parsedQuery{name: "Example Street", locality: "Upper Exampletown"}},
		{"Example Street 4 12345 Exampletown", parsedQuery{name: "Example Street", housenumber: "4", postcode: "12345", locality: "Exampletown"}},
		{"Example Street 1234 Exampletown", parsedQuery{name: "Example Street 1234 Exampletown"}},
		{"12345", parsedQuery{postcode: "12345"}},
		{"1234", parsedQuery{postcode: "1234"}},
		{"12345 Exampletown", parsedQuery{postcode: "12345", locality: "Exampletown"}},
		{"1234 Exampletown", parsedQuery{postcode: "1234", locality: "Exampletown"}},
		{"123", parsedQuery{name: "123"}},
		{"B12", parsedQuery{name: "B12"}},
		{", Exampletown", parsedQuery{locality: "Exampletown"}},
	} {
		if got := parseQuery(tc.in); got != tc.want {
			t.Errorf("parseQuery(%q) = %+v, want %+v", tc.in, got, tc.want)
		}
	}
}

func TestParseQueryAddressDetected(t *testing.T) {
	for in, want := range map[string]bool{
		"Example Street":              false,
		"Example Street, Exampletown": false,
		"Example Street 4":            true,
		"12345":                       true,
		"12345 Exampletown":           true,
	} {
		if got := parseQuery(in).addressDetected(); got != want {
			t.Errorf("parseQuery(%q).addressDetected() = %v, want %v", in, got, want)
		}
	}
}
