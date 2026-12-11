package valuecheck

import (
	"math"
	"slices"
	"testing"
	"time"
)

// withDeviceSpeed sets the device speed on every sample.
func withDeviceSpeed(ps []genPos, speed func(k int) float64) Input {
	in := genInput(ps)
	for k := range in.Points {
		v := speed(k)
		in.Points[k].SpeedMS = &v
	}
	return in
}

func TestCheckGPSMissesMovement(t *testing.T) {
	// 40 min of walking north at 1.2 m/s, then 30 min where the GPS stays
	// at one place, then 20 min of walking again.
	walk1 := genLine(0, 1, 2400, 0, 0, 1.2)
	p := lastPos(walk1)
	still := genStationary(p.sec+1, 1, 1800, p.east, p.north, 7)
	q := lastPos(still)
	walk2 := genLine(q.sec+1, 1, 1200, p.east, p.north, 1.2)
	track := func() []genPos {
		return append(append(slices.Clone(walk1), slices.Clone(still)...), slices.Clone(walk2)...)
	}
	// counter sets a device distance that advances by rate m/s through the
	// stationary stretch and with the GPS elsewhere.
	counter := func(ps []genPos, rate float64) []genPos {
		d := 0.0
		for k := range ps {
			if k > 0 {
				dt := ps[k].sec - ps[k-1].sec
				if k > len(walk1) && k <= len(walk1)+len(still) {
					d += rate * dt
				} else {
					d += 1.2 * dt
				}
			}
			ps[k].deviceDistM, ps[k].hasDeviceDst = d, true
		}
		return ps
	}
	misses := func(res Result) bool {
		return res.GPS != nil && slices.Contains(res.GPS.Reasons, ReasonGPSMissesMovement)
	}

	t.Run("device counter runs on during a GPS stop", func(t *testing.T) {
		res := checkOf(counter(track(), 1.2), nil)
		if !misses(res) || res.GPS.Tier != TierPoor {
			t.Fatalf("gps = %+v, want poor with %s", res.GPS.Quality, ReasonGPSMissesMovement)
		}
		if c := candidate(res.Distance, SourceGPS); c == nil || c.Quality.Tier != TierPoor {
			t.Fatalf("gps candidate = %+v, want poor", c)
		}
		if c := candidate(res.MovingTime, SourceRecording); c == nil || c.Quality.Tier != TierPoor {
			t.Fatalf("moving-time candidate = %+v, want poor", c)
		}
	})

	t.Run("device counter stands still during a GPS stop", func(t *testing.T) {
		res := checkOf(counter(track(), 0), nil)
		if misses(res) {
			t.Fatalf("gps = %+v, want no %s", res.GPS.Quality, ReasonGPSMissesMovement)
		}
	})

	t.Run("short drift of the counter is no movement", func(t *testing.T) {
		// 0.2 m/s over 30 min is 360 m: below 500 m.
		res := checkOf(counter(track(), 0.2), nil)
		if misses(res) {
			t.Fatalf("gps = %+v, want no %s", res.GPS.Quality, ReasonGPSMissesMovement)
		}
	})

	t.Run("device counter runs on during a timer pause", func(t *testing.T) {
		ps := counter(track(), 1.2)
		res := checkOf(ps, func(ci *CheckInput) {
			ci.Paused = []TimeRange{{Start: genTime(still[0].sec), End: genTime(lastPos(still).sec)}}
		})
		if !misses(res) {
			t.Fatalf("gps = %+v, want %s", res.GPS.Quality, ReasonGPSMissesMovement)
		}
	})

	t.Run("device speed without a counter", func(t *testing.T) {
		ps := track()
		in := withDeviceSpeed(ps, func(int) float64 { return 1.2 })
		if res := Check(CheckInput{Input: in}); !misses(res) {
			t.Fatalf("gps = %+v, want %s", res.GPS.Quality, ReasonGPSMissesMovement)
		}
		in = withDeviceSpeed(ps, func(k int) float64 {
			if k > len(walk1) && k <= len(walk1)+len(still) {
				return 0
			}
			return 1.2
		})
		if res := Check(CheckInput{Input: in}); misses(res) {
			t.Fatalf("gps = %+v, want no %s with a standing device", res.GPS.Quality, ReasonGPSMissesMovement)
		}
	})
}

