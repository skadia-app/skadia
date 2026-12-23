package workshop

type Target struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

const (
	GearTarget = "gear"
	PartTarget = "part"
)
