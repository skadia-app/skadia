package workshop

// Subjects of the review points a takeover leaves behind. The timeline and
// the review list a point by its subject.
const (
	LegacyMountPoint    = "mount"
	LegacyStatusPoint   = "status"
	LegacyBalancePoint  = "balance"
	LegacyCostPoint     = "cost"
	LegacyRotationPoint = "rotation"
	LegacyServicePoint  = "service"
	LegacyOtherPoint    = "other"
)

// What settles a review point. The client offers exactly this next step.
const (
	LegacyActionMount     = "mount"     // state where the part was mounted, and since when
	LegacyActionStatus    = "status"    // state since when a status applies
	LegacyActionOpening   = "opening"   // record a counter reading
	LegacyActionBooking   = "booking"   // complete or sort the booking
	LegacyActionPositions = "positions" // give mounted parts their positions
	LegacyActionService   = "service"   // correct the maintenance task
	LegacyActionRotation  = "rotation"  // set up the rotation again
	LegacyActionOpen      = "open"      // look at the gear or part
	LegacyActionNone      = "none"      // nothing: the evidence was only repeated
)

// LegacyPoint describes a review point by its code.
type LegacyPoint struct {
	Subject string
	Action  string
}

// LegacyPointRotation is the rotation a review point is about, as the older
// records describe it. Its settings can be used to set it up again.
type LegacyPointRotation struct {
	ID        string            `json:"id"`
	Name      string            `json:"name,omitempty"`
	MemberIDs []string          `json:"memberIds"`
	Interval  *RotationInterval `json:"interval,omitempty"`
	// PartID names the member the point is about, if it is about one.
	PartID string `json:"partId,omitempty"`
}

// LegacyPositionsUnresolved names gear, or an assembly in storage, whose
// layout has a place for mounted parts that hold none yet.
const LegacyPositionsUnresolved = "positions_unresolved"

// LegacyUnfitPlace names a part recorded where its type does not go, such as a
// bike part on shoes. The takeover keeps the place and its usage; correcting
// one of the types or stating another place settles the point.
const LegacyUnfitPlace = "unfit_place"

var legacyPoints = map[string]LegacyPoint{
	"invalid_location":          {LegacyMountPoint, LegacyActionMount},
	"invalid_swap":              {LegacyMountPoint, LegacyActionMount},
	"missing_counterpart":       {LegacyMountPoint, LegacyActionMount},
	"missing_predecessor_start": {LegacyMountPoint, LegacyActionMount},
	"missing_removal":           {LegacyMountPoint, LegacyActionMount},
	"overlap":                   {LegacyMountPoint, LegacyActionMount},
	"slot_conflict":             {LegacyMountPoint, LegacyActionMount},
	"swap_conflict":             {LegacyMountPoint, LegacyActionMount},
	"mount_conflict":            {LegacyMountPoint, LegacyActionMount},
	"parent_conflict":           {LegacyMountPoint, LegacyActionMount},
	"parent_cycle":              {LegacyMountPoint, LegacyActionMount},
	"unconfirmed_mount":         {LegacyMountPoint, LegacyActionMount},
	LegacyUnfitPlace:            {LegacyMountPoint, LegacyActionMount},
	LegacyPositionsUnresolved:   {LegacyMountPoint, LegacyActionPositions},
	// The same record stored twice counts once.
	"duplicate_location": {LegacyMountPoint, LegacyActionNone},
	"duplicate_swap":     {LegacyMountPoint, LegacyActionNone},

	"status_conflict":          {LegacyStatusPoint, LegacyActionStatus},
	"activity_status_conflict": {LegacyStatusPoint, LegacyActionStatus},

	"balance_conflict": {LegacyBalancePoint, LegacyActionOpening},
	LegacyInvalidTotal: {LegacyBalancePoint, LegacyActionOpening},

	"cost_review":   {LegacyCostPoint, LegacyActionBooking},
	"cost_currency": {LegacyCostPoint, LegacyActionBooking},
	"cost_date":     {LegacyCostPoint, LegacyActionBooking},

	"rotation_conflict":              {LegacyRotationPoint, LegacyActionRotation},
	"rotation_history_incomplete":    {LegacyRotationPoint, LegacyActionOpen},
	"rotation_position_unresolved":   {LegacyRotationPoint, LegacyActionRotation},
	"rotation_position_conflict":     {LegacyRotationPoint, LegacyActionRotation},
	"rotation_interval_unresolved":   {LegacyRotationPoint, LegacyActionRotation},
	"rotation_membership_unresolved": {LegacyRotationPoint, LegacyActionRotation},
	"rotation_order_unresolved":      {LegacyRotationPoint, LegacyActionRotation},

	"service_definition_incomplete": {LegacyServicePoint, LegacyActionService},
	"invalid_service_interval":      {LegacyServicePoint, LegacyActionService},
	"repeated_service_completion":   {LegacyServicePoint, LegacyActionService},

	"unconfirmed_item": {LegacyOtherPoint, LegacyActionOpen},
}

// LegacyPointOf describes the review point with the given code.
func LegacyPointOf(code string) LegacyPoint {
	if point, ok := legacyPoints[code]; ok {
		return point
	}
	return LegacyPoint{Subject: LegacyOtherPoint, Action: LegacyActionOpen}
}

// Described returns the point with its subject and with the action that
// settles it. A place is stated for a part, so a point about the gear of a
// swap opens that gear.
func (c LegacyConflict) Described() LegacyConflict {
	point := LegacyPointOf(c.Code)
	c.Subject, c.Action = point.Subject, point.Action
	if c.Action == LegacyActionMount && c.Target.Kind != PartTarget {
		c.Action = LegacyActionOpen
	}
	return c
}