func TestCheckDistanceBandUpperEdge(t *testing.T) {
	// Walking with long slow wandering at stops: the stop gate counts none
	// of the wandering, the device may count all of it.
	var ps []genPos
	sec, north := 0.0, 0.0
	for k := range 4 {
		walk := genLine(sec, 1, 900, 0, north, 1.2)
		ps = append(ps, walk...)
		w := lastPos(walk)
		stop := genStationary(w.sec+1, 1, 900, w.east, w.north, uint64(k+1))
		ps = append(ps, stop...)
		sec, north = lastPos(stop).sec+1, w.north+1.2
	}
	d := CleanGPSDistance(genInput(ps), MotionOptions{})
	if d.LooseM < d.TotalM+1000 {
		t.Fatalf("fixture: cleaned %.0f loose %.0f, want the wandering above 1 km", d.TotalM, d.LooseM)
	}
	tests := []struct {
		name string
		file float64
		want Verdict
	}{
		{"file at the cleaned distance", d.TotalM, VerdictPlausible},
		{"file inside the band", (d.TotalM + d.LooseM) / 2, VerdictPlausible},
		{"file at the loose edge", d.LooseM, VerdictPlausible},
		{"file above the loose edge beyond the margin", 1.2 * d.LooseM, VerdictNotable},
		{"file below the cleaned distance within the margin", 0.95 * d.TotalM, VerdictPlausible},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := checkOf(ps, func(ci *CheckInput) { ci.File.DistanceM = new(tc.file) })
			if res.Distance.Verdict != tc.want {
				t.Fatalf("file %.0f in [%.0f, %.0f]: %s rules %+v, want %s", tc.file, d.TotalM, d.LooseM, res.Distance.Verdict, res.Distance.Rules, tc.want)
			}
			if res.GPS.LooseM != d.LooseM {
				t.Fatalf("summary loose = %.1f, want %.1f", res.GPS.LooseM, d.LooseM)
			}
		})
	}
}

func TestCheckGroupEvidenceNotAgainstOwnGPS(t *testing.T) {
	// Own GPS fair from low coverage (4 min without fixes every 20 min, no
	// gap long enough to be bridged), but measured.
	ps := genLine(0, 1, 7200, 0, 0, 1.2)
	for i := range ps {
		if i%1200 >= 960 {
			ps[i].noGPS = true
		}
	}
	res := checkOf(ps, nil)
	own := candidate(res.Distance, SourceGPS)
	if own == nil || own.Quality.Tier != TierFair || slices.Contains(own.Quality.Reasons, ReasonGPSBridged) {
		t.Fatalf("fixture: own gps candidate = %+v, want fair and measured", own)
	}
	span := spanOf(ps)
	sib := Sibling{ActivityID: "b", GPSDistanceM: 0.8 * own.Value, GPSQuality: TierGood, GPSCoverage: 1, Span: span,
		Recording: RecordingFingerprint{DeviceID: "dev-b"}}
	for _, tc := range []struct {
		name string
		file float64
		want Verdict
	}{
		{"own GPS agrees with the file", own.Value, VerdictPlausible},
		{"own GPS differs from the file", 1.15 * own.Value, VerdictNotable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := checkOf(ps, func(ci *CheckInput) {
				ci.File.DistanceM = new(tc.file)
				ci.DeviceID = "dev-a"
				ci.Siblings = []Sibling{sib}
			})
			if res.Distance.Verdict != tc.want {
				t.Fatalf("%s rules %+v, want %s", res.Distance.Verdict, res.Distance.Rules, tc.want)
			}
			if tc.want == VerdictNotable && res.Distance.ReasonCode != RuleDistGroupEvidence {
				t.Fatalf("reason %s, want %s", res.Distance.ReasonCode, RuleDistGroupEvidence)
			}
		})
	}
}

