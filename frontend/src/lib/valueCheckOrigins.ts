import type { TFunction } from 'i18next'
import type { RecordingGroup } from '@/api/types'
import type { ActivityDetail, ValueCheck, ValueMetricName, ValueMetricState } from '@/api/valueCheck'
import { recordingLabels, isFusion } from '@/lib/recordingLabels'
import { canonicalUuid, sameId } from '@/lib/uuid'
import { NATURAL_SOURCE } from '@/lib/valueCheckFormat'
import { fileOriginKey, sourceKey } from '@/lib/valueCheckLabels'
import { effectiveSibling } from '@/lib/valueSourceOptions'

export type ReadState = 'ready' | 'pending' | 'error'

export interface RecordingContext {
  fused: boolean
  grouped: boolean
  labels: ReadonlyMap<string, string>
  members: RecordingGroup['members']
  hasCurrentGroup: boolean
}

export function recordingContext(
  t: TFunction,
  activity: ActivityDetail,
  group?: RecordingGroup | null,
  others?: ReadonlyMap<string, ActivityDetail | undefined>,
): RecordingContext {
  const members = group?.members ?? []
  return {
    grouped: !!group || !!activity.recording_group_id,
    fused: isFusion(
      activity,
      members.find(m => sameId(m.activity_id, activity.id)),
    ),
    labels: recordingLabels(t, members, activity, others),
    members,
    hasCurrentGroup: !!group,
  }
}

export function siblingLabel(context: RecordingContext, openedId: string, id?: string) {
  if (!id || sameId(id, openedId) || !context.members.some(m => sameId(id, m.activity_id))) return undefined
  return context.labels.get(canonicalUuid(id))
}

/** A file origin describes a pair of elevation totals, not necessarily its supplemented loss.
 * A merge can carry totals over even when its file origin says they were derived. */
export function importDescription(
  t: TFunction,
  context: RecordingContext,
  metric: ValueMetricName,
  state: ValueMetricState,
) {
  const hasLoss = context.grouped && metric === 'elevation' && state.file_loss_value != null
  if (!state.file_origin || (state.file_value == null && !hasLoss)) {
    return { label: t(sourceKey(metric, 'file', null)), sub: null }
  }
  const imported = t('valueCheck.source.file')
  if (context.fused || (context.grouped && !context.hasCurrentGroup))
    return { label: imported, sub: t('common.unknown') }
  if (context.grouped && metric === 'elevation') return { label: imported, sub: null }
  const origin = state.file_origin
  return { label: t(sourceKey(metric, 'file', origin)), sub: t(fileOriginKey(origin)) }
}

interface OriginState {
  detail: ReadState
  group: ReadState
  check: ReadState
  pending: ReadonlySet<ValueMetricName>
}

type Total = ValueMetricName | 'descent'
export type TotalOrigins = Record<Total, string | undefined>

const siblingKeys = {
  distance: 'activityDetail.overview.siblingGps',
  elevation: 'activityDetail.overview.siblingGain',
  descent: 'activityDetail.overview.siblingLoss',
}

function importedTotal(t: TFunction, context: RecordingContext, total: Total, state: ValueMetricState) {
  // A migrated decision may keep the previous totals even after falling back to file.
  const value = total === 'descent' ? state.file_loss_value : state.file_value
  if (!state.file_origin || value == null) return t('common.unknown')
  const metric = total === 'descent' ? 'elevation' : total
  const { label, sub } = importDescription(t, context, metric, state)
  return sub ?? label
}

function sourceText(
  t: TFunction,
  context: RecordingContext,
  activity: ActivityDetail,
  total: Total,
  state: ValueMetricState,
) {
  const metric = total === 'descent' ? 'elevation' : total
  const source = state.effective_source
  const unknown = t('common.unknown')
  if (source === 'file') return importedTotal(t, context, total, state)
  if (state.fallback) return unknown
  if (source === 'group' && total !== 'moving_time') {
    const name = siblingLabel(context, activity.id, effectiveSibling(state))
    return name ? t(siblingKeys[total], { name }) : unknown
  }
  if (source === NATURAL_SOURCE[metric] || (source === 'dem' && metric === 'elevation')) {
    return t(sourceKey(metric, source, null))
  }
  return unknown
}

function currentVersion(check: ValueCheck, metric: ValueMetricName, embedded: ActivityDetail['value_check']) {
  const state = check[metric]
  if (check.stale !== false || check.recompute_pending !== false || !Number.isInteger(check.algorithm_version))
    return false
  if (
    !Number.isInteger(state.version) ||
    state.version < 0 ||
    state.split_pending !== false ||
    state.transition === undefined
  )
    return false
  if (embedded === undefined) return true
  return embedded?.algorithm_version === check.algorithm_version && embedded[metric]?.version === state.version
}

function evidenceStatus(
  reads: OriginState,
  context: RecordingContext,
  check: ValueCheck | null | undefined,
  metric: ValueMetricName,
): ReadState {
  const state = check?.[metric]
  const required = [reads.detail, reads.check]
  if (context.grouped && (state?.effective_source === 'group' || state?.effective_source === 'file'))
    required.push(reads.group)
  if (
    required.includes('pending') ||
    reads.pending.has(metric) ||
    check?.recompute_pending ||
    state?.split_pending ||
    state?.transition?.state === 'pending'
  )
    return 'pending'
  return required.includes('error') ? 'error' : 'ready'
}

/** Compare unformatted, gross totals. Equality can rule a source out, never identify one. */
export function totalOrigins(
  t: TFunction,
  activity: ActivityDetail,
  context: RecordingContext,
  check: ValueCheck | null | undefined,
  reads: OriginState,
): TotalOrigins | undefined {
  if ((!context.grouped && !context.fused) || activity.sport_type === 'multisport') return undefined
  const embedded = activity.value_check
  function origin(total: Total, raw: number | null | undefined) {
    if (raw == null) return total === 'distance' ? t('activityDetail.overview.missing') : undefined
    const metric = total === 'descent' ? 'elevation' : total
    const state = check?.[metric]
    const status = evidenceStatus(reads, context, check, metric)
    if (status === 'pending') return undefined
    const effective = total === 'descent' ? state?.effective_loss_value : state?.effective_value
    if (status === 'error' || !check || !state || !currentVersion(check, metric, embedded) || effective !== raw)
      return t('common.unknown')
    return sourceText(t, context, activity, total, state)
  }
  return {
    distance: origin('distance', activity.distance_m),
    elevation: origin('elevation', activity.elevation_gain_m),
    descent: origin('descent', activity.elevation_loss_m),
    moving_time: origin('moving_time', activity.moving_time_s),
  }
}
