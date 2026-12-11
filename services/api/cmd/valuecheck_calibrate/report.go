package main

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Source classes for the aggregate report.
const (
	classDeviceFIT  = "device_fit"
	classParserFile = "parser_gpx_tcx"
	classPlatform   = "platform"
	classOther      = "other"
)

var metrics = []valuecheck.Metric{
	valuecheck.MetricDistance,
	valuecheck.MetricElevation,
	valuecheck.MetricMovingTime,
}

var verdicts = []valuecheck.Verdict{
	valuecheck.VerdictImpossible,
	valuecheck.VerdictImpossibleUnverified,
	valuecheck.VerdictNotable,
	valuecheck.VerdictPlausible,
	valuecheck.VerdictUnknown,
}

// classifySource maps the stored import facts to a calibration class. An
// activity linked to an external platform record takes its totals from the
// platform payload; otherwise the file format decides.
func classifySource(format string, platformLinked bool) string {
	if platformLinked {
		return classPlatform
	}
	switch strings.ToLower(format) {
	case "fit":
		return classDeviceFIT
	case "gpx", "tcx":
		return classParserFile
	}
	return classOther
}

// Activity window states for the report. The check reads only the stream
// inside [started_at, ended_at]; a window that is empty or leaves much of the
// stored stream outside usually means a wrong stored end time rather than a
// trim, and its verdicts say more about that than about the device.
const (
	windowOK            = "ok"
	windowZero          = "zero_length"
	windowPointsOutside = "points_outside"
	// windowOutsideMargin: stored points further than this outside the
	// window mark it as points_outside.
	windowOutsideMargin = 5 * time.Minute
)

// windowStatus classifies the activity window against the stored point
// times. A zero end leaves that side open.
func windowStatus(start, end time.Time, points []time.Time) string {
	if !end.IsZero() && !end.After(start) {
		return windowZero
	}
	for _, t := range points {
		if t.Before(start.Add(-windowOutsideMargin)) || (!end.IsZero() && t.After(end.Add(windowOutsideMargin))) {
			return windowPointsOutside
		}
	}
	return windowOK
}

// noDeviceLabel labels activities without a linked or named recorder.
const noDeviceLabel = "(no device)"

// deviceLabel names a recording device for the report. The stored product
// name is used on its own: it usually already carries the manufacturer, and
// the manufacturer column of a device row can stem from a different
// recording that shares the serial number, so joining the two can produce a
// name that matches neither recording.
func deviceLabel(productName, manufacturer string, productID *int32) string {
	switch {
	case productName != "":
		return productName
	case manufacturer != "" && productID != nil:
		return fmt.Sprintf("%s #%d", manufacturer, *productID)
	case manufacturer != "":
		return manufacturer
	}
	return noDeviceLabel
}

// record is the small per-activity outcome kept for aggregation.
type record struct {
	Class   string
	Product string
	// SourceDevice is the recorder name stored on the activity.
	SourceDevice string
	Sport        string
	Window       string
	Verdict      map[valuecheck.Metric]valuecheck.Verdict
	Reason       map[valuecheck.Metric]valuecheck.RuleCode
}

func newRecord(class, product string, r valuecheck.Result) record {
	rec := record{
		Class:   class,
		Product: product,
		Verdict: map[valuecheck.Metric]valuecheck.Verdict{},
		Reason:  map[valuecheck.Metric]valuecheck.RuleCode{},
	}
	for _, m := range []valuecheck.MetricResult{r.Distance, r.Elevation, r.MovingTime} {
		rec.Verdict[m.Metric] = m.Verdict
		if m.ReasonCode != "" {
			rec.Reason[m.Metric] = m.ReasonCode
		}
	}
	return rec
}

type verdictCounts map[valuecheck.Verdict]int

// tally accumulates verdict counts per dimension, key and metric.
type tally struct {
	total   int
	dims    map[string]map[string]*group
	reasons map[valuecheck.Metric]map[valuecheck.RuleCode]int
}

type group struct {
	n       int
	metrics map[valuecheck.Metric]verdictCounts
}

const (
	dimAll          = "all"
	dimProduct      = "device_product"
	dimSourceDevice = "source_device"
	dimWindow       = "window"
	dimClass        = "source_class"
)

func newTally() *tally {
	return &tally{
		dims:    map[string]map[string]*group{},
		reasons: map[valuecheck.Metric]map[valuecheck.RuleCode]int{},
	}
}

