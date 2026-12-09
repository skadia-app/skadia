import { AlertTriangle, Info, RefreshCw, Sparkles } from 'lucide-react'
import { type ReactNode, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { Activity, RecordingGroup } from '@/api/types'
import {
  VALUE_METRICS,
  type DEMAvailability,
  type QualityTier,
  type ValueCheck,
  type ValueMetricName,
  type ValueMetricState,
  type ValuePolicy,
  type ValueSource,
} from '@/api/valueCheck'
import { DeviceRuleOffer } from '@/components/activity/DeviceRuleOffer'
import { QualityPill } from '@/components/activity/QualityPill'
import { linkButtonXs, primaryButtonXs, reviewIcon, secondaryButtonXs } from '@/components/activity/valueCheckStyles'
import { Spinner } from '@/components/ui/Spinner'
import { useValueCheckPolling, useValueDecision } from '@/hooks/useActivityValueCheck'
import { cn } from '@/lib/utils'
import {
  findCandidate,
  groupMemberName,
  offeredDevicePolicy,
  type UserDecisionAction,
  useValueFormatters,
} from '@/lib/valueCheckFormat'
import {
  demReasonKey,
  fileOriginKey,
  metricKey,
  qualityReasonKey,
  reasonKey,
  sourceKey,
  transitionFailureKey,
} from '@/lib/valueCheckLabels'
import {
  VALUE_REVIEW_SECTION_ID,
  type ValueReviewItem,
  valueReviewGroupId,
  valueReviewItem,
  valueReviewTone,
} from '@/lib/valueReview'

interface DataCorrectionsSectionProps {
  activity: Activity
  /** From useActivityValueCheck; null for a multisport parent, undefined while loading. */
  valueCheck?: ValueCheck | null
  /** Names the group candidates (values of the matching recordings). */
  recordingGroup?: RecordingGroup | null
}

/** One selectable source of a metric. */
export interface SourceOption {
  /** Unique within the metric (group options by sibling id). */
  key: string
  source: ValueSource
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
function isSelected(state: ValueMetricState, o: SourceOption): boolean {
  if (state.effective_source !== o.source) return false
  if (o.source !== 'group') return true
  return state.decision?.source_activity_id === o.sourceActivityId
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
    fileOrigin: (origin: string) => string
    qualityReason: (code: string) => string
    demReason: (da: DEMAvailability) => string
    demAfterApply: string
    switchBack: string
  },
): SourceOption[] {
  const fileKnown = state.file_value != null && state.file_origin != null
  const out: SourceOption[] = [
    {
      key: 'file',
      source: 'file',
      value: state.file_value,
      lossValue: state.file_loss_value,
      sub: fileKnown && state.file_origin ? text.fileOrigin(state.file_origin) : null,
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
      // No model value before the model has been applied.
      note: applied ? undefined : text.demAfterApply,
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

const sectionBox =
  'scroll-mt-20 rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT'

/**
 * Source of distance, elevation and moving time per activity: the imported
 * value, the values computed from the recording, the matching recording of
 * the group, and the elevation model. Each metric group starts with what the
 * value check found or is changing (correction, hint, running or failed
 * change) and its actions; the summary line at the metrics links here.
 * Selecting an option only marks it; the apply button below the group
 * stores the user decision, so stepping through the radios with the arrow
 * keys saves nothing and starts no job. The elevation model and the recorded
 * altitude change the stored altitude in a background job. Values are the
 * stored totals (lift distance and ascent included).
 */
export function DataCorrectionsSection({ activity, valueCheck, recordingGroup }: DataCorrectionsSectionProps) {
  if (!valueCheck) return null
  return (
    <SourceSelector
      key={activity.id}
      activity={activity}
      valueCheck={valueCheck}
      recordingGroup={recordingGroup ?? null}
    />
  )
}

/**
 * Request that keeps the current source of a metric and only clears its
 * failed change: a decision answered at once cancels the metric's failed
 * transition. Null when keeping the source would itself start a job (the
 * recorded altitude under the elevation model, the elevation model before it
 * is applied, an unknown imported distance) or needs a sibling not known.
 */
export function keepCurrentRequest(
  metric: ValueMetricName,
  state: ValueMetricState,
): { source: ValueSource; source_activity_id?: string } | null {
  const source = state.effective_source
  const demApplied = state.dem_availability?.applied ?? false
  if (source === 'group') {
    const sibling = state.decision?.source === 'group' ? state.decision.source_activity_id : undefined
    return sibling ? { source, source_activity_id: sibling } : null
  }
  if (metric === 'elevation' && (source === 'dem' ? !demApplied : demApplied)) return null
  if (metric === 'distance' && source === 'file' && state.file_origin == null) return null
  return { source }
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
function optionKeyFor(options: SourceOption[], source: ValueSource, sourceActivityId?: string): string {
  return (
    options.find(o => o.source === source && (source !== 'group' || o.sourceActivityId === sourceActivityId))?.key ??
    source
  )
}

function SourceSelector({
  activity,
  valueCheck,
  recordingGroup,
}: {
  activity: Activity
  valueCheck: ValueCheck
  recordingGroup: RecordingGroup | null
}) {
  const { t } = useTranslation()
  const fmt = useValueFormatters()
  const id = activity.id
  const polling = useValueCheckPolling(id)
  const decision = useValueDecision(id, valueCheck, {
    groupId: recordingGroup?.id,
    memberIds: recordingGroup?.members.map(m => m.activity_id),
    parentId: activity.parent_id,
  })
  // Option each request in flight goes to, for its spinner ('' for none).
  const [requested, setRequested] = useState<Partial<Record<ValueMetricName, string>>>({})
  // Option marked per metric and not applied yet.
  const [marked, setMarked] = useState<Partial<Record<ValueMetricName, string>>>({})
  const groupRefs = useRef<Partial<Record<ValueMetricName, HTMLFieldSetElement | null>>>({})
  // Metrics with a request in flight, as a stable key for the effect below.
  const inFlightKey = VALUE_METRICS.filter(m => decision.pendingMetrics.has(m)).join(',')
  const lastInFlight = useRef<ReadonlySet<string>>(new Set())
  // When a metric's request settles, its marked option is done (applied, or
  // reported by a toast) and the apply button goes away: keep the keyboard
  // focus in the metric's group instead of letting it fall back to the page.
  // Each metric settles on its own; another metric still in flight stays locked.
  useEffect(() => {
    const now = new Set(inFlightKey ? inFlightKey.split(',') : [])
    const settled = VALUE_METRICS.filter(m => lastInFlight.current.has(m) && !now.has(m))
    lastInFlight.current = now
    if (settled.length === 0) return
    setMarked(prev => {
      const next = { ...prev }
      for (const m of settled) delete next[m]
      return next
    })
    setRequested(prev => {
      const next = { ...prev }
      for (const m of settled) delete next[m]
      return next
    })
    const active = document.activeElement
    for (const m of settled) {
      const group = groupRefs.current[m]
      if (group && (!active || active === document.body || group.contains(active))) {
        group.querySelector<HTMLInputElement>('input[type="radio"]:checked')?.focus()
      }
    }
  }, [inFlightKey])
  // Device-rule offer per metric, after that metric's user decision.
  const [offers, setOffers] = useState<Partial<Record<ValueMetricName, ValuePolicy>>>({})
  const [dismissed, setDismissed] = useState<ReadonlySet<ValueMetricName>>(new Set())
  const deviceId = activity.recording_device_id ?? null
  // A closed offer (dismissed, or its apply dialog or status closed) takes
  // its focused control with it: put the focus back on the metric's choice
  // instead of letting it fall to the page.
  const refocusAfterOffer = useRef<ValueMetricName | null>(null)
  useEffect(() => {
    const m = refocusAfterOffer.current
    if (!m || offers[m]) return
    refocusAfterOffer.current = null
    const group = groupRefs.current[m]
    const active = document.activeElement
    if (group && (!active || active === document.body)) {
      ;(
        group.querySelector<HTMLInputElement>('input[type="radio"]:checked') ??
        group.querySelector<HTMLInputElement>('input[type="radio"]')
      )?.focus()
    }
  }, [offers])

  const text = {
    groupName: (aid: string | undefined) =>
      groupMemberName(recordingGroup?.members, aid) ?? t('valueCheck.selector.groupMember'),
    method: (m: string) => t(`valueCheck.movingMethod.${m}`),
    fileOrigin: (o: string) => t(fileOriginKey(o)),
    qualityReason: (code: string) => t(qualityReasonKey(code)),
    demReason: (da: DEMAvailability) =>
      t(demReasonKey(da.reason), { pct: da.coverage_pct != null ? Math.round(da.coverage_pct) : undefined }),
    demAfterApply: t('valueCheck.selector.demValueAfterApply'),
    switchBack: t('valueCheck.selector.recordingRequiresSwitchBack'),
  }

  // A metric shows when it has a choice, or when the value check has
  // something to say about it (a hint without candidates still needs Ignore).
  const groups = VALUE_METRICS.map(metric => ({
    metric,
    state: valueCheck[metric],
    item: valueReviewItem(metric, valueCheck[metric]),
    options: sourceOptions(metric, valueCheck[metric], text),
  })).filter(g => g.options.length > 1 || g.item)
  const runningGroup = groups.some(g => g.item?.kind === 'pending' || g.item?.kind === 'split')

  if (groups.length === 0 && !valueCheck.recompute_pending && !polling.stopped) return null

  // After a user decision: offer the matching device rule once per metric.
  // Each request carries its own callback, so the offer of a metric whose
  // request ends first survives another metric's request.
  const offerAfter = (metric: ValueMetricName, action: UserDecisionAction) => () => {
    const policy = offeredDevicePolicy(metric, action)
    setOffers(prev => {
      const next = { ...prev }
      if (deviceId && policy && !dismissed.has(metric)) next[metric] = policy
      else delete next[metric]
      return next
    })
  }

  const request = (metric: ValueMetricName, key: string) => setRequested(prev => ({ ...prev, [metric]: key }))

  const put = (
    metric: ValueMetricName,
    key: string,
    body: { source: ValueSource; source_activity_id?: string },
    action?: UserDecisionAction,
  ) => {
    request(metric, key)
    decision.put(metric, body, action ? { onSuccess: offerAfter(metric, action) } : undefined)
  }

  const choose = (metric: ValueMetricName, o: SourceOption) =>
    put(
      metric,
      o.key,
      o.source === 'group' && o.sourceActivityId
        ? { source: o.source, source_activity_id: o.sourceActivityId }
        : { source: o.source },
      { kind: 'choose', source: o.source },
    )

  const dismissOffer = (metric: ValueMetricName) => {
    refocusAfterOffer.current = metric
    setDismissed(prev => new Set(prev).add(metric))
    setOffers(prev => {
      const next = { ...prev }
      delete next[metric]
      return next
    })
  }

  const mark = (metric: ValueMetricName, key: string | null) =>
    setMarked(prev => {
      const next = { ...prev }
      if (key === null) delete next[metric]
      else next[metric] = key
      return next
    })

  // Label of the apply button: the elevation model and the recorded altitude
  // start a background job, so the button names it.
  const applyLabel = (metric: ValueMetricName, o: SourceOption, state: ValueMetricState) => {
    if (o.source === 'dem') return t('valueCheck.selector.applyDem')
    if (metric === 'elevation' && o.source === 'recording' && state.dem_availability?.applied)
      return t('valueCheck.selector.applyRecording')
    return t('valueCheck.notice.actions.apply')
  }

  const pollingStopped = (
    <span className="inline-flex flex-wrap items-center gap-x-2 gap-y-1">
      {t('valueCheck.pollingStopped')}
      <button
        type="button"
        className={cn(linkButtonXs, 'inline-flex items-center gap-1')}
        onClick={polling.refreshStatus}
      >
        <RefreshCw className="h-3 w-3" aria-hidden="true" />
        {t('valueCheck.notice.actions.refreshStatus')}
      </button>
    </span>
  )

  /**
   * What the value check found or is changing for one metric, with its
   * actions (hidden while an option is marked: one decision at a time).
   */
  const renderState = (
    item: ValueReviewItem,
    options: SourceOption[],
    busy: boolean,
    showActions: boolean,
  ): ReactNode => {
    const m = item.metric
    const metricName = t(metricKey(m))
    const tone = valueReviewTone(item.kind)
    let icon: ReactNode = <Info className="h-4 w-4" aria-hidden="true" />
    let heading: ReactNode
    const lines: ReactNode[] = []
    const actions: ReactNode[] = []
    let withLift = false

    const button = (style: string, key: string, label: string, onClick: () => void) => (
      <button
        key={key}
        type="button"
        className={cn(style, 'aria-disabled:cursor-not-allowed aria-disabled:opacity-50')}
        aria-disabled={busy || undefined}
        onClick={() => {
          if (!busy) onClick()
        }}
      >
        {label}
      </button>
    )
    const reapplyDem = () =>
      button(secondaryButtonXs, 'reapplyDem', t('valueCheck.notice.actions.reapplyDem'), () =>
        put(m, optionKeyFor(options, 'dem'), { source: 'dem' }),
      )
    const fileValue = (s: ValueMetricState) =>
      s.file_value == null ? t(sourceKey(m, 'file', null)) : fmt.value(m, s.file_value)
    const reasonText = (s: ValueMetricState) =>
      t(reasonKey(s.reason_code, s.reason_params), fmt.reasonParams(m, s.reason_params))
    // Hides a failed change by keeping the current source (when that needs no job).
    const dismissFailure = () => {
      const keep = keepCurrentRequest(m, valueCheck[m])
      if (!keep) return
      actions.push(
        button(linkButtonXs, 'dismiss', t('valueCheck.notice.actions.dismiss'), () =>
          put(m, optionKeyFor(options, keep.source, keep.source_activity_id), keep),
        ),
      )
    }

    switch (item.kind) {
      case 'split':
        icon = <Spinner className="h-4 w-4" />
        heading = t('valueCheck.notice.title.split')
        // Replaces the elevation actions: the backend refuses them until the split is done.
        lines.push(t('valueCheck.selector.splitPending'))
        if (polling.stopped) lines.push(pollingStopped)
        break
      case 'pending':
        icon = <Spinner className="h-4 w-4" />
        heading = t('valueCheck.notice.title.pending', { metric: metricName })
        if (polling.stopped) lines.push(pollingStopped)
        break
      case 'splitFailed': {
        icon = <AlertTriangle className="h-4 w-4" aria-hidden="true" />
        const split = item.transition.split
        lines.push(t(transitionFailureKey(item.transition.failed_code)))
        if (split?.done) {
          heading = t('valueCheck.notice.title.splitFailedAfter')
          actions.push(reapplyDem())
          actions.push(
            <Link key="part2" to={`/activities/${split.new_activity_id}`} className={linkButtonXs}>
              {t('valueCheck.notice.actions.openPart2')}
            </Link>,
          )
        } else {
          heading = t('valueCheck.notice.title.splitFailedBefore')
          actions.push(
            <Link key="editor" to={`/activities/${id}/edit`} className={linkButtonXs}>
              {t('valueCheck.notice.actions.openEditor')}
            </Link>,
          )
          dismissFailure()
        }
        break
      }
      case 'failed': {
        icon = <AlertTriangle className="h-4 w-4" aria-hidden="true" />
        heading = t('valueCheck.notice.title.failed', { metric: metricName })
        lines.push(t(transitionFailureKey(item.transition.failed_code)))
        const tr = item.transition
        const retry = t('valueCheck.notice.actions.retry')
        if (tr.clear) {
          // Repeats the failed removal of the decision.
          actions.push(
            button(linkButtonXs, 'retry', retry, () => {
              request(m, 'file')
              decision.clear(m)
            }),
          )
        } else if (tr.target_source === 'group') {
          // The transition does not name the sibling: retry only when it is unambiguous.
          const sibling = failedGroupTarget(valueCheck[m])
          if (sibling) {
            actions.push(
              button(linkButtonXs, 'retry', retry, () =>
                put(m, optionKeyFor(options, 'group', sibling), { source: 'group', source_activity_id: sibling }),
              ),
            )
          }
        } else if (tr.target_source) {
          const source = tr.target_source
          actions.push(button(linkButtonXs, 'retry', retry, () => put(m, optionKeyFor(options, source), { source })))
        }
        dismissFailure()
        break
      }
      case 'fallback': {
        icon = <AlertTriangle className="h-4 w-4" aria-hidden="true" />
        const s = item.state
        heading = t('valueCheck.notice.title.fallback', { metric: metricName })
        lines.push(reasonText(s))
        withLift = true
        actions.push(
          button(primaryButtonXs, 'confirm', t('valueCheck.notice.actions.confirm'), () => {
            request(m, '')
            decision.acknowledge(m)
          }),
        )
        if (s.reason_code === 'dem_unavailable' && s.dem_availability?.available) actions.push(reapplyDem())
        break
      }
      case 'correction': {
        icon = <Sparkles className="h-4 w-4" aria-hidden="true" />
        const s = item.state
        const key = s.decision?.origin === 'device_rule' ? 'deviceRule' : 'auto'
        heading = t(`valueCheck.notice.title.${key}`, {
          metric: metricName,
          from: fileValue(s),
          to: fmt.value(m, s.effective_value),
        })
        if (s.file_loss_value != null && s.effective_loss_value != null) {
          lines.push(
            t('valueCheck.notice.lossLine', {
              from: fmt.value(m, s.file_loss_value),
              to: fmt.value(m, s.effective_loss_value),
            }),
          )
        }
        lines.push(reasonText(s))
        withLift = true
        actions.push(
          button(primaryButtonXs, 'confirm', t('valueCheck.notice.actions.confirm'), () => {
            request(m, '')
            decision.acknowledge(m)
          }),
        )
        actions.push(
          button(secondaryButtonXs, 'undo', t('valueCheck.notice.actions.undo'), () =>
            put(m, 'file', { source: 'file' }, { kind: 'undo' }),
          ),
        )
        break
      }
      case 'hint': {
        const s = item.state
        const sug = s.suggested
        const candidate = sug ? findCandidate(s, sug.source, sug.source_activity_id) : undefined
        if (sug && candidate) {
          heading = t('valueCheck.notice.title.hint', {
            metric: metricName,
            from: fileValue(s),
            to: fmt.value(m, candidate.value),
          })
          if (s.file_loss_value != null && candidate.loss_value != null) {
            lines.push(
              t('valueCheck.notice.lossLine', {
                from: fmt.value(m, s.file_loss_value),
                to: fmt.value(m, candidate.loss_value),
              }),
            )
          }
        } else {
          heading = t('valueCheck.notice.title.hintNoSuggestion', { metric: metricName, from: fileValue(s) })
        }
        lines.push(reasonText(s))
        withLift = true
        if (sug && candidate) {
          const body = sug.source_activity_id
            ? { source: sug.source, source_activity_id: sug.source_activity_id }
            : { source: sug.source }
          // Selects the suggested option and applies it in one step.
          actions.push(
            button(primaryButtonXs, 'apply', t('valueCheck.notice.actions.apply'), () =>
              put(m, optionKeyFor(options, sug.source, sug.source_activity_id), body, {
                kind: 'choose',
                source: sug.source,
              }),
            ),
          )
        }
        // One PUT closes the hint: a user decision needs no acknowledgement.
        actions.push(
          button(secondaryButtonXs, 'ignore', t('valueCheck.notice.actions.ignore'), () =>
            put(m, 'file', { source: 'file' }, { kind: 'ignore', verdict: s.verdict }),
          ),
        )
        break
      }
    }

    const lift = withLift ? fmt.liftNote(activity, m) : null
    if (lift) lines.push(lift)

    return (
      <div className="flex items-start gap-2 px-2 pb-2" data-kind={item.kind}>
        <span className={cn('mt-0.5 shrink-0', reviewIcon[tone])}>{icon}</span>
        <div className="min-w-0 flex-1">
          <p
            className={cn(
              'text-sm font-medium',
              tone === 'error' ? 'text-red-700 dark:text-red-300' : 'text-neutral-900 dark:text-neutral-100',
            )}
          >
            {heading}
          </p>
          {lines.map((line, i) => (
            <p key={i} className="mt-0.5 text-xs text-neutral-600 dark:text-neutral-400">
              {line}
            </p>
          ))}
          {showActions && actions.length > 0 && (
            <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-2">{actions}</div>
          )}
        </div>
      </div>
    )
  }

  return (
    <section
      id={VALUE_REVIEW_SECTION_ID}
      tabIndex={-1}
      aria-labelledby={`${VALUE_REVIEW_SECTION_ID}-title`}
      className={sectionBox}
    >
      <div className="px-4 py-3 bg-neutral-50 dark:bg-neutral-900/60 border-b border-neutral-200 dark:border-neutral-800">
        <h3
          id={`${VALUE_REVIEW_SECTION_ID}-title`}
          className="text-sm font-semibold text-neutral-700 dark:text-neutral-300"
        >
          {t('activityDetail.dataCorrections.title')}
        </h3>
        <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('valueCheck.selector.title')}</p>
      </div>
      <div className="divide-y divide-neutral-100 dark:divide-neutral-800">
        {groups.map(({ metric, state, item, options }) => {
          const tr = state.transition
          const pendingTransition = tr?.state === 'pending'
          const inFlight = decision.pendingMetrics.has(metric)
          const locked = state.split_pending || pendingTransition || inFlight
          const markedOption = options.find(o => o.key === marked[metric] && !isSelected(state, o)) ?? null
          // Spinner on the option the change goes to.
          const spinnerKey = inFlight
            ? (requested[metric] ?? null)
            : pendingTransition
              ? (options.find(o => o.source === (tr.clear ? 'file' : tr.target_source))?.key ?? null)
              : null
          const legendId = `value-source-${metric}-legend`
          // Notes for a metric without a state line (whose lines carry them otherwise).
          const notes: ReactNode[] = []
          if (state.fallback && !item) {
            // Acknowledged fallback: the imported value still applies.
            notes.push(
              <p key="fallback" className="flex items-start gap-1.5 text-amber-700 dark:text-amber-400">
                <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden="true" />
                {t(reasonKey(state.reason_code, state.reason_params), fmt.reasonParams(metric, state.reason_params))}
              </p>,
            )
          }
          const lift = fmt.liftNote(activity, metric)
          const liftInState = item?.kind === 'fallback' || item?.kind === 'correction' || item?.kind === 'hint'
          if (lift && !liftInState) notes.push(<p key="lift">{lift}</p>)

          return (
            // Focus target of the summary link; the fieldset below names the group once.
            <div
              key={metric}
              id={valueReviewGroupId(metric)}
              tabIndex={-1}
              className="scroll-mt-20 px-4 py-3 focus:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-DEFAULT sm:grid sm:grid-cols-[8rem_minmax(0,1fr)] sm:gap-4"
              data-metric={metric}
            >
              <div id={legendId} className="pb-2 text-sm font-medium text-neutral-800 dark:text-neutral-200 sm:pt-1.5">
                {t(metricKey(metric))}
              </div>
              <div className="min-w-0 space-y-1">
                {item && renderState(item, options, inFlight, !markedOption)}
                {/* Not `disabled` while locked: that would drop the keyboard focus
                    to the page. Locked radios are aria-disabled and ignore changes. */}
                <fieldset
                  ref={el => {
                    groupRefs.current[metric] = el
                  }}
                  aria-labelledby={legendId}
                  aria-busy={locked || undefined}
                >
                  <ul className="space-y-0.5">
                    {options.map(o => {
                      const selected = markedOption ? markedOption.key === o.key : isSelected(state, o)
                      const fileOrigin = state.file_value == null ? null : state.file_origin
                      const label = t(sourceKey(metric, o.source, fileOrigin))
                      const reasonId = o.disabledReason ? `value-source-${metric}-${o.key}-reason` : undefined
                      // An option with a note has no value yet; the note sits under the label so
                      // it never squeezes the label on narrow screens.
                      const gain = o.note
                        ? null
                        : metric === 'elevation' && o.value != null
                          ? `+${fmt.value(metric, o.value)}`
                          : fmt.value(metric, o.value)
                      const loss =
                        !o.note && metric === 'elevation' && o.lossValue != null
                          ? `−${fmt.value(metric, o.lossValue)}`
                          : null
                      return (
                        <li key={o.key}>
                          <label
                            title={o.disabledReason}
                            className={cn(
                              'flex items-start gap-3 rounded-lg px-2 py-1.5 text-sm transition-colors',
                              selected
                                ? 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15'
                                : 'hover:bg-neutral-100 dark:hover:bg-neutral-800',
                              o.disabled || locked ? 'cursor-not-allowed' : 'cursor-pointer',
                              o.disabled && 'hover:bg-transparent dark:hover:bg-transparent',
                              // Locked options are only aria-disabled (focus stays): look disabled anyway.
                              locked && 'opacity-60',
                            )}
                          >
                            <input
                              type="radio"
                              name={`value-source-${metric}`}
                              value={o.key}
                              className="mt-1 h-3.5 w-3.5 shrink-0 accent-accent-DEFAULT"
                              checked={selected}
                              disabled={o.disabled}
                              aria-disabled={locked || undefined}
                              aria-describedby={reasonId}
                              onChange={() => {
                                if (locked) return
                                mark(metric, isSelected(state, o) ? null : o.key)
                              }}
                            />
                            <span className="min-w-0 flex-1">
                              <span
                                className={cn(
                                  'flex items-center gap-1.5',
                                  // Greyed label only: the reason below must stay readable.
                                  o.disabled
                                    ? 'text-neutral-400 dark:text-neutral-500'
                                    : 'text-neutral-800 dark:text-neutral-200',
                                )}
                              >
                                {label}
                                {spinnerKey === o.key && (
                                  <span
                                    role="img"
                                    aria-label={t('valueCheck.notice.title.pending', { metric: t(metricKey(metric)) })}
                                  >
                                    <Spinner className="h-3.5 w-3.5 text-accent-DEFAULT" />
                                  </span>
                                )}
                              </span>
                              {o.sub && (
                                <span className="block text-xs text-neutral-500 dark:text-neutral-400">{o.sub}</span>
                              )}
                              {o.reasons && o.reasons.length > 0 && (
                                <span className="block text-xs text-neutral-500 dark:text-neutral-400">
                                  {o.reasons.join(' · ')}
                                </span>
                              )}
                              {o.disabledReason && (
                                <span id={reasonId} className="block text-xs text-neutral-500 dark:text-neutral-400">
                                  {o.disabledReason}
                                </span>
                              )}
                              {o.note && (
                                <span className="block text-xs text-neutral-500 dark:text-neutral-400">{o.note}</span>
                              )}
                            </span>
                            <span className="shrink-0 text-right tabular-nums text-neutral-900 dark:text-neutral-100">
                              {gain && <span className="block">{gain}</span>}
                              {loss && (
                                <span className="block text-xs text-neutral-500 dark:text-neutral-400">{loss}</span>
                              )}
                            </span>
                            <span className="flex w-14 shrink-0 justify-end pt-0.5">
                              {o.tier && <QualityPill tier={o.tier} />}
                            </span>
                          </label>
                        </li>
                      )
                    })}
                  </ul>
                  {markedOption && (inFlight || !locked) && (
                    <div className="flex flex-wrap items-center gap-x-3 gap-y-2 px-2 pt-2">
                      <button
                        type="button"
                        className={cn(primaryButtonXs, 'aria-disabled:cursor-not-allowed aria-disabled:opacity-50')}
                        aria-disabled={inFlight || undefined}
                        onClick={() => {
                          if (!inFlight) choose(metric, markedOption)
                        }}
                      >
                        {applyLabel(metric, markedOption, state)}
                      </button>
                      <button
                        type="button"
                        className={cn(linkButtonXs, 'aria-disabled:cursor-not-allowed aria-disabled:opacity-50')}
                        aria-disabled={inFlight || undefined}
                        onClick={() => {
                          if (!inFlight) mark(metric, null)
                        }}
                      >
                        {t('common.cancel')}
                      </button>
                    </div>
                  )}
                </fieldset>
                {notes.length > 0 && (
                  <div className="space-y-1 px-2 text-xs text-neutral-500 dark:text-neutral-400">{notes}</div>
                )}
                {offers[metric] && deviceId && (
                  <DeviceRuleOffer
                    key={`${metric}-${offers[metric]}`}
                    deviceId={deviceId}
                    metric={metric}
                    policy={offers[metric]}
                    onDismiss={() => dismissOffer(metric)}
                  />
                )}
              </div>
            </div>
          )
        })}
      </div>
      {/* Activity-wide states; a stopped poll of a metric change shows in its group. */}
      {(valueCheck.recompute_pending || (polling.stopped && !runningGroup)) && (
        <div
          className={cn(
            'space-y-1 px-4 py-2 text-xs text-neutral-500 dark:text-neutral-400',
            groups.length > 0 && 'border-t border-neutral-100 dark:border-neutral-800',
          )}
        >
          {valueCheck.recompute_pending && (
            <p className="flex items-center gap-2">
              <Spinner className="h-3.5 w-3.5 text-accent-DEFAULT" />
              {t('valueCheck.recomputePending')}
            </p>
          )}
          {polling.stopped && !runningGroup && <p>{pollingStopped}</p>}
        </div>
      )}
    </section>
  )
}
