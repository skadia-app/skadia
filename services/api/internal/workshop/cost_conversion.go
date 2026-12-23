package workshop

import (
	"math/big"
)

func (e ConversionEvent) decimalAmount() string {
	if e.Amount != "" {
		return e.Amount
	}
	if e.Hundredths != nil {
		return costDecimal(big.NewRat(*e.Hundredths, 100), 2)
	}
	return ""
}

func (e ConversionEvent) differentAmount(other ConversionEvent) bool {
	a, b := e.decimalAmount(), other.decimalAmount()
	if a == "" || b == "" {
		return false
	}
	if normalizeMoney(&a, &e.Currency) != nil || normalizeMoney(&b, &other.Currency) != nil {
		return true
	}
	return a != b
}

func (e ConversionEvent) differentPayer(other ConversionEvent) bool {
	if e.PayerGearID == "" && !e.Storage || other.PayerGearID == "" && !other.Storage {
		return false
	}
	return e.PayerGearID != other.PayerGearID || e.Storage != other.Storage
}