func (t *tally) add(rec record) {
	t.total++
	t.addTo(dimAll, "all", rec)
	t.addTo(dimProduct, rec.Product, rec)
	t.addTo(dimClass, rec.Class, rec)
	if rec.SourceDevice != "" {
		t.addTo(dimSourceDevice, rec.SourceDevice, rec)
	}
	if rec.Window != "" {
		t.addTo(dimWindow, rec.Window, rec)
	}
	for m, c := range rec.Reason {
		if t.reasons[m] == nil {
			t.reasons[m] = map[valuecheck.RuleCode]int{}
		}
		t.reasons[m][c]++
	}
}

func (t *tally) addTo(dim, key string, rec record) {
	if t.dims[dim] == nil {
		t.dims[dim] = map[string]*group{}
	}
	g := t.dims[dim][key]
	if g == nil {
		g = &group{metrics: map[valuecheck.Metric]verdictCounts{}}
		t.dims[dim][key] = g
	}
	g.n++
	for m, v := range rec.Verdict {
		if g.metrics[m] == nil {
			g.metrics[m] = verdictCounts{}
		}
		g.metrics[m][v]++
	}
}

// pct returns part/whole in percent; 0 for an empty whole.
func pct(part, whole int) float64 {
	if whole == 0 {
		return 0
	}
	return 100 * float64(part) / float64(whole)
}

// eligible is the number of activities with a verdict other than unknown.
func (c verdictCounts) eligible() int {
	n := 0
	for v, k := range c {
		if v != valuecheck.VerdictUnknown {
			n += k
		}
	}
	return n
}

// sortedKeys orders groups by size (descending), then by name.
func sortedKeys(gs map[string]*group) []string {
	keys := slices.Collect(maps.Keys(gs))
	sort.Slice(keys, func(i, j int) bool {
		if gs[keys[i]].n != gs[keys[j]].n {
			return gs[keys[i]].n > gs[keys[j]].n
		}
		return keys[i] < keys[j]
	})
	return keys
}

// write prints the aggregate tables. Percentages are of the activities with
// a verdict other than unknown (the eligible ones).
func (t *tally) write(w io.Writer) {
	fmt.Fprintf(w, "activities checked: %d\n", t.total)
	for _, dim := range []string{dimAll, dimWindow, dimClass, dimProduct, dimSourceDevice} {
		gs := t.dims[dim]
		if len(gs) == 0 {
			continue
		}
		for _, m := range metrics {
			fmt.Fprintf(w, "\n== %s by %s (%% of eligible)\n", m, dim)
			tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "key\tn\teligible\timpossible\tunverified\tnotable\tplausible\tunknown\timp%\tnot%")
			for _, k := range sortedKeys(gs) {
				g := gs[k]
				c := g.metrics[m]
				el := c.eligible()
				fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%.2f\t%.2f\n", k, g.n, el,
					c[valuecheck.VerdictImpossible], c[valuecheck.VerdictImpossibleUnverified],
					c[valuecheck.VerdictNotable], c[valuecheck.VerdictPlausible], c[valuecheck.VerdictUnknown],
					pct(c[valuecheck.VerdictImpossible], el), pct(c[valuecheck.VerdictNotable], el))
			}
			tw.Flush()
		}
	}
	for _, m := range metrics {
		rs := t.reasons[m]
		if len(rs) == 0 {
			continue
		}
		fmt.Fprintf(w, "\n== %s leading reason codes\n", m)
		codes := slices.Collect(maps.Keys(rs))
		sort.Slice(codes, func(i, j int) bool {
			if rs[codes[i]] != rs[codes[j]] {
				return rs[codes[i]] > rs[codes[j]]
			}
			return codes[i] < codes[j]
		})
		for _, c := range codes {
			fmt.Fprintf(w, "  %-28s %d\n", c, rs[c])
		}
	}
}

