package workshop

import (
	"cmp"
	"errors"
	"fmt"
	"math/bits"
	"slices"
	"strconv"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/currencies"
)

// Amounts of a receipt are whole numbers of the smallest unit of its currency,
// so that what is divided adds up again exactly.

// MaxReceiptUnits is the largest amount a receipt can state, in hundredths. The
// document that proves it stores no larger one.
const MaxReceiptUnits = 99_999_999_99

var (
	ErrReceiptAmount = errors.New("not an amount of the currency")
	// ErrReceiptDiscount means that the discount exceeds what it applies to.
	ErrReceiptDiscount = errors.New("the discount exceeds the sum of the lines")
	// ErrReceiptTax means that the tax has nothing it could belong to.
	ErrReceiptTax = errors.New("the tax has no amounts to be divided among")
)

// ReceiptDifferenceError means that the parts of a receipt do not add up.
type ReceiptDifferenceError struct {
	Units int64 // the parts minus the stated total
}

func (e *ReceiptDifferenceError) Error() string {
	return fmt.Sprintf("the parts of the receipt differ from its total by %d", e.Units)
}

// ReceiptUnits reads a decimal amount as units of a currency with at most two
// decimal places.
func ReceiptUnits(amount, currency string) (int64, error) {
	digits := currencies.Digits(currency)
	whole, fraction, _ := strings.Cut(amount, ".")
	fraction = strings.TrimRight(fraction, "0")
	if digits > 2 || len(fraction) > digits || !decimalDigits(whole, 15) || fraction != "" && !decimalDigits(fraction, digits) {
		return 0, ErrReceiptAmount
	}
	units, err := strconv.ParseInt(whole+fraction+strings.Repeat("0", digits-len(fraction)), 10, 64)
	if err != nil || units > MaxReceiptUnits || digits == 0 && units > MaxReceiptUnits/100 {
		return 0, ErrReceiptAmount
	}
	return units, nil
}

// ReceiptDecimal writes units as the ledger spells an amount.
func ReceiptDecimal(units int64, currency string) string {
	digits := currencies.Digits(currency)
	text := fmt.Sprintf("%0*d", digits+1, units)
	amount := text[:len(text)-digits]
	if fraction := strings.TrimRight(text[len(text)-digits:], "0"); fraction != "" {
		amount += "." + fraction
	}
	return amount
}

// ReceiptSums are the amounts of a receipt that belong to no single line.
type ReceiptSums struct{ Total, Discount, Tax, Shipping int64 }

// ReceiptLine is the amount of a line for all its pieces.
type ReceiptLine struct {
	Units  int64
	Pieces int
}

// ReceiptShares is what each piece of each line and the shipping cost.
type ReceiptShares struct {
	Lines    [][]int64
	Shipping int64
}

// Divide takes the discount off the lines and then adds the tax to them and to
// the shipping, in proportion to the amounts.
func (s ReceiptSums) Divide(lines []ReceiptLine) (ReceiptShares, error) {
	var out ReceiptShares
	amounts := make([]int64, len(lines), len(lines)+1)
	var sum int64
	for i, line := range lines {
		if line.Units < 0 || line.Units > MaxReceiptUnits || line.Pieces < 1 {
			return out, ErrReceiptAmount
		}
		amounts[i] = line.Units
		sum += line.Units
	}
	for _, units := range []int64{s.Total, s.Discount, s.Tax, s.Shipping} {
		if units < 0 || units > MaxReceiptUnits {
			return out, ErrReceiptAmount
		}
	}
	if s.Discount > sum {
		return out, ErrReceiptDiscount
	}
	if difference := sum - s.Discount + s.Tax + s.Shipping - s.Total; difference != 0 {
		return out, &ReceiptDifferenceError{difference}
	}
	for i, share := range divide(s.Discount, amounts) {
		amounts[i] -= share
	}
	amounts = append(amounts, s.Shipping)
	if s.Tax > 0 && !slices.ContainsFunc(amounts, func(units int64) bool { return units > 0 }) {
		return out, ErrReceiptTax
	}
	for i, share := range divide(s.Tax, amounts) {
		amounts[i] += share
	}
	out.Shipping = amounts[len(lines)]
	for i, line := range lines {
		pieces := slices.Repeat([]int64{1}, line.Pieces)
		out.Lines = append(out.Lines, divide(amounts[i], pieces))
	}
	return out, nil
}

// divide splits total in proportion to the weights. The units that rounding down
// leaves go to the largest remainders, and among equal ones to the first. total
// must be zero if all weights are.
func divide(total int64, weights []int64) []int64 {
	shares, rests := make([]int64, len(weights)), make([]uint64, len(weights))
	var sum, given uint64
	for _, w := range weights {
		sum += uint64(w)
	}
	if total == 0 {
		return shares
	}
	order := make([]int, len(weights))
	for i, w := range weights {
		high, low := bits.Mul64(uint64(total), uint64(w))
		var share uint64
		share, rests[i] = bits.Div64(high, low, sum)
		shares[i], order[i] = int64(share), i
		given += share
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(rests[b], rests[a]) })
	for _, i := range order[:uint64(total)-given] {
		shares[i]++
	}
	return shares
}
