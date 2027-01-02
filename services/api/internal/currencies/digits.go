package currencies

import "strings"

// The currencies of ISO 4217 that have no smaller unit, and those with one of
// a thousandth. All others have hundredths.
const (
	wholeOnly  = "BIF CLP DJF GNF ISK JPY KMF KRW PYG RWF UGX VND VUV XAF XOF XPF"
	thousandth = "BHD IQD JOD KWD LYD OMR TND"
)

// Digits returns how many decimal places amounts of a known currency have.
func Digits(code string) int {
	switch {
	case strings.Contains(wholeOnly, code):
		return 0
	case strings.Contains(thousandth, code):
		return 3
	}
	return 2
}
