package workshop

// Operations maps each editable posting or receipt to its current version.
// Imported records have no operation until their first correction.
type CostLedger struct {
	Ledger
	Operations        map[string]string
	ReceiptOperations map[string]string
	active            map[string]CostPosting
}