// gpsMissFixture is 10 min of walking north at 1.2 m/s, 10 min where the
// GPS stays at one place, then 10 min of walking again, one sample a
// second, with a device counter that advances by rate m/s while the GPS
// stands and by 1.2 m/s elsewhere. still is the index range of the
// stationary samples.
func gpsMissFixture(rate float64) (ps []genPos, still [2]int) {
	walk1 := genLine(0, 1, 600, 0, 0, 1.2)
	p := lastPos(walk1)
	stop := genStationary(p.sec+1, 1, 600, p.east, p.north, 11)
	q := lastPos(stop)
	walk2 := genLine(q.sec+1, 1, 600, p.east, p.north, 1.2)
	ps = append(append(walk1, stop...), walk2...)
	still = [2]int{len(walk1), len(walk1) + len(stop)}
	d := 0.0
	for k := range ps {
		if k > 0 {
			dt := ps[k].sec - ps[k-1].sec
			if k > still[0] && k <= still[1] {
				d += rate * dt
			} else {
				d += 1.2 * dt
			}
		}
		ps[k].deviceDistM, ps[k].hasDeviceDst = d, true
	}
	return ps, still
}

func missesOf(in Input) bool {
	return gpsMissesMovement(in, CleanGPSDistance(in, MotionOptions{}))
}

func TestGPSMissesMovementCounterEdges(t *testing.T) {
	if ps, _ := gpsMissFixture(1.2); !missesOf(genInput(ps)) {
		t.Fatal("fixture: a counter running on through the stop must miss movement")
	}

	t.Run("a counter jump is no movement", func(t *testing.T) {
		ps, still := gpsMissFixture(0)
		mid := (still[0] + still[1]) / 2
		for k := mid; k < len(ps); k++ {
			ps[k].deviceDistM += gpsMissMaxStepM + 500
		}
		if missesOf(genInput(ps)) {
			t.Fatal("a single counter step above gpsMissMaxStepM counted as movement")
		}
	})

	t.Run("a counter reset is no movement", func(t *testing.T) {
		// The counter drops to zero at the start of the stop, stays there
		// and climbs from zero after it.
		ps, still := gpsMissFixture(1.2)
		for k := still[0] + 1; k < len(ps); k++ {
			ps[k].deviceDistM = 0
			if k > still[1] {
				ps[k].deviceDistM = 1.2 * (ps[k].sec - ps[still[1]].sec)
			}
		}
		if missesOf(genInput(ps)) {
			t.Fatal("a counter reset counted as movement")
		}
	})

	t.Run("a backward time step is no step", func(t *testing.T) {
		// The counter stands through the stop. After the stop one sample
		// jumps back into it with the counter 1.5 km further: a new
		// segment, so the increase is no step.
		ps, still := gpsMissFixture(0)
		back := ps[(still[0]+still[1])/2]
		back.east += 0.5 // not an exact duplicate of the stop sample
		back.deviceDistM = ps[still[1]].deviceDistM + 1500
		for k := still[1] + 1; k < len(ps); k++ {
			ps[k].deviceDistM += 1500
		}
		ps = slices.Insert(ps, still[1]+1, back)
		if missesOf(genInput(ps)) {
			t.Fatal("a counter increase across a backward time step counted as movement")
		}
	})

	t.Run("non-finite counter values count as nothing", func(t *testing.T) {
		for _, v := range []float64{math.NaN(), math.Inf(1)} {
			ps, still := gpsMissFixture(1.2)
			in := genInput(ps)
			for k := still[0] + 1; k <= still[1]; k++ {
				x := v
				in.Points[k].DistanceM = &x
			}
			if missesOf(in) {
				t.Fatalf("counter %v inside the stop counted as movement", v)
			}
		}
	})

	t.Run("samples sharing a stored second", func(t *testing.T) {
		// A recording at two samples a second stored at whole seconds:
		// the steps between samples of one second are real steps on the
		// spread times the stop windows are built on. 720 m inside the
		// stop of 2.2 km in all miss movement; half of it would not.
		ps, _ := gpsMissFixture(1.2)
		var twin []genPos
		for k, p := range ps {
			twin = append(twin, p)
			if k+1 < len(ps) {
				h := p
				h.sec += 0.5
				h.north += (ps[k+1].north - p.north) / 2
				h.east += 0.05
				h.deviceDistM = (p.deviceDistM + ps[k+1].deviceDistM) / 2
				twin = append(twin, h)
			}
		}
		in := genInput(twin)
		for k := range in.Points {
			in.Points[k].Time = in.Points[k].Time.Truncate(time.Second)
		}
		in.Start, in.End = in.Points[0].Time, in.Points[len(in.Points)-1].Time
		d := CleanGPSDistance(in, MotionOptions{})
		if stopped := totalDuration(d.StopWindows); stopped < 8*time.Minute {
			t.Fatalf("fixture: stop windows %v, want most of the 10 min stop", stopped)
		}
		if !gpsMissesMovement(in, d) {
			t.Fatal("a counter running through the stop at two samples a second missed no movement")
		}
	})
}

