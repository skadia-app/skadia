package workshop

import (
	"cmp"
	"fmt"
	"slices"
	"time"
)

// NoticeLocation reflects the current effective root. A free part inherits
// categories from its type. A mounted part inherits them from its gear.
type NoticeLocation struct {
	GearID string `json:"gearId,omitempty"`
	// PresumedGearID is the equipment the records name for a part without a
	// proven mount. Its reminders stay listed there.
	PresumedGearID string `json:"presumedGearId,omitempty"`
	// Position is the slot on the gear, which tells apart parts of one name.
	Position   string   `json:"position,omitempty"`
	Categories []string `json:"categories,omitempty"`
	Stored     bool     `json:"stored,omitempty"`
	Retired    bool     `json:"retired,omitempty"`
}

// Supply only the active member of each rotation with an interval. Minimum
// is the supported consumption since installation at the group's position.
type RotationProgress struct {
	ID       string  `json:"id"`
	Target   Target  `json:"target"`
	Metric   Metric  `json:"metric"`
	Limit    float64 `json:"limit"`
	Minimum  float64 `json:"minimum"`
	Complete bool    `json:"complete"`
	// Forecast is the estimate for the interval, for readers in this process.
	Forecast *TaskForecast `json:"-"`
}

// NoticeSet is an in-memory join of evaluated sources and current locations.
type NoticeSet struct {
	Tasks        []TaskStatus
	Measurements []MeasurementStatus
	Rotations    []RotationProgress
	Locations    map[Target]NoticeLocation
	Forecasts    []TaskForecast
}

type NoticeKind string

const (
	TaskNotice        NoticeKind = "task"
	MeasurementNotice NoticeKind = "measurement"
	RotationNotice    NoticeKind = "rotation"
	WearLimit         DueState   = "wearLimit"
)

// NoticeLabel names the task, measurement or rotation behind a notice. Key
// is the default it was created from.
type NoticeLabel struct {
	Name string `json:"name,omitempty"`
	Key  string `json:"key,omitempty"`
}

type Notice struct {
	NoticeLabel
	TargetName string     `json:"targetName,omitempty"`
	GearName   string     `json:"gearName,omitempty"`
	ID         string     `json:"id"`
	Kind       NoticeKind `json:"kind"`
	Target     Target     `json:"target"`
	GearID     string     `json:"gearId,omitempty"`
	Position   string     `json:"position,omitempty"`
	State      DueState   `json:"state"`
	// Stored notices concern stock or equipment in storage. They rank after
	// everything in use.
	Stored    bool      `json:"stored,omitempty"`
	DueAt     time.Time `json:"dueAt,omitzero"`
	Estimated bool      `json:"estimated,omitempty"`
	// DueWindow is the task forecast's range for an estimated DueAt.
	DueWindow *DueWindow `json:"dueWindow,omitempty"`
	// Forecast is the whole estimate of a task or rotation, for readers in
	// this process. The list of notices ranks and shows a rotation without it.
	Forecast    *TaskForecast      `json:"-"`
	Task        *TaskStatus        `json:"task,omitempty"`
	Measurement *MeasurementStatus `json:"measurement,omitempty"`
	Rotation    *RotationProgress  `json:"rotation,omitempty"`
	categories  []string
}

type NoticeFilter string

const (
	FilterOpen        NoticeFilter = "open"
	FilterDue         NoticeFilter = "due"
	FilterSoon        NoticeFilter = "dueSoon"
	FilterMeasurement NoticeFilter = "measurement"
	FilterUnclear     NoticeFilter = "unclear"
	FilterAll         NoticeFilter = "all"
)

type NoticeQuery struct {
	GearID   string       `json:"gearId,omitempty"`
	Target   *Target      `json:"target,omitempty"`
	Category string       `json:"category,omitempty"`
	Filter   NoticeFilter `json:"filter,omitempty"`
	Offset   int          `json:"offset,omitempty"`
	Limit    int          `json:"limit,omitempty"`
}

