package geodata

import (
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// ---------------------------------------------------------------------------
// Steps of one area
// ---------------------------------------------------------------------------

type stepBuilder struct {
	r    rates
	plan AreaPlan
	// freed are the sources already counted as freed in this preview.
	freed map[string]bool
	// conditional marks the steps added next as Conditional.
	conditional bool
}

func (b *stepBuilder) add(s PlanStep) {
	s.Basis = BasisDefault
	s.Conditional = b.conditional
	if s.sizeMeasured && (s.dbMeasured || (s.DatabasePersistent == 0 && s.DatabaseTransient == 0)) &&
		(s.secondsMeasured || s.removal) {
		s.Basis = BasisMeasured
	}
	if s.Volumes == nil {
		s.Volumes = []PlanVolume{}
	}
	b.plan.Steps = append(b.plan.Steps, s)
}

// sourceSeconds returns the duration of an OSM step from its rate.
func (b *stepBuilder) sourceSeconds(step StepID, bytes int64) (float64, bool) {
	rate, ok := b.r.secPerMB[step]
	if !ok {
		return 0, false
	}
	return rate * float64(bytes) / mb, true
}

// cellStep adds a grid step over cells cells, newCells of them not on disk
// yet. A step with no cell is shown too: the run executes it (a coverage or
// tile step records the area's new generation although every cell is
// current; a segment step checks present cells upstream), with no space
// and no duration.
func (b *stepBuilder) cellStep(step StepID, kind CellKind, cells, newCells int, persistentStart, transientStart int64) {
	cells = max(cells, 0)
	per, measured := b.r.bytesPerCell[kind]
	if !measured {
		per = float64(persistentStart)
	}
	transient := transientStart
	if transient == 0 {
		transient = int64(per)
	}
	if cells == 0 {
		transient = 0
	}
	s := PlanStep{
		Step: step, Cells: cells, sizeMeasured: measured, dbMeasured: true,
		Volumes: []PlanVolume{{Name: kindVolume(kind), Persistent: int64(per * float64(newCells)), Transient: transient}},
	}
	if rate, ok := b.r.secPerCell[step]; ok {
		s.Seconds, s.secondsMeasured = rate*float64(cells), true
	} else {
		s.Seconds = startSecondsPerCell[step] * float64(cells)
	}
	b.add(s)
}

func kindVolume(kind CellKind) string {
	for _, f := range AllFeatures {
		if slices.Contains(f.CellKinds(), kind) {
			return f.Volume()
		}
	}
	return ""
}

// sourceFetchKind is shared by the step estimate and the per-file preview.
// It is called only when source_fetch is actually in the plan.
func sourceFetchKind(a Area, in areaInputs, id string) string {
	switch {
	case in.sources[id].State != SourcePresent || a.HasOp(OpRedownload):
		return FetchDownload
	case a.RefreshRequestedAt == nil:
		return ""
	case in.tooOld[id]:
		return FetchDownload
	default:
		return FetchPatch
	}
}

// fetchStep estimates source_fetch: per source a download (not on disk, a
// redownload op, or too old to patch on a refresh) or a patch (a refresh).
func (b *stepBuilder) fetchStep(s WorkState, in areaInputs) []PlanWarning {
	var warns []PlanWarning
	a := s.Area
	st := PlanStep{Step: StepSourceFetch, sizeMeasured: true, dbMeasured: true}
	var vol PlanVolume
	secMeasured := true
	for _, id := range a.SourceIDs {
		src, ok := in.sources[id]
		size := in.sizes[id]
		present := ok && src.State == SourcePresent
		kind := sourceFetchKind(a, in, id)
		if kind == "" {
			continue
		}
		if present && kind == FetchDownload && !s.Work.HasOp(OpRedownload) && !s.Work.HasOp(OpRedownloadIfTooOld) {
			warns = append(warns, PlanWarning{Code: WarnRedownloadNeeded,
				Params: map[string]any{"area": a.ID, "source": id, "download_bytes": size.downloadBytes()}})
		}
		if !size.measured {
			st.sizeMeasured = false
		}
		if kind == FetchDownload {
			st.DownloadBytes += size.downloadBytes()
			if present {
				// The full new file exists beside the old one until the rename.
				vol.Transient = max(vol.Transient, size.bytes)
				if src.SizeBytes == nil || *src.SizeBytes <= 0 || size.replacementUnknown {
					vol.PersistentUnknown = true
					st.sizeMeasured = false
				} else {
					delta := size.bytes - *src.SizeBytes
					vol.Persistent += delta
					vol.savings += max(-delta, 0)
				}
			} else {
				vol.Persistent += size.bytes
			}
		} else {
			vol.Transient = max(vol.Transient, size.bytes) // patch output
		}
		if rate, ok := b.r.secPerMBFetch[kind]; ok {
			st.Seconds += rate * float64(size.bytes) / mb
		} else {
			secMeasured = false
		}
	}
	vol.Name = tasks.VolumeOSM
	st.Volumes = []PlanVolume{vol}
	st.secondsMeasured = secMeasured
	b.add(st)
	return warns
}

// extractStep estimates osm_extract of a rectangle (extractNeed). The
// duration scales with the sources, which the extract reads whole.
func (b *stepBuilder) extractStep(a Area, in areaInputs) {
	st := PlanStep{Step: StepOSMExtract, dbMeasured: true, Volumes: []PlanVolume{extractNeed(in.extract)}}
	st.Seconds, st.secondsMeasured = b.sourceSeconds(StepOSMExtract, in.sourceBytes(a))
	b.add(st)
}

// extractNeed returns the space a build of the rectangle's own file needs on
// the osm volume. osm.BuildExtract holds at most two copies of the new file
// at a time (the parts and their merge, then the merge and the output; each
// copy is the extract with its country boundaries, as e.bytes counts it),
// beside the old file until the rename. Persistent is the growth of the
// file (never below 0: a smaller new file does not lower the area's need);
// transient is the rest of the peak.
func extractNeed(e extractFile) PlanVolume {
	peak := 2 * e.bytes
	persistent := max(e.bytes-e.present, 0)
	return PlanVolume{Name: tasks.VolumeOSM, Persistent: persistent, Transient: peak - persistent}
}

// importStep estimates osm_import: the filtered copy of the files it reads
// (the sources of a catalogue area, the own file of a rectangle) on the osm
// volume, the tables' growth on a first import and their peak on any. The
// peak is counted from the size before the import and so contains that
// growth: a first import books only the rest of it as transient. The
// import keeps the filtered copy: a new one is persistent, one that replaces
// a stale copy exists beside it until the rename. Only a newer copy with
// the current filter is reused if the plan keeps the source. A rectangle whose
// own file is missing or older than a source while osm_extract does not run
// is cut again by the import, which then books the extract's space and time.
func (b *stepBuilder) importStep(a Area, in areaInputs, sourceBytes int64) {
	filteredF, filteredMeasured := b.r.filteredPerByte, b.r.filteredPerByte > 0
	if !filteredMeasured {
		filteredF = startFilteredPerSourceByte
	}
	fetched := b.plan.HasStep(StepSourceFetch)
	vol := PlanVolume{Name: tasks.VolumeOSM}
	st := PlanStep{Step: StepOSMImport, sizeMeasured: true}
	// recut: the import cuts a rectangle's missing or stale file itself
	// (ensureExtract) when osm_extract is not part of the run; its space
	// and time are the import's then.
	var recut bool
	var recutSeconds float64
	recutMeasured := true
	if a.Kind == AreaKindBBox {
		fetched = b.plan.HasStep(StepOSMExtract)
		if !fetched && in.extract.stale {
			recut, fetched = true, true
			vol = extractNeed(in.extract)
			recutSeconds, recutMeasured = b.sourceSeconds(StepOSMExtract, in.sourceBytes(a))
		}
	}
	for _, size := range in.importFiles(a) {
		if !size.measured {
			st.sizeMeasured = false
		}
		f := size.filtered
		copyBytes := int64(filteredF * float64(size.bytes))
		switch {
		case f.fresh && !fetched:
			continue
		case f.exists:
			vol.Transient = max(vol.Transient, copyBytes)
		default:
			vol.Persistent += copyBytes
		}
		if !filteredMeasured {
			st.sizeMeasured = false
		}
	}
	st.Volumes = []PlanVolume{vol}
	// The disk check protects against a full disk, so understating the
	// database is the dangerous direction: a measured factor may lower an
	// estimate only where it is representative. The peak grows faster than
	// the source (5.9 times a 48 MB source, 12.6 times a 308 MB one), so a
	// measured peak never goes below the start value. The lasting growth
	// is nearly proportional (3.5 and 3.7 times the source); a measured
	// factor stands unless every region it comes from is smaller than half
	// the source planned, then the start value is its floor.
	peakF, peakMeasured := dbFactor(b.r.dbPeakPerByte, startDBPeakPerSourceByte, true)
	st.dbMeasured = peakMeasured
	st.DatabaseTransient = int64(peakF * float64(sourceBytes))
	if a.OSMGeneration == 0 {
		small := b.r.dbPerByteMaxSource > 0 && 2*b.r.dbPerByteMaxSource < sourceBytes
		persistentF, persistentMeasured := dbFactor(b.r.dbPerByte, startDBPerSourceByte, small)
		st.DatabasePersistent = int64(persistentF * float64(sourceBytes))
		st.dbMeasured = st.dbMeasured && persistentMeasured
		// Both figures together are the peak, or the lasting growth alone
		// where a measured one exceeds it.
		st.DatabaseTransient = max(st.DatabaseTransient-st.DatabasePersistent, 0)
	}
	st.Seconds, st.secondsMeasured = b.sourceSeconds(StepOSMImport, sourceBytes)
	if recut {
		st.Seconds += recutSeconds
		st.secondsMeasured = st.secondsMeasured && recutMeasured
	}
	b.add(st)
}

// dbFactor returns the database factor of an import: the measured one, or
// the start value when nothing is measured or, with floor, when the start
// value is larger. measured reports whether a measured factor exists: a
// floored figure counts as measured too, because the floor is a deliberate
// safety value, not a rough guess, and the disk check must not add its
// margin for rough figures on top of it.
func dbFactor(measured, start float64, floor bool) (float64, bool) {
	switch {
	case measured <= 0:
		return start, false
	case floor && start > measured:
		return start, true
	}
	return measured, true
}

// enrichStep estimates osm_enrich: the first enrichment of an area rewrites
// its ways and grows the tables; a later one replaces rows of a reimport,
// whose peak the import step books.
func (b *stepBuilder) enrichStep(a Area, sourceBytes int64) {
	st := PlanStep{Step: StepOSMEnrich, sizeMeasured: true, dbMeasured: true}
	if a.EnrichedGeneration == 0 {
		f := b.r.dbEnrichPerByte
		if f <= 0 {
			f, st.dbMeasured = startDBEnrichPerSourceByte, false
		}
		st.DatabasePersistent = int64(f * float64(sourceBytes))
	}
	st.Seconds, st.secondsMeasured = b.sourceSeconds(StepOSMEnrich, sourceBytes)
	b.add(st)
}

// removalStep estimates osm_remove and source_remove: the source files no
// other area with osm_data lists are freed, each once per preview. others
// are the areas that remain (without those being deleted). An area without
// osm_data (map only) lists sources it never downloads; like the removal
// step itself (sourceRemove), it does not keep a file.
func (b *stepBuilder) removalStep(step StepID, a Area, in areaInputs, others []Area) []PlanWarning {
	st := PlanStep{Step: step, sizeMeasured: true, dbMeasured: true, removal: true}
	if step != StepSourceRemove {
		b.add(st)
		return nil
	}
	var warns []PlanWarning
	for _, id := range a.SourceIDs {
		var users []string
		for _, o := range others {
			if o.ID != a.ID && o.HasFeature(FeatureOSMData) && slices.Contains(o.SourceIDs, id) {
				users = append(users, o.ID)
			}
		}
		if len(users) > 0 {
			warns = append(warns, PlanWarning{Code: WarnSourceShared,
				Params: map[string]any{"area": a.ID, "source": id, "areas": users}})
			continue
		}
		if b.freed[id] {
			continue
		}
		if src, ok := in.sources[id]; ok && src.State == SourcePresent && src.SizeBytes != nil {
			st.FreedBytes += *src.SizeBytes
			if b.freed != nil {
				b.freed[id] = true
			}
		}
	}
	// A rectangle's own extract is never shared.
	if a.Kind == AreaKindBBox {
		st.FreedBytes += in.extract.present
	}
	b.add(st)
	return warns
}

// finish computes the area's duration estimate: the sum of the steps when
// every step has a measured figure. Otherwise, when the plan has an OSM step,
// the larger of the measured sum and the start value per megabyte of the
// area's source files (§ time limit; startSecondsPerSourceMB); without an OSM step the sources
// are not read, so the grid steps' start values per cell stand in for the
// steps without a measured figure.
func (b *stepBuilder) finish(a Area, in areaInputs) AreaPlan {
	p := b.plan
	if p.Steps == nil {
		p.Steps = []PlanStep{}
	}
	var measured, withStart float64
	all, osmStep := true, false
	for _, s := range p.Steps {
		if s.removal {
			continue
		}
		switch s.Step {
		case StepSourceFetch, StepOSMExtract, StepOSMImport, StepOSMEnrich:
			osmStep = true
		}
		withStart += s.Seconds
		if s.secondsMeasured {
			measured += s.Seconds
		} else {
			all = false
		}
	}
	p.Seconds, p.Basis = measured, BasisMeasured
	if all {
		return p
	}
	p.Basis = BasisDefault
	if !osmStep {
		p.Seconds = withStart
		return p
	}
	// The work after the import scales with what it reads; a rectangle's
	// download and extract read its sources whole.
	start := startSecondsPerSourceMB(p) * float64(in.importBytes(a)) / mb
	if a.Kind == AreaKindBBox && (p.HasStep(StepSourceFetch) || p.HasStep(StepOSMExtract)) {
		start += StartSecondsPerSourceMBMapOnly * float64(in.sourceBytes(a)) / mb
	}
	p.Seconds = max(measured, start)
	return p
}

// startSecondsPerSourceMB returns the start value per source megabyte of a
// plan with an OSM step: the lower one when the plan's work is the map data
// alone.
func startSecondsPerSourceMB(p AreaPlan) float64 {
	for _, s := range p.Steps {
		if _, ok := cellStepKind[s.Step]; ok {
			return StartSecondsPerSourceMB
		}
	}
	return StartSecondsPerSourceMBMapOnly
}
