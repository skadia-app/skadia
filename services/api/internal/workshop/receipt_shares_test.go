package workshop

import (
	"errors"
	"math/rand/v2"
	"slices"
	"testing"
)

func TestReceiptUnits(t *testing.T) {
	for _, x := range []struct {
		amount, currency string
		units            int64
		decimal          string
	}{
		{"49.90", "EUR", 4990, "49.9"}, {"0", "EUR", 0, "0"}, {"0.05", "CHF", 5, "0.05"}, {"12", "EUR", 1200, "12"},
		{"99999999.99", "EUR", MaxReceiptUnits, "99999999.99"}, {"1250", "JPY", 1250, "1250"}, {"1250.00", "JPY", 1250, "1250"},
		{"99999999", "JPY", 99_999_999, "99999999"}, {"7.500", "EUR", 750, "7.5"},
	} {
		units, err := ReceiptUnits(x.amount, x.currency)
		if err != nil || units != x.units {
			t.Errorf("%s %s: %d, %v", x.amount, x.currency, units, err)
		}
		if got := ReceiptDecimal(units, x.currency); got != x.decimal {
			t.Errorf("%d %s is written %s, want %s", units, x.currency, got, x.decimal)
		}
	}
	for amount, currency := range map[string]string{"12.345": "EUR", "-1": "EUR", "": "EUR", "1e2": "EUR", ".5": "EUR", "1,5": "EUR",
		"12.5": "JPY", "1.5": "KWD", "1": "KWD", "100000000": "EUR", "100000001": "JPY", "9999999999999999999999": "EUR", "+1": "EUR"} {
		if units, err := ReceiptUnits(amount, currency); !errors.Is(err, ErrReceiptAmount) {
			t.Errorf("%q %s: %d, %v", amount, currency, units, err)
		}
	}
}