// NoticeCounts counts the notices of a page's gear or target before the
// list filter and category apply. Open, Tasks, Measurements, Rotations and
// Parts count open notices; All, Due, DueSoon, Current and Unclear count
// every notice kind by the filter or state of the same name, so each list
// filter has its count. Due covers everything that needs work now: overdue
// and due notices and reached wear limits. Stored is the share of Due that
// concerns stock.
type NoticeCounts struct {
	Open         int `json:"open"`
	Tasks        int `json:"tasks"`
	Measurements int `json:"measurements"`
	Rotations    int `json:"rotations"`
	Parts        int `json:"parts"`
	Unclear      int `json:"unclear"`
	All          int `json:"all"`
	Due          int `json:"due"`
	DueSoon      int `json:"dueSoon"`
	Current      int `json:"current"`
	Stored       int `json:"stored"`
}

type NoticePage struct {
	Counts  NoticeCounts `json:"counts"`
	First   *Notice      `json:"first,omitempty"`
	Matches int          `json:"matches"`
	Rows    []Notice     `json:"rows"`
}

type NoticeBoard struct {
	rows      []Notice
	byTarget  map[Target][]int
	recurring map[Target]bool
}

// BuildNotices groups one immutable account snapshot by stable source ID.
// Reuse this board across cards, detail headers and filtered lists.
func BuildNotices(input NoticeSet) (NoticeBoard, error) {
	b := NoticeBoard{byTarget: make(map[Target][]int), recurring: make(map[Target]bool)}
	type key struct {
		kind NoticeKind
		id   string
	}
	seen := make(map[key]Target)
	add := func(n Notice) error {
		k := key{n.Kind, n.ID}
		if n.ID == "" || !n.Target.valid() {
			return fmt.Errorf("invalid %s notice", n.Kind)
		}
		if t, ok := seen[k]; ok {
			if t != n.Target {
				return fmt.Errorf("conflicting targets for %s %q", n.Kind, n.ID)
			}
			return nil
		}
		seen[k] = n.Target
		loc := input.Locations[n.Target]
		n.GearID = cmp.Or(loc.GearID, loc.PresumedGearID)
		if n.Target.Kind == GearTarget {
			n.GearID = n.Target.ID
		}
		if n.GearID != "" {
			root := input.Locations[Target{GearTarget, n.GearID}]
			loc.Categories = root.Categories
			loc.Retired = loc.Retired || root.Retired
			loc.Stored = loc.Stored || root.Stored
		}
		if loc.Retired || n.Kind == RotationNotice && (loc.Stored || loc.GearID == "") {
			return nil
		}
		n.categories = loc.Categories
		n.Stored, n.Position = loc.Stored, loc.Position
		b.rows = append(b.rows, n)
		if n.Task != nil && !n.Task.OneOff {
			b.recurring[n.Target] = true
		}
		return nil
	}
	forecasts := make(map[string]TaskForecast, len(input.Forecasts))
	for _, f := range input.Forecasts {
		forecasts[f.TaskID] = f
	}
	for i := range input.Tasks {
		s := &input.Tasks[i]
		switch s.State {
		case Completed:
			continue
		case Current, DueSoon, Due, Overdue, Unclear:
		default:
			return NoticeBoard{}, fmt.Errorf("invalid task status for %q", s.ID)
		}
		n := Notice{ID: s.ID, Kind: TaskNotice, Target: s.Target, State: s.State, Task: s, DueAt: s.DueAt}
		if f, ok := forecasts[s.ID]; ok {
			n.Forecast = &f
			if !f.DueAt.IsZero() {
				n.DueAt, n.Estimated, n.DueWindow = f.DueAt, f.Estimated, f.DueWindow
			}
		}
		if len(s.Conditions) == 0 {
			if s.Primary != -1 || !s.OneOff || s.DueAt.IsZero() {
				return NoticeBoard{}, fmt.Errorf("invalid deadline for %q", s.ID)
			}
		} else {
			if s.Primary < 0 || s.Primary >= len(s.Conditions) {
				return NoticeBoard{}, fmt.Errorf("invalid primary condition for %q", s.ID)
			}
			c := s.Conditions[s.Primary]
			if !validAmount(c.Minimum) || !validAmount(c.Limit) || c.Limit == 0 {
				return NoticeBoard{}, fmt.Errorf("invalid progress for %q", s.ID)
			}
		}
		if err := add(n); err != nil {
			return NoticeBoard{}, err
		}
	}
	for i := range input.Measurements {
		s := &input.Measurements[i]
		if !s.Warning {
			continue
		}
		if s.Latest == nil {
			return NoticeBoard{}, fmt.Errorf("missing warning reading for %q", s.ID)
		}
		if err := add(Notice{ID: s.ID, Kind: MeasurementNotice, Target: s.Target, State: WearLimit, Measurement: s}); err != nil {
			return NoticeBoard{}, err
		}
	}
	for i := range input.Rotations {
		r := &input.Rotations[i]
		if r.Target.Kind != PartTarget || (RotationInterval{r.Metric, r.Limit}).Validate() != nil || !validAmount(r.Minimum) {
			return NoticeBoard{}, fmt.Errorf("invalid rotation progress for %q", r.ID)
		}
		// A rotation in plan is listed like a task in plan: under "all",
		// never as an open notice.
		state := dueState(r.Minimum, r.Limit, r.Complete, false)
		if err := add(Notice{ID: r.ID, Kind: RotationNotice, Target: r.Target, State: state, Rotation: r, Forecast: r.Forecast}); err != nil {
			return NoticeBoard{}, err
		}
	}
	slices.SortFunc(b.rows, compareNotices)
	for i, n := range b.rows {
		b.byTarget[n.Target] = append(b.byTarget[n.Target], i)
	}
	return b, nil
}

