import type { DEMAvailability, QualityTier, ValueMetricName, ValueMetricState, ValueSource } from '@/api/valueCheck'

// Options of the source selection (data corrections): which sources a metric
// offers, which one is in effect, and the request body a source stands for.

/** Only an effective group decision identifies a sibling. */
export function effectiveSibling(state: ValueMetricState) {
  return state.effective_source === 'group' && state.decision?.source === 'group' && !state.fallback
    ? state.decision.source_activity_id
    : undefined
}

/** One selectable source of a metric. */
export interface SourceOption {
  /** Unique within the metric (group options by sibling id). */
  key: string
  source: ValueSource
  label?: string
  sourceActivityId?: string
  /** Gain (elevation) or the value; null renders as a dash. */
  value: number | null
  lossValue?: number | null
  /** Text instead of the value (DEM before applying, recording under DEM). */
  note?: string
  tier?: QualityTier
  /** Translated quality reasons of a candidate, under the label. */
  reasons?: string[]
  /** Line under the label: member name, method, origin. */
  sub?: string | null
  disabled: boolean
  /** Visible reason of a disabled option. */
  disabledReason?: string
}

// DEM reasons that hide the option instead of greying it out: the server has
// no elevation model, or the elevation was not checked (nothing to replace).
const DEM_HIDDEN_REASONS: ReadonlySet<string> = new Set(['capability_unavailable', 'not_checked'])

function demVisible(metric: ValueMetricName, state: ValueMetricState, da: DEMAvailability | undefined): boolean {
  if (metric !== 'elevation' || !da) return false
  if (state.effective_source === 'dem') return true
  return !DEM_HIDDEN_REASONS.has(da.reason ?? '')
}

/** Whether an option is the effective source (group by the decision's sibling). */
export function isSelected(state: ValueMetricState, o: SourceOption): boolean {
  if (state.effective_source !== o.source) return false
  if (o.source !== 'group') return true
  return !!o.sourceActivityId && effectiveSibling(state) === o.sourceActivityId
}

/**
 * Options of one metric: the imported value, each candidate, the elevation
 * model (elevation, unless hidden), the recorded altitude while the model is
 * applied, and the decided source when no candidate carries it any more.
 * Translated texts come from `text`.
 */
export function sourceOptions(
  metric: ValueMetricName,
  state: ValueMetricState,
  text: {
    groupName: (activityId: string | undefined) => string
    method: (method: string) => string
    fileDescription: (metric: ValueMetricName, state: ValueMetricState) => { label: string; sub: string | null }
    qualityReason: (code: string) => string
    demReason: (da: DEMAvailability) => string
    demAfterApply: string
    switchBack: string
  },
): SourceOption[] {
  const file = text.fileDescription(metric, state)
  const out: SourceOption[] = [
    {
      key: 'file',
      source: 'file',
      value: state.file_value,
      lossValue: state.file_loss_value,
      label: file.label,
      sub: file.sub,
      disabled: false,
    },
  ]
  for (const [i, c] of state.candidates.entries()) {
    // The model's own candidate (on model altitude) is the DEM option below.
    if (c.source === 'dem' || c.source === 'file') continue
    out.push({
      key: c.source === 'group' ? `group-${c.source_activity_id ?? i}` : c.source,
      source: c.source,
      sourceActivityId: c.source_activity_id,
      value: c.value,
      lossValue: c.loss_value,
      tier: c.quality.tier,
      reasons: (c.quality.reasons ?? []).map(text.qualityReason),
      sub: c.source === 'group' ? text.groupName(c.source_activity_id) : c.method ? text.method(c.method) : null,
      disabled: false,
    })
  }

  const da = state.dem_availability
  if (demVisible(metric, state, da) && da) {
    const applied = da.applied || state.effective_source === 'dem'
    const demCandidate = state.candidates.find(c => c.source === 'dem')
    const value = applied
      ? (demCandidate?.value ?? (state.effective_source === 'dem' ? state.effective_value : null))
      : null
    const lossValue = applied
      ? (demCandidate?.loss_value ?? (state.effective_source === 'dem' ? state.effective_loss_value : null))
      : null
    const disabled = !da.available && !applied
    out.push({
      key: 'dem',
      source: 'dem',
      value,
      lossValue,
      // No model value before the model has been applied; a model that cannot
      // be applied says why instead (the reason below).
      note: applied || disabled ? undefined : text.demAfterApply,
      tier: applied ? demCandidate?.quality.tier : undefined,
      reasons: applied ? (demCandidate?.quality.reasons ?? []).map(text.qualityReason) : undefined,
      disabled,
      disabledReason: disabled ? text.demReason(da) : undefined,
    })
    // The recorded altitude is not stored while the model is applied:
    // choosing it restores it in one job.
    if (da.applied && !out.some(o => o.source === 'recording')) {
      out.push({ key: 'recording', source: 'recording', value: null, note: text.switchBack, disabled: false })
    }
  }

  const d = state.decision
  if (d && d.source !== 'file' && !out.some(o => isSelected(state, o))) {
    // A decided source without a candidate (e.g. the sibling left the group).
    if (state.effective_source === d.source) {
      out.push({
        key: `decision-${d.source}`,
        source: d.source,
        sourceActivityId: d.source_activity_id,
        value: state.effective_value,
        lossValue: state.effective_loss_value,
        sub: d.source === 'group' ? text.groupName(d.source_activity_id) : null,
        disabled: false,
      })
    }
  }
  return out
}

/** Request body of a decision for `source` (a group source names its sibling). */
export function sourceBody(
  source: ValueSource,
  sourceActivityId?: string,
): { source: ValueSource; source_activity_id?: string } {
  return sourceActivityId ? { source, source_activity_id: sourceActivityId } : { source }
}

/**
 * Sibling a failed change to the group pointed at: the transition does not
 * name it, so only the decided sibling or the group's only candidate qualify.
 */
export function failedGroupTarget(state: ValueMetricState): string | null {
  if (state.decision?.source === 'group' && state.decision.source_activity_id) return state.decision.source_activity_id
  const siblings = state.candidates.filter(c => c.source === 'group' && c.source_activity_id)
  return siblings.length === 1 ? (siblings[0].source_activity_id ?? null) : null
}

/** Key of the option a source points at (group options by sibling id). */
export function optionKeyFor(options: SourceOption[], source: ValueSource, sourceActivityId?: string): string {
  return (
    options.find(o => o.source === source && (source !== 'group' || o.sourceActivityId === sourceActivityId))?.key ??
    source
  )
}