// TestCheckDistancePartnerMissesMovement: a recording-group partner whose
// GPS misses movement the device counted is poor in its summary
// (SummariseSibling): it is no group evidence and no suggested candidate.
func TestCheckDistancePartnerMissesMovement(t *testing.T) {
	// Own: fair GPS (4 min without fixes every 20 min), file far above it.
	own := genLine(0, 1, 7200, 0, 0, 1.2)
	for i := range own {
		if i%1200 >= 960 {
			own[i].noGPS = true
		}
	}
	// Partner over the same time: 40 min walking, 30 min standing, 50 min
	// walking. Its file counts the standing time as walking or not.
	partner := func(rate float64) Sibling {
		walk1 := genLine(0, 1, 2400, 0, 0, 1.2)
		p := lastPos(walk1)
		stop := genStationary(p.sec+1, 1, 1800, p.east, p.north, 5)
		q := lastPos(stop)
		walk2 := genLine(q.sec+1, 1, 3000, p.east, p.north, 1.2)
		ps := append(append(walk1, stop...), walk2...)
		d := 0.0
		for k := range ps {
			if k > 0 {
				v := 1.2
				if k > len(walk1) && k <= len(walk1)+len(stop) {
					v = rate
				}
				d += v * (ps[k].sec - ps[k-1].sec)
			}
			ps[k].deviceDistM, ps[k].hasDeviceDst = d, true
		}
		return SummariseSibling("b", genInput(ps), "dev-b", false, FileValues{})
	}
	check := func(sib Sibling) MetricResult {
		return checkOf(own, func(ci *CheckInput) {
			ci.File.DistanceM = new(1.3 * 1.2 * 7200)
			ci.DeviceID = "dev-a"
			ci.Siblings = []Sibling{sib}
		}).Distance
	}

	good := partner(0)
	if good.GPSQuality != TierGood {
		t.Fatalf("fixture: standing partner gps %s, want good", good.GPSQuality)
	}
	if m := check(good); !hasRule(m, RuleDistGroupEvidence) {
		t.Fatalf("control: rules %+v, want %s from a good partner", m.Rules, RuleDistGroupEvidence)
	}

	poor := partner(1.2)
	if poor.GPSQuality != TierPoor {
		t.Fatalf("partner gps %s, want poor: its GPS misses movement", poor.GPSQuality)
	}
	m := check(poor)
	if hasRule(m, RuleDistGroupEvidence) {
		t.Fatalf("rules %+v, want no group evidence from a partner whose GPS misses movement", m.Rules)
	}
	for _, c := range m.Candidates {
		if c.Source == SourceGroup && c.Quality.Tier != TierPoor {
			t.Fatalf("group candidate %+v, want poor", c)
		}
	}
	if src, _, ok := SuggestedSource(m); ok && src == SourceGroup {
		t.Fatal("the partner whose GPS misses movement is suggested")
	}
}
