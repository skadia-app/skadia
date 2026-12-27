package sport

// Snapshot is the sport one source reports for an activity.
type Snapshot struct {
	Sport      string
	SubType    string
	IsElectric bool
	IsIndoor   bool
	IsVirtual  bool
}

// IsSpecific reports whether the snapshot names a single known sport.
func (s Snapshot) IsSpecific() bool {
	return !IsUnspecified(s.Sport) && s.Sport != "multisport"
}

// SubTypesDiffer reports whether both sources name a specific subtype and the
// two are not the same.
func (s Snapshot) SubTypesDiffer(other Snapshot) bool {
	return s.HasSubType() && other.HasSubType() && s.SubType != other.SubType
}

// HasSubType reports whether the subtype says more than the sport.
func (s Snapshot) HasSubType() bool {
	return CanonicalSubTypeID(s.SubType) != ""
}

// Contradicts reports whether the two sources name different disciplines or subtypes.
func (a Snapshot) Contradicts(b Snapshot) bool {
	if !a.IsSpecific() || !b.IsSpecific() {
		return false
	}
	if a.broaderThan(b) || b.broaderThan(a) {
		return false
	}
	a, b = a.discipline(), b.discipline()
	if a.Sport == b.Sport && !a.SubTypesDiffer(b) {
		return false
	}
	return !a.broaderThan(b) && !b.broaderThan(a)
}

// broaderThan reports whether other names the same sport in more detail.
func (s Snapshot) broaderThan(other Snapshot) bool {
	if s.Sport == other.Sport {
		return !s.HasSubType() && other.HasSubType() || IsSubTypeRefinement(s.Sport, s.SubType, other.SubType)
	}
	return !s.HasSubType() && IsRefinement(s.Sport, other.Sport)
}

// discipline rewrites tuples that name the same discipline in a different way,
// so that they compare equal.
func (s Snapshot) discipline() Snapshot {
	switch {
	case s.Sport == "alpine_skiing" && s.SubType == "backcountry":
		s.Sport, s.SubType = "backcountry_skiing", ""
	case s.Sport == "fitness_equipment" && s.SubType == "indoor_rowing":
		s.Sport = "rowing"
	}
	return s
}

// Report describes how another source classifies a recording.
type Report struct {
	Reported   Snapshot
	Corrects   bool   // Prefer the report when the disciplines conflict.
	AlsoCovers string // Another discipline the source files under the reported one.
}

// Contradicts allows for a broader classification by this source.
func (p Report) Contradicts(s Snapshot) bool {
	return (p.AlsoCovers == "" || s.Sport != p.AlsoCovers) && p.Reported.Contradicts(s)
}

// Reconcile returns the sport an activity with sport s has under the rule.
func (p Report) Reconcile(s Snapshot) Snapshot {
	contradiction := p.Contradicts(s)
	switch {
	case contradiction && !p.Corrects:
		return s
	case contradiction && s.Sport != p.Reported.Sport:
		// The other settings belong to the wrong sport. The positions of a
		// virtual activity stay virtual, and a machine stands indoors.
		corrected := p.Reported
		corrected.IsVirtual = corrected.IsVirtual || s.IsVirtual
		corrected.IsIndoor = corrected.IsIndoor || s.IsIndoor && s.Sport == "fitness_equipment" && HasIndoorForm(corrected.Sport)
		return corrected
	case contradiction:
		s.SubType = p.Reported.SubType
	case IsUnspecified(s.Sport) || s.broaderThan(p.Reported):
		s.Sport, s.SubType = p.Reported.Sport, p.Reported.SubType
	case s.Sport != p.Reported.Sport:
		return s
	}
	s.IsElectric = s.IsElectric || p.Reported.IsElectric
	s.IsIndoor = s.IsIndoor || p.Reported.IsIndoor
	s.IsVirtual = s.IsVirtual || p.Reported.IsVirtual
	return s
}

// Normalized returns the snapshot with the current name of the sport and the
// modifiers the subtype implies. ok is false if the sport is not known.
func (s Snapshot) Normalized() (snapshot Snapshot, ok bool) {
	if s.Sport == "" {
		return Snapshot{}, false
	}
	tuple, implied, err := NormalizeSportTupleForImport(s.Sport, s.SubType)
	if err != nil {
		return Snapshot{}, false
	}
	set := func(modifier, implied *bool) {
		*modifier = *modifier || implied != nil && *implied
	}
	s.Sport, s.SubType = tuple.SportType, tuple.SubType
	set(&s.IsElectric, implied.IsElectric)
	set(&s.IsIndoor, implied.IsIndoor)
	set(&s.IsVirtual, implied.IsVirtual)
	return s, true
}

// NamesModifierMissingIn reports whether the source s names a modifier that
// current lacks. The default of a broad sport, such as indoor for training, says
// nothing about a more specific one; only a machine always stands indoors.
func (s Snapshot) NamesModifierMissingIn(current Snapshot) bool {
	named := s.namedModifiers(current)
	return named.IsElectric && !current.IsElectric ||
		named.IsIndoor && !current.IsIndoor ||
		named.IsVirtual && !current.IsVirtual
}

func (s Snapshot) namedModifiers(current Snapshot) Snapshot {
	named := s
	if s.Sport != current.Sport && s.Sport != "fitness_equipment" && s.broaderThan(current) {
		implied, _ := Snapshot{Sport: s.Sport}.Normalized()
		named.IsElectric = s.IsElectric && !implied.IsElectric
		named.IsIndoor = s.IsIndoor && !implied.IsIndoor
		named.IsVirtual = s.IsVirtual && !implied.IsVirtual
	}
	return named
}