// Ranked returns a copy in the same order used for paged responses.
func (b NoticeBoard) Ranked() []Notice { return slices.Clone(b.rows) }

func (n Notice) priority() int {
	if n.State == WearLimit {
		return 1
	}
	if n.State == Unclear && n.reported() != "" {
		return duePriority(DueSoon)*2 + 1
	}
	return duePriority(n.State) * 2
}

// reported is the reminder an earlier record still raises for the notice.
func (n Notice) reported() DueState {
	if n.Task == nil {
		return ""
	}
	return n.Task.Reported
}

func (n Notice) progress() (float64, float64) {
	if n.Rotation != nil {
		return n.Rotation.Minimum, n.Rotation.Limit
	}
	if n.Task != nil && n.Task.Primary >= 0 {
		c := n.Task.Conditions[n.Task.Primary]
		return c.Minimum, c.Limit
	}
	return 0, 0
}

func compareNotices(a, b Notice) int {
	if a.Stored != b.Stored {
		if a.Stored {
			return 1
		}
		return -1
	}
	if p := cmp.Compare(a.priority(), b.priority()); p != 0 {
		return p
	}
	if a.Kind == MeasurementNotice {
		if p := b.Measurement.Latest.At.Compare(a.Measurement.Latest.At); p != 0 {
			return p
		}
	} else {
		if p := cmp.Compare(duePriority(a.reported()), duePriority(b.reported())); p != 0 && a.State == Unclear {
			return p
		}
		// The larger share of the limit is more urgent. A deadline without a
		// limit follows, and a known date comes before none.
		av, al := a.progress()
		bv, bl := b.progress()
		switch {
		case al == 0 && bl == 0:
		case al == 0:
			return 1
		case bl == 0:
			return -1
		default:
			if p := compareProgress(bv, bl, av, al); p != 0 {
				return p
			}
		}
		if a.DueAt.IsZero() != b.DueAt.IsZero() {
			if a.DueAt.IsZero() {
				return 1
			}
			return -1
		}
		if p := a.DueAt.Compare(b.DueAt); p != 0 {
			return p
		}
	}
	return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Kind, b.Kind))
}

