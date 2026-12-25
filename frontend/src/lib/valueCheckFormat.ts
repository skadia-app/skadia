import type { TFunction } from 'i18next'
import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import type { Activity, RecordingGroupMember } from '@/api/types'
import type {
  ValueCandidate,
  ValueMetricName,
  ValueMetricState,
  ValuePolicy,
  ValueSource,
  ValueVerdict,
} from '@/api/valueCheck'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { metricKey, sourceKey } from '@/lib/valueCheckLabels'
import type { ValueReviewItem } from '@/lib/valueReview'
import { formatDuration } from '@/lib/utils'
import { fmtNumber } from '@/lib/format'

// Formatting helpers of the source selector (data corrections) and the
// value check summary at the activity metrics. Values are the stored totals: for
// distance and elevation they include lift distance/ascent, which the
// headline metrics subtract.

const DISTANCE_PARAMS: ReadonlySet<string> = new Set(['lower_bound_m', 'frozen_distance_m'])
const ELEVATION_PARAMS: ReadonlySet<string> = new Set(['elev_bound_m', 'max_rise_m', 'max_drop_m'])
const DURATION_PARAMS: ReadonlySet<string> = new Set(['elapsed_s'])
// Params in the unit of the metric the reason belongs to.
const METRIC_PARAMS: ReadonlySet<string> = new Set([
  'file_value',
  'candidate_value',
  'sibling_value',
  'band_upper_value',
])

export interface ValueFormatters {
  /** A metric value in the user's units; null renders as a dash. */
  value: (metric: ValueMetricName, v: number | null | undefined) => string
  /** `reason_params` as interpolation values for the reason text. */
  reasonParams: (metric: ValueMetricName, params: Record<string, number> | undefined) => Record<string, string>
  /**
   * Note that the metric's values include the lift and the headline metrics
   * subtract it (unsigned amounts, ascent and descent named), or null.
   */
  liftNote: (activity: Activity, metric: ValueMetricName) => string | null
}

export function useValueFormatters(): ValueFormatters {
  const fmt = useUnitFormatters()
  const { t } = useTranslation()
  return useMemo(() => {
    const value = (metric: ValueMetricName, v: number | null | undefined): string => {
      if (v == null || Number.isNaN(v)) return '—'
      if (metric === 'distance') return fmt.formatDistance(v)
      if (metric === 'elevation') return fmt.formatElevation(v)
      return formatDuration(Math.round(v))
    }
    const reasonParams = (metric: ValueMetricName, params: Record<string, number> | undefined) => {
      const out: Record<string, string> = {}
      for (const [name, v] of Object.entries(params ?? {})) {
        if (METRIC_PARAMS.has(name)) out[name] = value(metric, v)
        else if (DISTANCE_PARAMS.has(name)) out[name] = fmt.formatDistance(v)
        else if (ELEVATION_PARAMS.has(name)) out[name] = fmt.formatElevation(v)
        else if (DURATION_PARAMS.has(name)) out[name] = formatDuration(Math.round(v))
        else out[name] = fmtNumber(v, 0, fmt.options.locale)
      }
      return out
    }
    const liftNote = (activity: Activity, metric: ValueMetricName): string | null => {
      if (activity.exclude_lift_subtraction) return null
      if (metric === 'distance') {
        const d = activity.lift_distance_m ?? 0
        return d > 0 ? t('valueCheck.notice.liftIncluded', { lift: fmt.formatDistance(d) }) : null
      }
      if (metric === 'elevation') {
        const up = activity.lift_ascent_m ?? 0
        const down = activity.lift_descent_m ?? 0
        const ascent = up > 0 ? fmt.formatElevation(up) : null
        const descent = down > 0 ? fmt.formatElevation(down) : null
        if (ascent && descent) return t('valueCheck.notice.liftIncludedElevation', { ascent, descent })
        if (ascent) return t('valueCheck.notice.liftIncludedAscent', { ascent })
        if (descent) return t('valueCheck.notice.liftIncludedDescent', { descent })
      }
      return null
    }
    return { value, reasonParams, liftNote }
  }, [fmt, t])
}

/** The candidate a suggestion points at (group candidates by sibling id). */
export function findCandidate(
  state: ValueMetricState,
  source: ValueSource,
  sourceActivityId?: string,
): ValueCandidate | undefined {
  return state.candidates.find(
    c => c.source === source && (source !== 'group' || c.source_activity_id === sourceActivityId),
  )
}

/**
 * Heading of a finding of the value check (hint, or preliminary finding of an
 * activity that was not checked yet): the imported value looks implausible,
 * with the suggested value when a candidate backs the suggestion.
 */
export function findingHeading(
  t: TFunction,
  fmt: ValueFormatters,
  item: Extract<ValueReviewItem, { kind: 'hint' | 'preliminary' }>,
): string {
  const s = item.state
  const m = item.metric
  const suggested = item.kind === 'hint' ? s.suggested : item.preliminary.suggested
  const candidate = suggested ? findCandidate(s, suggested.source, suggested.source_activity_id) : undefined
  const from = s.file_value == null ? t(sourceKey(m, 'file', null)) : fmt.value(m, s.file_value)
  const metric = t(metricKey(m))
  if (candidate) return t(`valueCheck.notice.title.${item.kind}`, { metric, from, to: fmt.value(m, candidate.value) })
  return t(`valueCheck.notice.title.${item.kind}NoSuggestion`, { metric, from })
}

/** Display name of a recording-group member, for group candidates. */
export function groupMemberName(
  members: readonly RecordingGroupMember[] | undefined,
  activityId: string | undefined,
): string | null {
  const m = members?.find(x => x.activity_id === activityId)
  if (!m) return null
  return m.recording_device_name ?? m.source_device ?? m.display_title ?? m.title ?? null
}

// ── Device-rule offer ──────────────────────────────────────────────────────

/** The source a `strict` device rule corrects to. */
export const NATURAL_SOURCE: Record<ValueMetricName, ValueSource> = {
  distance: 'gps',
  elevation: 'recording',
  moving_time: 'recording',
}

/** A user decision as far as the device-rule offer is concerned. */
export type UserDecisionAction =
  /** A source chosen in the selector (Übernehmen of a hint, or an option). */
  | { kind: 'choose'; source: ValueSource }
  /** Ignorieren of a hint with this verdict. */
  | { kind: 'ignore'; verdict: ValueVerdict | null }
  /** Rückgängig of an automatic or device-rule correction. */
  | { kind: 'undo' }

/**
 * Policy to offer for the recording device after a user decision, or null.
 * `strict` only after choosing the metric's natural replacement source (a
 * strict rule corrects only to that source); `trust` only after ignoring a
 * notable hint or undoing an automatic correction (trust still shows
 * impossible hints, so ignoring one is no reason to trust the device).
 */
export function offeredDevicePolicy(metric: ValueMetricName, action: UserDecisionAction): ValuePolicy | null {
  switch (action.kind) {
    case 'choose':
      return action.source === NATURAL_SOURCE[metric] ? 'strict' : null
    case 'ignore':
      return action.verdict === 'notable' ? 'trust' : null
    case 'undo':
      return 'trust'
  }
}
