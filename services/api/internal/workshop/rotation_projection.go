package workshop

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

type RotationPartEvidence struct {
	Number       int64
	Openings     map[Metric]Opening
	LifetimeGaps map[Metric]bool
}

type RotationSpanEvidence struct {
	MountStart   time.Time // Earlier when only the position was documented later.
	Confirmed    map[Metric]float64
	StartUnknown bool // The span starts at the earliest evidence, after the physical installation.
}

// RotationInput is one effective account snapshot. SpanEvidence is called
// with the full effective span so confirmations stay bound to the exact
// installation interval. Measurements holds the readings at AsOf; a warning
// of any series of a part counts.
type RotationInput struct {
	AsOf         time.Time
	Groups       []RotationGroup
	Timeline     Timeline
	Lifecycle    Lifecycle
	Usage        UsageIndex
	Registry     catalog.Registry
	Definitions  map[Target]AssemblyDefinition
	Parts        map[string]RotationPartEvidence
	SpanEvidence func(Span) RotationSpanEvidence
	Measurements []MeasurementStatus
}

type RotationView struct {
	RotationGroup
	Rows               []RotationMemberView `json:"rows"`
	ActivePartID       string               `json:"activePartId,omitempty"`
	OccupantPartID     string               `json:"occupantPartId,omitempty"`
	OccupantGroupID    string               `json:"occupantGroupId,omitempty"`
	CanEnrollOccupant  bool                 `json:"canEnrollOccupant"`
	LastMountedPartID  string               `json:"lastMountedPartId,omitempty"`
	NextPartID         string               `json:"nextPartId,omitempty"`
	NextAction         string               `json:"nextAction"`
	PartType           string               `json:"partType,omitempty"`
	NoSuggestionReason string               `json:"noSuggestionReason,omitempty"`
	Paused             bool                 `json:"paused"`
}

type RotationMemberView struct {
	PartID         string                   `json:"partId"`
	Number         int64                    `json:"number,omitempty"`
	State          string                   `json:"state"`
	Availability   Availability             `json:"availability"`
	StorageSince   time.Time                `json:"storageSince,omitzero"`
	Installation   *Span                    `json:"installation,omitempty"`
	StartUnknown   bool                     `json:"startUnknown,omitempty"`
	InstallUsage   map[Metric]RotationUsage `json:"installUsage,omitempty"`
	Lifetime       map[Metric]RotationUsage `json:"lifetime"`
	MeasurementKey string                   `json:"measurementKey,omitempty"`
	Measurement    *MeasurementStatus       `json:"measurement,omitempty"`
	Progress       *RotationInstallProgress `json:"progress,omitempty"`
	Candidate      RotationCandidate        `json:"candidate"`
}

type RotationUsage struct {
	ComparisonMetric
	Source CounterSource `json:"source"`
}

type RotationInstallProgress struct {
	RotationInterval
	// State applies the common due rule to the mounted member.
	State     DueState `json:"state,omitempty"`
	Minimum   float64  `json:"minimum"`
	Fraction  float64  `json:"fraction"`
	Complete  bool     `json:"complete"`
	Due       bool     `json:"due"`
	Remaining *float64 `json:"remaining,omitempty"`
	Overrun   float64  `json:"overrun,omitempty"`
	Unclear   bool     `json:"unclear"`
	// Forecast estimates, for the mounted member only, when the interval is
	// reached at the recent rate of use, or says how much use is still
	// missing for an estimate.
	Forecast *TaskForecast `json:"forecast,omitempty"`
}

type RotationCandidate struct {
	Selectable    bool            `json:"selectable"`
	Reasons       []string        `json:"reasons,omitempty"`
	Confirmations []string        `json:"confirmations,omitempty"`
	Compatibility []AssemblyIssue `json:"compatibility,omitempty"`
}

func (c RotationCandidate) Suggested() bool {
	return c.Selectable && len(c.Confirmations) == 0
}

type rotationSpans struct {
	currentByPart     map[string]Span
	currentByPosition map[rotationPosition]Span
	occupied          map[rotationPosition]bool
	closedByPart      map[string]Span
	previousByGroup   map[string]Span
	groupByPart       map[string]string
	measurements      map[Target]map[string]MeasurementStatus
	warnings          map[Target]bool
}

