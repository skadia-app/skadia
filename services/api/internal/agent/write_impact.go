package agent

// WriteImpact is the resolved impact of one prepared write: whether it
// deletes data, whether it acts broadly, and how many objects it touches.
// The write-trust decision reads it.
type WriteImpact struct {
	RequireManualConfirm bool
	Destructive          bool
	Broad                bool
	// Objects is the number of objects the prepared write touches; it only
	// counts when ObjectsKnown is true.
	Objects      int
	ObjectsKnown bool
}
