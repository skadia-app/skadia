package graph

import (
	"math"
	"strconv"
	"strings"
)

// MtbScaleMax is the highest stored grade: S6, which nobody is expected to ride.
const MtbScaleMax uint8 = 7

// ParseMtbScale converts an OSM mtb:scale or mtb:scale:uphill value into the
// stored grade: 1..7 for S0..S6, or 0 for unknown. It is the only place that
// interprets the two tags. Of several grades the hardest known one counts.
//
//	"0".."6"     → S0..S6
//	"3+", "3-"   → S3   (the modifier grades within S3)
//	"1.5", "1,5" → S2   (between two grades → the harder one)
//	"1-2", "2;1" → S2   (range or list)
//	"1,3,5"      → S5   (only one comma before a 5 is a decimal one)
//	"2;unknown"  → S2
//	"7", "-1"    → unknown
func ParseMtbScale(s string) uint8 {
	var hardest uint8
	for part := range strings.FieldsFuncSeq(strings.ReplaceAll(s, " ", ""), func(r rune) bool { return r == ';' || r == '/' }) {
		if part[0] == '-' {
			continue // a negative number, no range
		}
		for grade := range strings.SplitSeq(part, "-") {
			if whole, ok := strings.CutSuffix(grade, ",5"); ok && !strings.Contains(whole, ",") {
				grade = whole + ".5"
			}
			for g := range strings.SplitSeq(grade, ",") {
				hardest = max(hardest, parseMtbGrade(g))
			}
		}
	}
	return hardest
}

func parseMtbGrade(s string) uint8 {
	f, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimLeft(s, "Ss"), "+"), 64)
	// Checked on the float, because NaN and large numbers do not survive the
	// conversion.
	if err != nil || !(f >= 0 && f <= float64(MtbScaleMax-1)) {
		return 0
	}
	return uint8(math.Ceil(f)) + 1
}