func TestReceiptDivide(t *testing.T) {
	one := func(units ...int64) (lines []ReceiptLine) {
		for _, u := range units {
			lines = append(lines, ReceiptLine{u, 1})
		}
		return lines
	}
	for name, x := range map[string]struct {
		sums     ReceiptSums
		lines    []ReceiptLine
		want     [][]int64
		shipping int64
	}{
		"only lines":         {ReceiptSums{Total: 300}, one(100, 200), [][]int64{{100}, {200}}, 0},
		"single line":        {ReceiptSums{Total: 100}, one(100), [][]int64{{100}}, 0},
		"free line":          {ReceiptSums{Total: 100}, one(0, 100), [][]int64{{0}, {100}}, 0},
		"all free":           {ReceiptSums{}, one(0, 0), [][]int64{{0}, {0}}, 0},
		"discount":           {ReceiptSums{Total: 270, Discount: 30}, one(100, 200), [][]int64{{90}, {180}}, 0},
		"equal remainders":   {ReceiptSums{Total: 298, Discount: 2}, one(100, 100, 100), [][]int64{{99}, {99}, {100}}, 0},
		"largest remainder":  {ReceiptSums{Total: 9, Discount: 1}, one(1, 9), [][]int64{{1}, {8}}, 0},
		"pieces":             {ReceiptSums{Total: 1000}, []ReceiptLine{{1000, 3}}, [][]int64{{334, 333, 333}}, 0},
		"fewer than pieces":  {ReceiptSums{Total: 2}, []ReceiptLine{{2, 3}}, [][]int64{{1, 1, 0}}, 0},
		"shipping untouched": {ReceiptSums{Total: 590, Discount: 10, Shipping: 500}, one(100), [][]int64{{90}}, 500},
		"tax on shipping":    {ReceiptSums{Total: 1100, Tax: 100, Shipping: 500}, one(500), [][]int64{{550}}, 550},
		"tax after discount": {ReceiptSums{Total: 110, Discount: 100, Tax: 10}, one(100, 100), [][]int64{{55}, {55}}, 0},
		"tax on shipping only": {ReceiptSums{Total: 600, Discount: 100, Tax: 100, Shipping: 500}, one(100),
			[][]int64{{0}}, 600},
		"full discount": {ReceiptSums{Discount: 100}, one(40, 60), [][]int64{{0}, {0}}, 0},
		"largest": {ReceiptSums{Total: MaxReceiptUnits, Discount: MaxReceiptUnits}, one(MaxReceiptUnits, MaxReceiptUnits),
			[][]int64{{MaxReceiptUnits - MaxReceiptUnits/2 - 1}, {MaxReceiptUnits/2 + 1}}, 0},
	} {
		got, err := x.sums.Divide(x.lines)
		if err != nil || got.Shipping != x.shipping || !slices.EqualFunc(got.Lines, x.want, slices.Equal) {
			t.Errorf("%s: %v, %v, want %v and %d", name, got, err, x.want, x.shipping)
		}
	}

	for name, x := range map[string]struct {
		sums  ReceiptSums
		lines []ReceiptLine
		want  error
	}{
		"discount above the sum":    {ReceiptSums{Discount: 101}, one(100), ErrReceiptDiscount},
		"full discount and a tax":   {ReceiptSums{Total: 5, Discount: 100, Tax: 5}, one(100), ErrReceiptTax},
		"tax on free lines":         {ReceiptSums{Total: 5, Tax: 5}, one(0), ErrReceiptTax},
		"negative line":             {ReceiptSums{Total: 90}, one(100, -10), ErrReceiptAmount},
		"negative shipping":         {ReceiptSums{Total: 90, Shipping: -10}, one(100), ErrReceiptAmount},
		"line without a piece":      {ReceiptSums{Total: 100}, []ReceiptLine{{100, 0}}, ErrReceiptAmount},
		"more than a receipt holds": {ReceiptSums{Total: MaxReceiptUnits}, one(MaxReceiptUnits + 1), ErrReceiptAmount},
	} {
		if got, err := x.sums.Divide(x.lines); !errors.Is(err, x.want) {
			t.Errorf("%s: %v, %v, want %v", name, got, err, x.want)
		}
	}
	for total, want := range map[int64]int64{99: 1, 101: -1} {
		_, err := ReceiptSums{Total: total}.Divide(one(100))
		if e, ok := errors.AsType[*ReceiptDifferenceError](err); !ok || e.Units != want {
			t.Errorf("total of %d: %v, want a difference of %d", total, err, want)
		}
	}
}

// Whatever a receipt says, nothing gets lost and no share becomes negative.
func TestReceiptDivideAddsUp(t *testing.T) {
	random := rand.New(rand.NewPCG(7, 11))
	for range 5000 {
		lines, sum := make([]ReceiptLine, 1+random.IntN(50)), int64(0)
		for i := range lines {
			lines[i] = ReceiptLine{random.Int64N(1 + random.Int64N(100_000)), 1 + random.IntN(4)}
			sum += lines[i].Units
		}
		s := ReceiptSums{Discount: random.Int64N(sum + 1), Shipping: random.Int64N(2000)}
		if s.Shipping > 0 || s.Discount < sum {
			s.Tax = random.Int64N(20_000)
		}
		s.Total = sum - s.Discount + s.Tax + s.Shipping
		got, err := s.Divide(lines)
		if err != nil {
			t.Fatal(err)
		}
		all := got.Shipping
		for i, pieces := range got.Lines {
			if len(pieces) != lines[i].Pieces || slices.Min(pieces) < 0 || slices.Max(pieces)-slices.Min(pieces) > 1 {
				t.Fatalf("line %v became %v", lines[i], pieces)
			}
			for _, units := range pieces {
				all += units
			}
		}
		if all != s.Total || got.Shipping < s.Shipping {
			t.Fatalf("%+v of %v gives %d: %+v", s, lines, all, got)
		}
	}
}