// formatResult renders one activity result as text: eligibility, file value,
// every candidate with its quality, the verdict and the rules that fired.
func formatResult(id string, r valuecheck.Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "activity %s (algorithm v%d)\n", id, r.AlgorithmVersion)
	if r.GPS != nil {
		fmt.Fprintf(&b, "  gps: tier=%s coverage=%.2f rejected=%.3f stationary=%.3f fixes=%d total_m=%.1f lower_bound_m=%.1f (checked=%t) bridged_m=%.1f lift_m=%.1f frozen(checked=%t points=%d disp_m=%.1f)%s\n",
			r.GPS.Tier, r.GPS.Coverage, r.GPS.RejectedShare, r.GPS.StationaryShare, r.GPS.FixCount,
			r.GPS.TotalM, r.GPS.LowerBoundM, r.GPS.LowerBoundChecked, r.GPS.BridgedM, r.GPS.LiftDistanceM,
			r.GPS.Frozen.Checked, r.GPS.Frozen.Points, r.GPS.Frozen.DisplacementM, formatReasons(r.GPS.Reasons))
	}
	if r.Altitude != nil {
		fmt.Fprintf(&b, "  altitude: tier=%s source=%s steps=%d start_drift_m=%.1f max_rise_m=%.1f max_drop_m=%.1f gain_bound_m=%.1f loss_bound_m=%.1f loose_gain_m=%.1f loose_loss_m=%.1f%s\n",
			r.Altitude.Tier, r.Altitude.Source, r.Altitude.Steps, r.Altitude.StartDriftM,
			r.Altitude.MaxRiseM, r.Altitude.MaxDropM, r.Altitude.GainBoundM, r.Altitude.LossBoundM, r.Altitude.LooseGainM, r.Altitude.LooseLossM,
			formatReasons(r.Altitude.Reasons))
	}
	for _, m := range []valuecheck.MetricResult{r.Distance, r.Elevation, r.MovingTime} {
		fmt.Fprintf(&b, "  %s: verdict=%s eligibility=%s", m.Metric, m.Verdict, m.Eligibility.Status)
		if m.Eligibility.Reason != "" {
			fmt.Fprintf(&b, "(%s)", m.Eligibility.Reason)
		}
		if m.FileValue != nil {
			fmt.Fprintf(&b, " file=%.1f", *m.FileValue)
		}
		if m.FileLossValue != nil {
			fmt.Fprintf(&b, " file_loss=%.1f", *m.FileLossValue)
		}
		if m.Replacement != "" {
			fmt.Fprintf(&b, " replacement=%s", m.Replacement)
		}
		// Without a finding the missing second source changes nothing.
		if m.Uncorroborated && m.Verdict != valuecheck.VerdictPlausible {
			b.WriteString(" uncorroborated")
		}
		if m.ReasonCode != "" {
			fmt.Fprintf(&b, " reason=%s%s", m.ReasonCode, formatParams(m.ReasonParams))
		}
		b.WriteByte('\n')
		for _, c := range m.Candidates {
			fmt.Fprintf(&b, "    candidate %s", c.Source)
			if c.SourceActivityID != "" {
				fmt.Fprintf(&b, "(%s)", c.SourceActivityID)
			}
			fmt.Fprintf(&b, " value=%.1f", c.Value)
			if c.LossValue != nil {
				fmt.Fprintf(&b, " loss=%.1f", *c.LossValue)
			}
			if c.Method != "" {
				fmt.Fprintf(&b, " method=%s", c.Method)
			}
			fmt.Fprintf(&b, " quality=%s%s\n", c.Quality.Tier, formatReasons(c.Quality.Reasons))
		}
		for _, h := range m.Rules {
			fmt.Fprintf(&b, "    rule %s hard=%t%s\n", h.Rule, h.Hard, formatParams(h.Params))
		}
	}
	return b.String()
}

func formatReasons(rs []valuecheck.Reason) string {
	if len(rs) == 0 {
		return ""
	}
	parts := make([]string, len(rs))
	for i, r := range rs {
		parts[i] = string(r)
	}
	return " reasons=" + strings.Join(parts, ",")
}

func formatParams(p map[string]float64) string {
	if len(p) == 0 {
		return ""
	}
	keys := slices.Sorted(maps.Keys(p))
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%.1f", k, p[k])
	}
	return " {" + strings.Join(parts, " ") + "}"
}

// Planned actions per metric (-plan): what a re-evaluation would store.
const (
	actionAuto       = "auto"        // an auto decision (new or kept)
	actionDeviceRule = "device_rule" // a device_rule decision (new or kept)
	actionUser       = "user"        // a user decision stays
	actionRemove     = "remove"      // a stored automatic decision is removed
	actionHintShown  = "hint_shown"  // file value, hint shown
	actionHintHidden = "hint_hidden" // file value, hint hidden
	actionKeep       = "keep"        // file value, nothing to report
)

var planActions = []string{actionAuto, actionDeviceRule, actionUser, actionRemove, actionHintShown, actionHintHidden, actionKeep}