// ProjectRotations derives today's turn from mounts, even when the last
// operation used the regular workshop transfer or replacement workflow.
func ProjectRotations(input RotationInput) ([]RotationView, error) {
	if input.AsOf.IsZero() {
		return nil, fmt.Errorf("missing rotation evaluation time")
	}
	if err := validateRotations(input.Groups); err != nil {
		return nil, err
	}
	index, err := indexRotationSpans(input)
	if err != nil {
		return nil, err
	}
	out := make([]RotationView, 0, len(input.Groups))
	for _, group := range input.Groups {
		row, err := input.projectGroup(group, index)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, nil
}

func indexRotationSpans(input RotationInput) (rotationSpans, error) {
	x := rotationSpans{
		currentByPart: make(map[string]Span), currentByPosition: make(map[rotationPosition]Span),
		occupied:     make(map[rotationPosition]bool),
		closedByPart: make(map[string]Span), previousByGroup: make(map[string]Span),
		groupByPart:  make(map[string]string),
		measurements: make(map[Target]map[string]MeasurementStatus),
		warnings:     make(map[Target]bool),
	}
	positions := make(map[rotationPosition]string, len(input.Groups))
	for _, g := range input.Groups {
		positions[g.position()] = g.ID
		for _, id := range g.MemberIDs {
			x.groupByPart[id] = g.ID
		}
	}
	for _, m := range input.Measurements {
		if m.Target.Kind != PartTarget {
			continue
		}
		measurements := x.measurements[m.Target]
		if measurements == nil {
			measurements = make(map[string]MeasurementStatus)
			x.measurements[m.Target] = measurements
		}
		measurements[m.Key] = m
		x.warnings[m.Target] = x.warnings[m.Target] || m.Warning
	}
	for _, s := range input.Timeline.Effective {
		if s.Start.After(input.AsOf) {
			continue
		}
		pos := rotationPosition{s.GearID, s.Position}
		if s.End.IsZero() || s.End.After(input.AsOf) {
			x.currentByPart[s.PartID] = s
			x.occupied[pos] = true
			if positions[pos] != "" {
				if x.currentByPosition[pos].PartID != "" {
					return rotationSpans{}, fmt.Errorf("rotation position %q has overlapping mounts", s.Position)
				}
				x.currentByPosition[pos] = s
			}
			continue
		}
		if laterRotationEnd(s, x.closedByPart[s.PartID]) {
			x.closedByPart[s.PartID] = s
		}
		if groupID := positions[pos]; groupID != "" && x.groupByPart[s.PartID] == groupID && laterRotationEnd(s, x.previousByGroup[groupID]) {
			x.previousByGroup[groupID] = s
		}
	}
	// A direct installation with an end at the same instant is a real
	// operation, even though no activity can begin during it.
	for _, d := range input.Timeline.Direct {
		if d.End.IsZero() || !d.Start.Equal(d.End) || d.End.After(input.AsOf) {
			continue
		}
		pos := rotationPosition{d.GearID, d.Slot}
		if groupID := positions[pos]; groupID != "" && x.groupByPart[d.PartID] == groupID && !d.End.Before(x.previousByGroup[groupID].End) {
			x.previousByGroup[groupID] = Span{PartID: d.PartID, GearID: d.GearID, Position: d.Slot, Start: d.Start, End: d.End}
		}
	}
	return x, nil
}

func laterRotationEnd(a, b Span) bool {
	return cmp.Or(a.End.Compare(b.End), a.Start.Compare(b.Start)) > 0
}

func (in RotationInput) projectGroup(group RotationGroup, x rotationSpans) (RotationView, error) {
	parent := in.Definitions[Target{GearTarget, group.GearID}].withCatalogLayout(in.Registry)
	slot, knownSlot := rotationSlot(in.Registry, parent, group.Position)
	positionAvailable := knownSlot && slot.Availability(parent.Options) != "excluded"
	if positionAvailable && slot.Alternative != "" {
		positionAvailable = !slices.ContainsFunc(parent.Template.Slots, func(other catalog.WorkshopSlot) bool {
			return other.Key != slot.Key && other.Alternative == slot.Alternative && x.occupied[rotationPosition{group.GearID, other.Key}]
		})
	}
	gearState := in.Lifecycle.At(Target{GearTarget, group.GearID}, in.AsOf).State
	occupant := x.currentByPosition[group.position()]
	parent = in.withRotationSpeed(parent, slot, group, occupant.PartID)
	owner := x.groupByPart[occupant.PartID]
	view := RotationView{
		RotationGroup: group.copy(), OccupantPartID: occupant.PartID, OccupantGroupID: owner,
		LastMountedPartID: x.previousByGroup[group.ID].PartID,
		Rows:              make([]RotationMemberView, 0, len(group.MemberIDs)),
		NextAction:        "mount",
		PartType:          slot.ComponentType,
	}
	if owner == group.ID {
		view.ActivePartID = occupant.PartID
		view.NextAction = "replace"
	}
	if occupant.PartID != "" && view.ActivePartID == "" {
		part := in.Definitions[Target{PartTarget, occupant.PartID}]
		view.CanEnrollOccupant = positionAvailable && rotationType(in.Registry, part) && part.matches(in.Registry, slot.ComponentType)
	}
	view.Paused = !positionAvailable || gearState == StatusStored || gearState == StatusRetired ||
		(occupant.PartID != "" && view.ActivePartID == "")
	for _, id := range group.MemberIDs {
		row, err := in.projectMember(view, parent, positionAvailable, gearState, id, x)
		if err != nil {
			return RotationView{}, err
		}
		view.Rows = append(view.Rows, row)
	}
	slices.SortFunc(view.Rows, func(a, b RotationMemberView) int {
		return cmp.Or(cmp.Compare(rotationActiveOrder(a.State), rotationActiveOrder(b.State)), compareRotationNumber(a, b))
	})
	view.chooseNext()
	return view, nil
}

// withRotationSpeed gives gear without a number of speeds the one its group
// runs. Joining the group settled it, so no later swap asks for it again.
func (in RotationInput) withRotationSpeed(parent AssemblyDefinition, slot catalog.WorkshopSlot, group RotationGroup, occupant string) AssemblyDefinition {
	if _, configured := parent.Numbers[slot.SpeedAttribute]; configured {
		return parent
	}
	var mounted, members []AssemblyDefinition
	for _, id := range group.MemberIDs {
		d := in.Definitions[Target{PartTarget, id}].resolve(in.Registry)
		members = append(members, d)
		if id == occupant {
			mounted = append(mounted, d)
		}
	}
	if speeds := rotationSpeed(slot, parent, mounted, members); speeds != 0 {
		numbers := maps.Clone(parent.Numbers)
		if numbers == nil {
			numbers = map[string]float64{}
		}
		numbers[slot.SpeedAttribute] = speeds
		parent.Numbers = numbers
	}
	return parent
}

func rotationActiveOrder(state string) int {
	if state == "mountedHere" {
		return 0
	}
	return 1
}

func (in RotationInput) projectMember(view RotationView, parent AssemblyDefinition, positionAvailable bool, gearState, id string, x rotationSpans) (RotationMemberView, error) {
	target := Target{PartTarget, id}
	part := in.Definitions[target].resolve(in.Registry)
	evidence := in.Parts[id]
	row := RotationMemberView{PartID: id, Number: evidence.Number, Availability: in.Lifecycle.At(target, in.AsOf)}
	if part.Defaults != nil {
		row.MeasurementKey = part.Defaults.RotationMeasurement
	}
	history := in.Lifecycle.statuses[target]
	startedNew := len(history) > 0 && !history[0].At.After(in.AsOf) && history[0].State == StatusNew
	row.State = rotationMemberState(row.Availability, view.ActivePartID == id)
	if row.Availability.Free {
		row.StorageSince = in.Lifecycle.rotationStorageSince(target, in.AsOf)
	}
	if m, ok := x.measurements[target][row.MeasurementKey]; ok {
		row.Measurement = &m
	}
	row.Candidate = in.rotationCandidate(row, parent, part, view.Position, positionAvailable, gearState, x.warnings[target])
	asOfEnd := in.AsOf.Add(time.Nanosecond)
	var err error
	row.Lifetime, err = in.rotationUsage(CounterQuery{
		Target: target, Mode: Lifetime, End: asOfEnd,
		Openings: evidence.Openings, Gaps: evidence.LifetimeGaps,
	})
	if err != nil {
		return RotationMemberView{}, err
	}
	span := x.closedByPart[id]
	active := view.ActivePartID == id
	if active {
		span = x.currentByPart[id]
	}
	if span.Start.IsZero() {
		direct := in.Lifecycle.direct[id]
		if startedNew && row.Availability.Free && (len(direct) == 0 || direct[0].Start.After(in.AsOf)) {
			row.State = "neverMounted"
		} else if row.Availability.Free {
			// A stored chain can have an incomplete mount history.
			row.State = "unknownInstallation"
		}
		return row, nil
	}
	var intervalEvidence RotationSpanEvidence
	if in.SpanEvidence != nil {
		intervalEvidence = in.SpanEvidence(span)
	}
	// Occupancy uses the real position spans. Usage and reminders include
	// earlier rides on this uninterrupted mounting, before its slot was known.
	position := span.Position
	if start := intervalEvidence.MountStart; !start.IsZero() && start.Before(span.Start) {
		span.Start, position = start, ""
	}
	row.StartUnknown = intervalEvidence.StartUnknown
	end := span.End
	if active {
		end = asOfEnd
		span.End = time.Time{}
	}
	row.Installation = &span
	row.InstallUsage, err = in.rotationUsage(CounterQuery{
		Target: target, Mode: Running, Start: span.Start, End: end, GearID: span.GearID, Position: position,
		Openings: evidence.Openings, Confirmed: intervalEvidence.Confirmed, StartUnknown: intervalEvidence.StartUnknown,
	})
	if err != nil {
		return RotationMemberView{}, err
	}
	if view.Interval != nil {
		row.Progress = rotationProgress(*view.Interval, row.InstallUsage[view.Interval.Metric], active, view.Paused)
	}
	return row, nil
}

func rotationMemberState(a Availability, active bool) string {
	switch {
	case active:
		return "mountedHere"
	case a.GearID != "":
		return "mountedElsewhere"
	case a.ParentID != "":
		return "attachedToAssembly"
	default:
		return a.State
	}
}

func (l Lifecycle) rotationStorageSince(target Target, at time.Time) time.Time {
	var since time.Time
	free := false
	for _, s := range l.statuses[target] {
		if s.At.After(at) {
			break
		}
		nextFree := s.State == StatusNew || s.State == StatusStored
		if nextFree && !free {
			since = s.At
		}
		free = nextFree
	}
	for _, d := range slices.Backward(l.direct[target.ID]) {

		if !d.End.IsZero() && !d.End.After(at) {
			if d.End.After(since) {
				since = d.End
			}
			break
		}
	}
	return since
}

func (in RotationInput) rotationUsage(q CounterQuery) (map[Metric]RotationUsage, error) {
	counters, err := in.Usage.Counters(q)
	if err != nil {
		return nil, err
	}
	result := make(map[Metric]RotationUsage, len(counters))
	for metric, c := range counters {
		result[metric] = RotationUsage{c.comparison(), c.Source}
	}
	return result, nil
}

func rotationProgress(interval RotationInterval, usage RotationUsage, active, paused bool) *RotationInstallProgress {
	r := &RotationInstallProgress{
		RotationInterval: interval, Minimum: usage.Minimum, Complete: usage.Complete,
		Fraction: min(1, usage.Minimum/interval.Limit),
	}
	if active {
		r.State = dueState(usage.Minimum, interval.Limit, usage.Complete, false)
		reached := r.State == Due || r.State == Overdue
		r.Due = !paused && reached
		r.Unclear = !paused && r.State == Unclear
		r.Overrun = max(0, usage.Minimum-interval.Limit)
		if usage.Complete || reached {
			r.Remaining = new(max(0, interval.Limit-usage.Minimum))
		}
	}
	return r
}

func (in RotationInput) rotationCandidate(row RotationMemberView, parent, part AssemblyDefinition, position string, positionAvailable bool, gearState string, wearWarning bool) RotationCandidate {
	// The group itself decided that an optional position is in use.
	c := RotationCandidate{Compatibility: slices.DeleteFunc(CheckCompatibility(in.Registry, parent, part, position),
		func(i AssemblyIssue) bool { return i.Code == "optionalSlot" })}
	switch {
	case row.State == "mountedHere":
		c.Reasons = append(c.Reasons, "alreadyMounted")
	case row.Availability.GearID != "":
		c.Reasons = append(c.Reasons, "mountedElsewhere")
	case row.Availability.ParentID != "":
		c.Reasons = append(c.Reasons, "attachedToAssembly")
	case !row.Availability.Free:
		c.Reasons = append(c.Reasons, row.Availability.State)
	}
	if !positionAvailable {
		c.Reasons = append(c.Reasons, "positionUnavailable")
	}
	if gearState == StatusRetired {
		c.Reasons = append(c.Reasons, "gearRetired")
	}
	if !rotationType(in.Registry, part) {
		c.Reasons = append(c.Reasons, "ineligibleType")
	}
	for _, issue := range c.Compatibility {
		if issue.Blocking {
			c.Reasons = append(c.Reasons, issue.Code)
		}
	}
	c.Selectable = len(c.Reasons) == 0
	if c.Selectable {
		for _, issue := range c.Compatibility {
			reservation := "unresolvedCompatibility"
			if issue.Code == "unknownSpeed" {
				reservation = issue.Code
			}
			if !slices.Contains(c.Confirmations, reservation) {
				c.Confirmations = append(c.Confirmations, reservation)
			}
		}
		if wearWarning {
			c.Confirmations = append(c.Confirmations, "wearWarning")
		}
	}
	return c
}

// RotationMountChoice supplies the identifiers and cautions for the common
// workshop mount preview. Approval and mount validation remain atomic with
// that preview; a caller must pass the actual occupant even if turn is paused.
type RotationMountChoice struct {
	GearID        string   `json:"gearId"`
	Position      string   `json:"position"`
	OutgoingID    string   `json:"outgoingId,omitempty"`
	IncomingID    string   `json:"incomingId"`
	Confirmations []string `json:"confirmations,omitempty"`
}

func (r RotationView) MountChoice(id string) (RotationMountChoice, error) {
	if id == "" {
		id = r.NextPartID
	}
	for _, row := range r.Rows {
		if row.PartID == id && row.Candidate.Selectable {
			return RotationMountChoice{r.GearID, r.Position, r.OccupantPartID, id, slices.Clone(row.Candidate.Confirmations)}, nil
		}
	}
	return RotationMountChoice{}, fmt.Errorf("no eligible member selected for rotation %q", r.ID)
}

// activeProgress returns the progress of the mounted member. A paused group
// and a member without an interval have none.
func (r RotationView) activeProgress() *RotationInstallProgress {
	i := slices.IndexFunc(r.Rows, func(row RotationMemberView) bool { return row.PartID == r.ActivePartID })
	if r.Paused || i < 0 {
		return nil
	}
	return r.Rows[i].Progress
}

func RotationNotices(views []RotationView) []RotationProgress {
	var progress []RotationProgress
	for _, view := range views {
		if p := view.activeProgress(); p != nil {
			progress = append(progress, RotationProgress{view.ID, Target{PartTarget, view.ActivePartID}, p.Metric, p.Limit, p.Minimum, p.Complete, p.Forecast})
		}
	}
	return progress
}

func compareRotationNumber(a, b RotationMemberView) int {
	switch {
	case a.Number <= 0 && b.Number > 0:
		return 1
	case b.Number <= 0 && a.Number > 0:
		return -1
	}
	return cmp.Or(cmp.Compare(a.Number, b.Number), cmp.Compare(a.PartID, b.PartID))
}

func (r *RotationView) chooseNext() {
	if r.Paused {
		r.NoSuggestionReason = "rotationPaused"
		return
	}
	if len(r.Rows) == 0 {
		r.NoSuggestionReason = "noMembers"
		return
	}
	if len(r.Order) > 0 {
		suggested := make(map[string]bool, len(r.Rows))
		for _, row := range r.Rows {
			suggested[row.PartID] = row.Candidate.Suggested()
		}
		last := cmp.Or(r.ActivePartID, r.LastMountedPartID)
		start := slices.Index(r.Order, last) + 1
		for i := range len(r.Order) {
			id := r.Order[(start+i)%len(r.Order)]
			if suggested[id] {
				r.NextPartID = id
				return
			}
		}
	} else {
		var oldest *RotationMemberView
		for i := range r.Rows {
			row := &r.Rows[i]
			if !row.Candidate.Suggested() {
				continue
			}
			if oldest == nil || cmp.Or(row.StorageSince.Compare(oldest.StorageSince), compareRotationNumber(*row, *oldest)) < 0 {
				oldest = row
			}
		}
		if oldest != nil {
			r.NextPartID = oldest.PartID
			return
		}
	}
	r.NoSuggestionReason = "noEligibleReserve"
}