func (n Notice) matches(filter NoticeFilter) bool {
	switch filter {
	case FilterOpen, "":
		// An unproven counter hides no reminder that existed before.
		return n.State != Current && (n.State != Unclear || n.reported() != "")
	case FilterDue:
		return n.State == Due || n.State == Overdue || n.State == WearLimit
	case FilterSoon:
		return n.State == DueSoon
	case FilterMeasurement:
		return n.Kind == MeasurementNotice
	case FilterUnclear:
		return n.State == Unclear
	case FilterAll:
		return true
	default:
		return false
	}
}

// MatchesTarget checks today's state even when a historical location was
// used to select the part. Each part can match multiple independent filters.
func (b NoticeBoard) MatchesTarget(target Target, filter NoticeFilter) bool {
	for _, i := range b.byTarget[target] {
		if b.rows[i].matches(filter) {
			return true
		}
	}
	return false
}

func (b NoticeBoard) WithoutInterval(target Target) bool { return !b.recurring[target] }

// Page keeps the current gear/target header independent of list filters.
// Matches counts all filtered rows before applying the page boundaries.
func (b NoticeBoard) Page(q NoticeQuery) (NoticePage, error) {
	if q.Limit == 0 {
		q.Limit = 50
	}
	if q.Offset < 0 || q.Limit < 1 || q.Limit > 200 {
		return NoticePage{}, fmt.Errorf("invalid notice page")
	}
	switch q.Filter {
	case "", FilterAll, FilterOpen, FilterDue, FilterSoon, FilterMeasurement, FilterUnclear:
	default:
		return NoticePage{}, fmt.Errorf("invalid notice filter %q", q.Filter)
	}
	p := NoticePage{Rows: make([]Notice, 0, min(q.Limit, len(b.rows)))}
	parts := make(map[string]bool)
	for i := range b.rows {
		n := &b.rows[i]
		if q.GearID != "" && n.GearID != q.GearID || q.Target != nil && n.Target != *q.Target {
			continue
		}
		if p.First == nil {
			p.First = n
		}
		p.Counts.All++
		switch {
		case n.State == Unclear:
			p.Counts.Unclear++
		case n.matches(FilterDue):
			p.Counts.Due++
			if n.Stored {
				p.Counts.Stored++
			}
		case n.matches(FilterSoon):
			p.Counts.DueSoon++
		case n.State == Current:
			p.Counts.Current++
		}
		if n.matches(FilterOpen) {
			p.Counts.Open++
			if n.Target.Kind == PartTarget {
				parts[n.Target.ID] = true
			}
			switch n.Kind {
			case TaskNotice:
				p.Counts.Tasks++
			case MeasurementNotice:
				p.Counts.Measurements++
			case RotationNotice:
				p.Counts.Rotations++
			}
		}
		if !n.matches(q.Filter) || q.Category != "" && !slices.Contains(n.categories, q.Category) {
			continue
		}
		if p.Matches >= q.Offset && len(p.Rows) < q.Limit {
			p.Rows = append(p.Rows, *n)
		}
		p.Matches++
	}
	p.Counts.Parts = len(parts)
	return p, nil
}

// Summaries reuses the already ranked notices for every equipment card. It
// also names each notice, its target and its gear for account-wide lists.
// A second index orders matching items without issuing a query per card.
func (b NoticeBoard) Summaries(names map[Target]string, labels map[NoticeKind]map[string]NoticeLabel) (map[string]*NoticePage, map[Target]int) {
	grouped := map[string][]Notice{}
	rank := map[Target]int{}
	for i := range b.rows {
		n := &b.rows[i]
		n.TargetName = names[n.Target]
		if n.GearID != "" {
			n.GearName = names[Target{GearTarget, n.GearID}]
		}
		n.NoticeLabel = labels[n.Kind][n.ID]
		if _, exists := rank[n.Target]; !exists {
			rank[n.Target] = i
		}
		if n.GearID != "" {
			grouped[n.GearID] = append(grouped[n.GearID], *n)
		}
	}
	summaries := make(map[string]*NoticePage, len(grouped))
	for gear, rows := range grouped {
		page, _ := (NoticeBoard{rows: rows}).Page(NoticeQuery{Limit: 1})
		page.Rows = nil
		summaries[gear] = &page
	}
	return summaries, rank
}
