// Package currencies decides which currency codes amounts may carry.
package currencies

import (
	"slices"
	"strings"
	"sync"

	"golang.org/x/text/currency"
)

// newer lists ISO 4217 codes introduced after the data of the text package.
var newer = []string{"MRU", "SLE", "VED", "VES", "XCG", "ZWG"}

var codes = sync.OnceValue(func() []string {
	all := slices.Clone(newer)
	for _, query := range []currency.QueryIter{currency.Query(), currency.Query(currency.Historical)} {
		for query.Next() {
			all = append(all, query.Unit().String())
		}
	}
	slices.Sort(all)
	return slices.Compact(all)
})

// Known reports whether code is the ISO 4217 code of a currency that is or was
// legal tender. Funds, metals, and testing codes are none.
func Known(code string) bool {
	_, found := slices.BinarySearch(codes(), code)
	return found
}

// Parse reads a code as people write it, in any case and with surrounding
// space. Without a known currency it returns "" and false.
func Parse(text string) (string, bool) {
	if code := strings.ToUpper(strings.TrimSpace(text)); Known(code) {
		return code, true
	}
	return "", false
}
