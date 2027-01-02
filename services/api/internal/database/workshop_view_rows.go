package database

import (
	"cmp"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// workshopOtherGroup collects parts whose type the catalog does not know.
const workshopOtherGroup = "other"

// Build the part indexes once. Each slice remains in timeline order.
type workshopSelection struct {
	workshopCareIndex
	typeMatches map[workshopTypeKey]bool
	// catalog and registry also know the deleted types of recorded items.
	catalog    gear.AccountCatalog
	registry   catalog.Registry
	typeGroups map[string]string
	*workshopSnapshot
	q         WorkshopQuery
	v         *WorkshopView
	usage     workshopUsage
	effective map[string][]workshop.Span
	direct    map[string][]workshop.DirectSpan
	// firstMounts dates the first use of each part.
	firstMounts  map[string]time.Time
	legacyStarts *workshopMountStarts
	// mounts joins each part's effective spans into its mountings, in
	// order of start; mountList holds all of them, ordered like the
	// effective timeline.
	mounts       map[string][]WorkshopMount
	mountList    []WorkshopMount
	activityGear map[string]bool
	selected     map[workshop.Target]bool
	// posted lists the parts named by the cost view's postings.
	posted       map[string]bool
	zoneLocation *time.Location
	offset       int
	more         bool
}

// selection starts a selection with the catalog for reading the inventory.
func (s *workshopSnapshot) selection(usage workshopUsage, v *WorkshopView) *workshopSelection {
	known := s.projection.WithRecordedTypes(s.catalog)
	return &workshopSelection{workshopSnapshot: s, catalog: known, registry: known.WorkshopCatalog(), usage: usage, v: v}
}

func (s *workshopSnapshot) view(q WorkshopQuery, now time.Time) (WorkshopView, error) {
	var empty WorkshopView
	var redirected string
	if q.Gear != "" {
		if t := s.projection.Merges[workshopGear(q.Gear)]; t.ID != "" {
			redirected, q.Gear = q.Gear, t.ID
		}
	}
	if q.Part != "" {
		if t := s.projection.Merges[workshopPart(q.Part)]; t.ID != "" {
			if redirected == "" {
				redirected = q.Part
			}
			q.Part = t.ID
		}
	}
	if id := s.projection.Redirects[q.Gear]; id != "" {
		if q.Part != "" && q.Part != id {
			return empty, ErrWorkshopTarget
		}
		if redirected == "" {
			redirected = q.Gear
		}
		q.Part, q.Gear, q.View = id, "", "part"
	}
	if err := q.normalize(); err != nil {
		return empty, err
	}
	if q.Gear != "" {
		if _, err := s.resolve(workshop.GearTarget, q.Gear); err != nil {
			return empty, err
		}
	}
	if q.Part != "" {
		if _, err := s.resolve(workshop.PartTarget, q.Part); err != nil {
			return empty, err
		}
	}
	offset, err := s.offset(q)
	if err != nil {
		return empty, err
	}
	v := WorkshopView{RedirectedFrom: redirected,
		Revision: s.revision, Zone: s.zone, Activated: s.takeover != nil, TakenOverAt: s.takeover,
		Now: now, View: q.View, Mount: q.Mount, Section: q.Section,
		Items: []WorkshopRow{}, Positions: []string{}, TypeGroups: []string{}, Intervals: []WorkshopInterval{},
		Operations: []workshop.Operation{}, Evidence: []WorkshopEvidence{},
		Conflicts: []workshop.AssignmentConflict{}, LegacyConflicts: []workshop.LegacyConflict{},
	}
	if err = v.dates(q); err != nil {
		return empty, err
	}
	usage, err := s.usage(s.projection)
	if err != nil {
		return empty, err
	}
	x := s.selection(usage, &v)
	x.q, x.offset = q, offset
	x.selected, x.typeGroups = map[workshop.Target]bool{}, map[string]string{}
	if x.zoneLocation, err = workshop.LoadZone(s.zone); err != nil {
		return empty, err
	}
	if _, known := x.registry.ComponentTypes[q.TypeGroup]; q.TypeGroup != "" && q.TypeGroup != workshopOtherGroup && !known {
		return empty, invalidWorkshop(WorkshopInvalidQuery, nil)
	}
	x.indexMounts()
	x.mountList = sortedMounts(x.mounts)
	x.firstMounts = s.projection.Timeline.FirstMounts()
	if q.Activity != "" {
		x.activityGear = map[string]bool{}
		for _, u := range usage.uses {
			if u.ActivityID == q.Activity && !u.Suppressed && (q.Gear == "" || q.Gear == u.GearID) && (q.Part == "" || u.Target == workshopPart(q.Part)) {
				x.activityGear[u.GearID] = true
				v.AsOf = u.StartedAt
			}
		}
		if len(x.activityGear) == 0 {
			return empty, ErrWorkshopTarget
		}
		// With a named part the activity supplies the instant, while the
		// selected gear (if any) determines the scope of its totals.
		if q.Part != "" {
			x.activityGear = nil
		}
	}
	if err = x.today(); err != nil {
		return empty, err
	}
	if q.View == "costs" || q.View == "compare" {
		v.Costs, err = s.costView(q, v, usage, s.projection.Costs)
		if err != nil {
			return empty, err
		}
		// A posting may name a part that is stored or mounted elsewhere;
		// list it so every posting can show what it was for.
		x.posted = map[string]bool{}
		for _, p := range slices.Concat(v.Costs.Postings, v.Costs.RelatedPurchases) {
			if q.View == "costs" && p.Target.Kind == workshop.PartTarget {
				x.posted[p.Target.ID] = true
			}
		}
	}
	if err = x.rows(); err != nil {
		return empty, err
	}
	if err = x.intervals(); err != nil {
		return empty, err
	}
	if err = x.evidence(); err != nil {
		return empty, err
	}
	for _, issue := range s.anchorIssues {
		if q.Part != "" && issue.Target != workshopPart(q.Part) {
			continue
		}
		if q.Gear != "" && issue.Target != workshopGear(q.Gear) && !x.selected[issue.Target] {
			continue
		}
		v.AnchorIssues = append(v.AnchorIssues, issue)
	}
	x.serviceHistory()
	if err := x.operations(); err != nil {
		return empty, err
	}
	if err := x.audit(); err != nil {
		return empty, err
	}
	if err := x.exchanges(); err != nil {
		return empty, err
	}
	x.changes()
	if err := x.readings(); err != nil {
		return empty, err
	}
	x.conflicts()
	if x.more {
		v.NextCursor, err = s.cursor(q, offset+q.Limit)
		if err != nil {
			return empty, err
		}
	}
	return v, nil
}

func (x *workshopSelection) indexMounts() {
	x.effective = effectiveByPart(x.projection)
	x.mounts = mountsByPart(x.projection, x.effective)
	x.direct = map[string][]workshop.DirectSpan{}
	for _, span := range x.projection.Timeline.Direct {
		x.direct[span.PartID] = append(x.direct[span.PartID], span)
	}
}

func workshopPart(id string) workshop.Target {
	return workshop.Target{Kind: workshop.PartTarget, ID: id}
}

func workshopGear(id string) workshop.Target {
	return workshop.Target{Kind: workshop.GearTarget, ID: id}
}

// Count every match, and only materialize the requested page.
func (x *workshopSelection) include(section string, count *int) bool {
	*count++
	if section != x.q.Section || *count <= x.offset {
		return false
	}
	if *count > x.offset+x.q.Limit {
		x.more = true
		return false
	}
	return true
}

// The spans do not overlap and are ordered by start, then journal order.
func spanIndexAt[T interface{ Window() workshop.Window }](spans []T, at time.Time) int {
	i := sort.Search(len(spans), func(i int) bool { return spans[i].Window().Start.After(at) }) - 1
	if i < 0 || !spans[i].Window().Contains(at) {
		return -1
	}
	return i
}

func spanAt[T interface{ Window() workshop.Window }](spans []T, at time.Time) (T, bool) {
	i := spanIndexAt(spans, at)
	if i < 0 {
		var none T
		return none, false
	}
	return spans[i], true
}

// position names where on its gear a part is mounted at an instant.
func (x *workshopSelection) position(partID string, at time.Time) string {
	span, _ := spanAt(x.effective[partID], at)
	return span.Position
}

func (x *workshopSelection) mountAt(part string, at time.Time) WorkshopMount {
	mount, _ := spanAt(x.mounts[part], at)
	return mount
}

// A meter can change holders without ending its riding interval. Read
// the holder at the requested journal boundary, also for stored assemblies.
func (x *workshopSelection) meterArmSide(d workshop.DirectSpan, at time.Time, order int64) string {
	if d.ParentID == "" || !workshop.IsPowerMeter(x.registry, x.projection.DefinitionAt(workshopPart(d.PartID), at)) {
		return ""
	}
	for _, holder := range x.direct[d.ParentID] {
		if holder.ContainsOrder(at, order) && workshop.IsBikeArmPosition(holder.BikePosition) {
			return holder.BikePosition
		}
	}
	return ""
}

func (x *workshopSelection) location(t workshop.Target, at time.Time) WorkshopLocation {
	loc := WorkshopLocation{Availability: x.projection.Lifecycle.At(t, at)}
	if t.Kind != workshop.PartTarget {
		return loc
	}
	if gear := x.byTarget[t].proposedGear; gear != "" {
		loc.PresumedGearID = gear
	}
	loc.Position = x.position(t.ID, at)
	// Since dates the mounting, which outlasts a position documented later.
	loc.Since = x.mountAt(t.ID, at).Start
	if span, ok := spanAt(x.direct[t.ID], at); ok {
		loc.DirectSince = span.MountedSince()
		loc.Slot = span.Slot
		if loc.GearID == "" {
			loc.Position = cmp.Or(x.meterArmSide(span, at, math.MaxInt64), loc.Position)
		}
		loc.BikePosition, loc.PositionReason = span.BikePosition, span.PositionReason
		loc.NeedsPosition = x.needsPosition(span, at, true)
	}
	return loc
}

// A legacy local name does not prove a side. A dated clarification can
// leave that name empty, even when a template would normally require one.
func (x *workshopSelection) needsPosition(span workshop.DirectSpan, at time.Time, includeCatalog bool) bool {
	if span.BikePosition != "" {
		return false
	}
	part := x.projection.DefinitionAt(workshopPart(span.PartID), at)
	family := workshop.BikePart(x.registry, part)
	if family == workshop.BikeShifter {
		return true
	}
	if span.Slot != "" {
		return false
	}
	parent := x.projection.DefinitionAt(directParent(span), at)
	if family != "" && slices.ContainsFunc(workshop.BikeSlots(x.registry, parent), func(s catalog.WorkshopSlot) bool { return s.Key == family }) {
		return true
	}
	if includeCatalog {
		return workshop.AcceptsPosition(x.registry, parent, part)
	}
	return workshop.OffersPosition(x.registry, parent, part)
}

func directParent(span workshop.DirectSpan) workshop.Target {
	if span.ParentID != "" {
		return workshopPart(span.ParentID)
	}
	return workshopGear(span.GearID)
}

func (x *workshopSelection) matchGear(id string) bool {
	return id != "" && (x.q.Gear == "" || x.q.Gear == id) && (x.activityGear == nil || x.activityGear[id])
}

func (x *workshopSelection) matchSpan(s workshop.Span) bool {
	return x.matchGear(s.GearID) && (x.q.Position == "" || x.q.Position == s.Position)
}

func (x *workshopSelection) group(part string) *workshop.Span {
	var group *workshop.Span
	// Select by the position in effect during the requested time. A later
	// clarification must not assign earlier usage to the new position.
	for _, s := range x.effective[part] {
		if !x.matchSpan(s) {
			continue
		}
		switch x.q.Mount {
		case "current":
			if !s.Window().Contains(x.v.Now) {
				continue
			}
		case "asOf":
			if !s.Window().Contains(x.v.AsOf) {
				continue
			}
		default:
			if !x.v.Range.Overlaps(s.Window()) && (x.v.SecondRange == nil || !x.v.SecondRange.Overlaps(s.Window())) {
				continue
			}
		}
		group = &s
	}
	if group != nil && x.q.Position == "" {
		m := x.mountAt(part, group.Start)
		group.Start, group.End = m.Start, m.End
	}
	return group
}

// typeGroup names the group a part row is listed under in the account
// inventory: the root of its part type, following parent keys as far as the
// catalog knows them, or workshopOtherGroup for an unknown type. Gear rows
// belong to no group.
func (x *workshopSelection) typeGroup(row *WorkshopRow) string {
	if row.Target.Kind != workshop.PartTarget {
		return ""
	}
	if group, ok := x.typeGroups[row.TypeKey]; ok {
		return group
	}
	group := workshopOtherGroup
	if path := catalog.Lineage(x.registry.ComponentTypes, row.TypeKey); len(path) != 0 {
		group = path[len(path)-1]
	}
	x.typeGroups[row.TypeKey] = group
	return group
}

// workshopStatuses are the status filters counted for every item list; "all"
// counts the list without a status filter.
var workshopStatuses = []string{"all", "available", workshop.StatusActive, workshop.StatusNew, workshop.StatusStored,
	workshop.StatusMounted, workshop.StatusRetired, workshop.StatusConsumed, workshop.StatusUnknown}

// workshopStatusMatches applies a status filter to today's location. Retired
// includes consumed parts; available parts are free for mounting.
func workshopStatusMatches(status string, at WorkshopLocation) bool {
	switch status {
	case "", "all":
		return true
	case "available":
		return at.Free
	case workshop.StatusRetired:
		return at.State == workshop.StatusRetired || at.State == workshop.StatusConsumed
	default:
		return at.State == status
	}
}

// matches applies every item filter except the part group and the status,
// which rows() applies separately: each one lists or counts its choices for
// the other filters.
func (x *workshopSelection) matches(row *WorkshopRow, search string) bool {
	q := x.q
	if q.Kind != "" && row.Target.Kind != q.Kind {
		return false
	}
	if q.Category != "" && !slices.Contains(x.locations[row.Target].Categories, q.Category) {
		return false
	}
	if q.Maintenance == "withoutInterval" {
		if !x.board.WithoutInterval(row.Target) {
			return false
		}
	} else if q.Maintenance != "" && q.Maintenance != "all" && !x.board.MatchesTarget(row.Target, workshop.NoticeFilter(q.Maintenance)) {
		return false
	}
	if row.Target.Kind == workshop.GearTarget {
		if q.Gear != "" || q.Part != "" || q.Position != "" || !x.matchGear(row.Target.ID) {
			return false
		}
	} else {
		if q.Part != "" && row.Target.ID != q.Part {
			return false
		}
		if q.Mount == "presumed" && row.Today.PresumedGearID != q.Gear {
			return false
		}
		// A part named by a listed posting appears regardless of the mount filter.
		posted := x.posted[row.Target.ID]
		if !posted && q.Mount == "former" && x.matchGear(row.Today.GearID) {
			return false
		}
		if !posted && q.Mount != "all" && q.Mount != "presumed" && row.Group == nil && (q.View != "part" || q.Gear != "" || q.Position != "" || q.Mount != "period") {
			return false
		}
	}
	if x.matchesIdentity(row.WorkshopItem, search) || strings.Contains(strings.ToLower(row.Scope), search) {
		return true
	}
	contains := func(value string) bool { return strings.Contains(strings.ToLower(value), search) }
	if row.Target.Kind == workshop.PartTarget {
		for _, s := range x.effective[row.Target.ID] {
			if contains(s.Position) || contains(x.byTarget[workshopGear(s.GearID)].Name) {
				return true
			}
		}
	}
	return false
}

func (x *workshopSelection) matchesIdentity(item WorkshopItem, search string) bool {
	if search == "" || x.typeMatches[workshopTypeKey{item.Target.Kind, item.TypeKey}] {
		return true
	}
	contains := func(value string) bool { return strings.Contains(strings.ToLower(value), search) }
	return contains(item.Name) || contains(item.Brand) || contains(item.Model) || contains(item.TypeKey) ||
		item.Target.Kind == workshop.PartTarget && contains("#"+strconv.FormatInt(item.Number, 10))
}

func (x *workshopSelection) rows() error {
	q, v := x.q, x.v
	search := strings.ToLower(strings.TrimSpace(q.Search))
	x.indexTypeMatches(search)
	positions, groups := map[string]bool{}, map[string]bool{}
	v.StatusCounts = make(map[string]int, len(workshopStatuses))
	for _, status := range workshopStatuses {
		v.StatusCounts[status] = 0
	}
	items := x.items
	if q.Maintenance == "due" {
		items = slices.Clone(items)
		slices.SortStableFunc(items, func(a, b WorkshopItem) int { return x.rank[a.Target] - x.rank[b.Target] })
	}
	for _, item := range items {
		if item.Review == workshop.ReviewConverted {
			continue
		}
		t := item.Target
		identity := x.projection.IdentityAt(t, v.AsOf)
		if identity != nil && !v.AsOf.Equal(v.Now) {
			item.Name, item.TypeKey, item.Brand, item.Model = identity.Name, identity.TypeKey, identity.Brand, identity.Model
			item.Attributes, item.Scope, item.PresetGearTypeKey = identity.Attributes, identity.Scope, identity.PresetGearTypeKey
		}
		row := WorkshopRow{WorkshopItem: item, Today: x.location(t, v.Now)}
		if identity != nil {
			row.Links = identity.Links
		}
		if t.Kind == workshop.GearTarget {
			row.Classification = workshop.ClassifyGearType(x.catalog, item.TypeKey)
		} else {
			row.Condition = item.metadata.Condition
			if identity != nil {
				row.Condition = identity.Condition
			}
		}
		row.Age = x.age(item)
		row.At = row.Today
		if !v.AsOf.Equal(v.Now) {
			row.At = x.location(t, v.AsOf)
		}
		if t.Kind == workshop.PartTarget {
			row.Group = x.group(t.ID)
			if q.Part == "" || q.Part == t.ID {
				for _, s := range x.effective[t.ID] {
					if x.matchGear(s.GearID) && s.Position != "" && !positions[s.Position] {
						positions[s.Position] = true
						v.Positions = append(v.Positions, s.Position)
					}
				}
			}
		}
		header := t == workshopGear(q.Gear) || t == workshopPart(q.Part)
		selected := x.matches(&row, search)
		group := x.typeGroup(&row)
		inGroup := q.TypeGroup == "" || group == q.TypeGroup
		inStatus := workshopStatusMatches(q.Status, row.Today)
		if selected && inStatus && group != "" && !groups[group] {
			groups[group] = true
			v.TypeGroups = append(v.TypeGroups, group)
		}
		if selected && inGroup {
			for _, status := range workshopStatuses {
				if workshopStatusMatches(status, row.Today) {
					v.StatusCounts[status]++
				}
			}
		}
		selected = selected && inGroup && inStatus
		if selected {
			x.selected[t] = true
			if item.Review == workshop.ReviewPending || row.Classification != "" && workshop.Confirmed(item.Review) {
				v.Counts.Reviews++
			}
		}
		page := selected && x.include("items", &v.Counts.Items)
		if !header && !page {
			continue
		}
		if err := x.totals(&row); err != nil {
			return err
		}
		if fill, ok := x.projection.Assembly.FillAt(t.ID, v.AsOf); ok && t.Kind == workshop.PartTarget {
			if !fill.Started.IsZero() {
				fill.Since = fill.Started.In(x.zoneLocation).Format(time.DateOnly)
			}
			row.Fill = &fill
		}
		row.Care = x.care[t]
		row.BikeSlots = workshop.BikeSlots(x.registry, x.projection.DefinitionAt(t, v.AsOf))
		row.PhotoDocumentID = x.photos[t]
		if t.Kind == workshop.GearTarget {
			row.Notices = x.cards[t.ID]
		}
		if header || q.Detail == "true" {
			if identity != nil {
				// Display defaults come from today's catalog; the recorded
				// ones only for types it no longer knows.
				shown := *identity
				shown.Definition = identity.Definition.LiveDefaults(x.registry)
				row.Identity = &shown
				row.Definition = &shown.Definition
			}
		}
		if header {
			if t.Kind == workshop.GearTarget {
				v.Gear = &row
			} else {
				row.StoredAttachments = x.storedAttachments(t)
				v.Part = &row
			}
		}
		if page {
			v.Items = append(v.Items, row)
		}
	}
	slices.Sort(v.Positions)
	slices.Sort(v.TypeGroups)
	return nil
}

// age dates items whose type ages with time, read from today's catalog:
// today's purchase date, else for parts the earliest mount, direct or
// through an assembly.
func (x *workshopSelection) age(item WorkshopItem) *WorkshopAge {
	typeKey := item.TypeKey
	identity := x.projection.IdentityAt(item.Target, x.v.Now)
	if identity != nil {
		typeKey = identity.TypeKey
	}
	if item.Target.Kind == workshop.GearTarget {
		if !x.registry.GearAges(typeKey) {
			return nil
		}
	} else if defaults, ok := x.registry.Part(typeKey); !ok || !defaults.Ages {
		return nil
	}
	purchased := item.metadata.PurchasedAt
	if identity != nil {
		purchased = identity.PurchasedAt
	}
	if purchased != "" {
		return &WorkshopAge{Since: purchased, Basis: WorkshopAgePurchase}
	}
	if item.Target.Kind == workshop.GearTarget {
		return nil
	}
	first := x.firstMounts[item.Target.ID]
	if first.IsZero() {
		return nil
	}
	return &WorkshopAge{Since: first.In(x.zoneLocation).Format(time.DateOnly), Basis: WorkshopAgeFirstMount}
}

// A takeover may document an existing attachment without dating its start.
// Match the actual place too: a move at the takeover can be a new installation.
type workshopMountStarts struct {
	at     time.Time
	places map[workshopMountPlace]bool
}

type workshopMountPlace struct {
	part   string
	parent workshop.Target
	slot   string
}

func (s *workshopMountStarts) unknown(part string, start time.Time, parent workshop.Target, slot string) bool {
	return s != nil && start.Equal(s.at) && s.places[workshopMountPlace{part, parent, slot}]
}

// Index both the effective position on the gear and the direct attachment
// inside an assembly once for the rotation and part rows of this view.
func (x *workshopSelection) mountStarts() (*workshopMountStarts, error) {
	legacy := x.projection.Legacy
	if legacy == nil || x.legacyStarts != nil {
		return x.legacyStarts, nil
	}
	baseline, err := workshop.BuildTimeline(legacy.Baseline)
	if err != nil {
		return nil, err
	}
	starts := &workshopMountStarts{at: legacy.At, places: map[workshopMountPlace]bool{}}
	for _, span := range baseline.Effective {
		if span.Start.Equal(legacy.At) {
			// A clarification dated exactly to takeover can replace the
			// initial position without proving the date of installation.
			position := x.position(span.PartID, legacy.At)
			if x.projection.Timeline.ContinuesAt(span.PartID, legacy.At, position == span.Position) {
				starts.places[workshopMountPlace{span.PartID, workshopGear(span.GearID), position}] = true
			}
		}
	}
	for _, span := range baseline.Direct {
		if span.Start.Equal(legacy.At) && x.projection.Timeline.ContinuesAt(span.PartID, legacy.At, true) {
			starts.places[workshopMountPlace{span.PartID, directParent(span), span.Slot}] = true
		}
	}
	x.legacyStarts = starts
	return starts, nil
}

func (q WorkshopQuery) periodCounters(t workshop.Target, openings map[workshop.Metric]workshop.Opening) workshop.CounterQuery {
	period := workshop.CounterQuery{Target: t, Mode: workshop.Period, Openings: openings}
	if t.Kind == workshop.PartTarget {
		period.GearID, period.Position = q.Gear, q.Position
	}
	return period
}

func (x *workshopSelection) totals(row *WorkshopRow) error {
	t := row.Target
	lifetime, err := x.usage.lifetime(x.projection, t)
	if err != nil {
		return err
	}
	row.Lifetime = lifetime
	period := x.q.periodCounters(t, x.projection.Openings[t])
	period.Start, period.End = x.v.Range.Start, x.v.Range.End
	if period.Start.IsZero() && (t.Kind == workshop.GearTarget || x.q.View == "inventory" && period.GearID == "" && period.Position == "") {
		row.Totals = lifetime
	} else if row.Totals, err = x.usage.index.Counters(period); err != nil {
		return err
	}
	if r := x.v.SecondRange; r != nil {
		period.Start, period.End = r.Start, r.End
		if row.SecondTotals, err = x.usage.index.Counters(period); err != nil {
			return err
		}
	}
	// Running counters describe the actual, uninterrupted attachment today,
	// independently of any period or former position selected by the user.
	if row.Today.Since.IsZero() && row.Today.DirectSince.IsZero() {
		return nil
	}
	starts, err := x.mountStarts()
	if err != nil {
		return err
	}
	running := func(start time.Time, unknown bool) (WorkshopTotals, error) {
		return x.usage.index.Counters(workshop.CounterQuery{
			Target: t, Mode: workshop.Running, Start: start, Openings: x.projection.Openings[t],
			Confirmed: x.projection.Confirmed(t, start), StartUnknown: unknown,
		})
	}
	if !row.Today.Since.IsZero() {
		gear, position := workshopGear(row.Today.GearID), x.position(t.ID, row.Today.Since)
		row.MountStartUnknown = starts.unknown(t.ID, row.Today.Since, gear, position)
		row.SinceMount, err = running(row.Today.Since, row.MountStartUnknown)
		if err != nil {
			return err
		}
	}
	if !row.Today.DirectSince.IsZero() {
		row.AttachmentStartUnknown = starts.unknown(t.ID, row.Today.DirectSince, row.Today.Holder(), row.Today.Slot)
		if row.Today.DirectSince.Equal(row.Today.Since) && row.AttachmentStartUnknown == row.MountStartUnknown {
			row.SinceDirect = row.SinceMount
		} else {
			row.SinceDirect, err = running(row.Today.DirectSince, row.AttachmentStartUnknown)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// intervals lists mountings. Filtered by position, it lists only the spans
// at that position: a position documented later is unknown before.
func (x *workshopSelection) intervals() error {
	v := x.v
	mounts := x.mountList
	if x.q.Position != "" {
		mounts = make([]WorkshopMount, len(x.projection.Timeline.Effective))
		for i, s := range x.projection.Timeline.Effective {
			mounts[i] = WorkshopMount{Span: s}
		}
	}
	for _, m := range mounts {
		s := m.Span
		if !x.selected[workshopPart(s.PartID)] || !x.matchSpan(s) || !v.Range.Overlaps(s.Window()) {
			continue
		}
		if !x.include("intervals", &v.Counts.Intervals) {
			continue
		}
		bar, err := x.interval(m)
		if err != nil {
			return err
		}
		bar.Recorded = recordedMount(x.direct[s.PartID], s.Start)
		v.Intervals = append(v.Intervals, bar)
	}
	return nil
}

// interval measures only the visible section, without adding opening balances.
func (x *workshopSelection) interval(m WorkshopMount) (WorkshopInterval, error) {
	v, s := x.v, m.Span
	bar := WorkshopInterval{Span: s, PositionFrom: m.PositionFrom, PreviousPosition: m.PreviousPosition, Visible: v.Range.Clip(s.Window()), AtAsOf: s.Window().Contains(v.AsOf)}
	bar.ContinuesBefore = !bar.Visible.Start.Equal(s.Start)
	bar.ContinuesAfter = !bar.Visible.End.Equal(s.End)
	starts, err := x.mountStarts()
	if err != nil {
		return WorkshopInterval{}, err
	}
	bar.StartUnknown = starts.unknown(s.PartID, s.Start, workshopGear(s.GearID), x.position(s.PartID, s.Start))
	totals, err := x.usage.index.Counters(workshop.CounterQuery{Target: workshopPart(s.PartID), Mode: workshop.Period,
		StartUnknown: bar.StartUnknown && (v.Range.Start.IsZero() || v.Range.Start.Before(s.Start)),
		Start:        bar.Visible.Start, End: bar.Visible.End, Openings: x.projection.Openings[workshopPart(s.PartID)]})
	if err != nil {
		return WorkshopInterval{}, err
	}
	bar.Totals = totals
	return bar, nil
}

// A correction addresses the whole attachment, even when the displayed
// interval is filtered to one position within it. Keep the dated sections
// in the timeline untouched for historical locations and usage.
func recordedMount(spans []workshop.DirectSpan, at time.Time) *workshop.DirectSpan {
	i := spanIndexAt(spans, at)
	if i < 0 {
		return nil
	}
	first, last := i, i
	for first > 0 && spans[first].ContinuesMount() {
		first--
	}
	for last+1 < len(spans) && spans[last+1].ContinuesMount() {
		last++
	}
	d := spans[last]
	d.Start, d.StartOrder = spans[first].Start, spans[first].StartOrder
	return &d
}

// WorkshopMount is an uninterrupted mounting of a part at one gear.
// A clarification can replace an unknown or locally named position without
// resetting the mounting. PositionFrom dates that change.
type WorkshopMount struct {
	workshop.Span
	PositionFrom     time.Time `json:"positionFrom,omitzero"`
	PreviousPosition string    `json:"previousPosition,omitempty"`
}

// effectiveByPart groups the effective spans, ordered by start, by part.
func effectiveByPart(p workshop.Projection) map[string][]workshop.Span {
	out := map[string][]workshop.Span{}
	for _, s := range p.Timeline.Effective {
		out[s.PartID] = append(out[s.PartID], s)
	}
	return out
}

// workshopMounts joins the effective spans of one part, ordered by start.
func workshopMounts(spans []workshop.Span, p *workshop.Projection) []WorkshopMount {
	var takeover time.Time
	if p.Legacy != nil {
		takeover = p.Legacy.At
	}
	out := make([]WorkshopMount, 0, len(spans))
	for _, s := range spans {
		if n := len(out); n > 0 {
			last := &out[n-1]
			legacy := last.Position == "" && s.Position != "" || s.Start.Equal(takeover)
			if last.GearID == s.GearID && last.End.Equal(s.Start) && p.Timeline.ContinuesAt(s.PartID, s.Start, legacy) {
				last.PreviousPosition = last.Position
				last.End, last.Position, last.PositionFrom = s.End, s.Position, s.Start
				continue
			}
		}
		out = append(out, WorkshopMount{Span: s})
	}
	return out
}

// mountsByPart joins each part's effective spans into its mountings.
func mountsByPart(p workshop.Projection, effective map[string][]workshop.Span) map[string][]WorkshopMount {
	out := make(map[string][]WorkshopMount, len(effective))
	for part, spans := range effective {
		out[part] = workshopMounts(spans, &p)
	}
	return out
}

// sortedMounts lists the mountings of all parts, ordered by start and part.
func sortedMounts(byPart map[string][]WorkshopMount) []WorkshopMount {
	var list []WorkshopMount
	for _, mounts := range byPart {
		list = append(list, mounts...)
	}
	slices.SortFunc(list, func(a, b WorkshopMount) int {
		return cmp.Or(a.Start.Compare(b.Start), cmp.Compare(a.PartID, b.PartID))
	})
	return list
}

// A mounting on a stored carrier has no riding interval from which to
// clarify its side. Include it only in the part detail, within the range.
func (x *workshopSelection) storedAttachments(t workshop.Target) []WorkshopStoredAttachment {
	var out []WorkshopStoredAttachment
	spans := x.direct[t.ID]
	rides := x.effective[t.ID]
	for i, d := range spans {
		if d.ParentID == "" || d.BikePosition != "" || d.End.IsZero() || !d.Start.Before(d.End) || !x.v.Range.Overlaps(d.Window()) ||
			i+1 < len(spans) && spans[i+1].ContinuesMount() || !workshop.IsBikeShifter(x.registry, x.projection.DefinitionAt(t, d.Start)) {
			continue
		}
		j := sort.Search(len(rides), func(j int) bool { return rides[j].End.IsZero() || rides[j].End.After(d.Start) })
		if j < len(rides) && rides[j].Start.Before(d.End) {
			continue
		}
		out = append(out, WorkshopStoredAttachment{d, x.byTarget[workshopPart(d.ParentID)].Name})
	}
	return out
}