// planAction classifies one planned metric. A decision whose source has no
// candidate (fallback) still counts as its decision.
func planAction(mp database.ValueMetricPlan) string {
	if d := mp.Decision; d != nil {
		switch d.Origin {
		case valuecheck.OriginAuto:
			return actionAuto
		case valuecheck.OriginDeviceRule:
			return actionDeviceRule
		default:
			return actionUser
		}
	}
	if s := mp.Stored; s != nil && s.Origin != valuecheck.OriginUser {
		return actionRemove
	}
	switch mp.Hint {
	case valuecheck.HintShown:
		return actionHintShown
	case valuecheck.HintHidden:
		return actionHintHidden
	}
	return actionKeep
}

type actionCounts map[string]int

// planTally accumulates planned actions per dimension, key and metric.
type planTally struct {
	total, parents, fallbacks int
	dims                      map[string]map[string]*planGroup
}

type planGroup struct {
	n       int
	metrics map[valuecheck.Metric]actionCounts
}

func newPlanTally() *planTally {
	return &planTally{dims: map[string]map[string]*planGroup{}}
}

// add counts one planned activity; actions holds the action per metric.
func (t *planTally) add(class, product string, actions map[valuecheck.Metric]string, fallbacks int) {
	t.total++
	t.fallbacks += fallbacks
	for _, dk := range [][2]string{{dimAll, "all"}, {dimClass, class}, {dimProduct, product}} {
		if t.dims[dk[0]] == nil {
			t.dims[dk[0]] = map[string]*planGroup{}
		}
		g := t.dims[dk[0]][dk[1]]
		if g == nil {
			g = &planGroup{metrics: map[valuecheck.Metric]actionCounts{}}
			t.dims[dk[0]][dk[1]] = g
		}
		g.n++
		for m, a := range actions {
			if g.metrics[m] == nil {
				g.metrics[m] = actionCounts{}
			}
			g.metrics[m][a]++
		}
	}
}

func (t *planTally) write(w io.Writer) {
	fmt.Fprintf(w, "\nactivities planned: %d (multisport parents skipped: %d, availability fallbacks: %d)\n", t.total, t.parents, t.fallbacks)
	for _, dim := range []string{dimAll, dimClass, dimProduct} {
		gs := t.dims[dim]
		if len(gs) == 0 {
			continue
		}
		keys := slices.Collect(maps.Keys(gs))
		sort.Slice(keys, func(i, j int) bool {
			if gs[keys[i]].n != gs[keys[j]].n {
				return gs[keys[i]].n > gs[keys[j]].n
			}
			return keys[i] < keys[j]
		})
		for _, m := range metrics {
			fmt.Fprintf(w, "\n== planned %s by %s\n", m, dim)
			tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "key\tn\t"+strings.Join(planActions, "\t"))
			for _, k := range keys {
				g := gs[k]
				fmt.Fprintf(tw, "%s\t%d", k, g.n)
				for _, a := range planActions {
					fmt.Fprintf(tw, "\t%d", g.metrics[m][a])
				}
				fmt.Fprintln(tw)
			}
			tw.Flush()
		}
	}
}

// formatPlan renders the planned outcome of one activity (-plan with -ids).
func formatPlan(p *planOutcome) string {
	var b strings.Builder
	fmt.Fprintf(&b, "  plan: auto_correction=%t flags=%+v\n", p.plan.AutoCorrection, p.flags)
	for _, m := range metrics {
		mp, ok := p.plan.Metrics[m]
		if !ok {
			continue
		}
		fmt.Fprintf(&b, "    %s: action=%s effective=%s", m, planAction(mp), mp.Effective)
		if mp.EffectiveValue != nil {
			fmt.Fprintf(&b, " value=%.1f", *mp.EffectiveValue)
		}
		if mp.Fallback {
			b.WriteString(" fallback")
		}
		if mp.Policy != "" {
			fmt.Fprintf(&b, " policy=%s", mp.Policy)
		}
		if mp.FileOrigin != "" {
			fmt.Fprintf(&b, " file_origin=%s", mp.FileOrigin)
		}
		if mp.FileElapsedFallback {
			b.WriteString(" file_elapsed_fallback")
		}
		if mp.Review != "" {
			fmt.Fprintf(&b, " review=%s", mp.Review)
		}
		b.WriteByte('\n')
	}
	return b.String()
}
