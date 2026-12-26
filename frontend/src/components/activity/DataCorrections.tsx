import { importDescription, recordingContext, siblingLabel, type RecordingContext } from '@/lib/valueCheckOrigins'
import { AlertTriangle, Info, RefreshCw, Sparkles } from 'lucide-react'
import { type ReactNode, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { Activity, RecordingGroup } from '@/api/types'
import {
  VALUE_METRICS,
  type DEMAvailability,
  type ValueCheck,
  type ValueMetricName,
  type ValueMetricState,
  type ValuePolicy,
  type ValueSource,
  type ValueSuggestion,
} from '@/api/valueCheck'
import { DeviceRuleOffer } from '@/components/activity/DeviceRuleOffer'
import { QualityPill } from '@/components/activity/QualityPill'
import { linkButtonXs, primaryButtonXs, reviewIcon, secondaryButtonXs } from '@/components/activity/valueCheckStyles'
import { Spinner } from '@/components/ui/Spinner'
import { useValueCheckPolling, useValueDecision } from '@/hooks/useActivityValueCheck'
import { cn } from '@/lib/utils'
import {
  findCandidate,
  findingHeading,
  offeredDevicePolicy,
  type UserDecisionAction,
  useValueFormatters,
} from '@/lib/valueCheckFormat'
import {
  demReasonKey,
  metricKey,
  qualityReasonKey,
  reasonKey,
  sourceKey,
  transitionFailureKey,
} from '@/lib/valueCheckLabels'
import {
  failedGroupTarget,
  isSelected,
  optionKeyFor,
  type SourceOption,
  sourceBody,
  sourceOptions,
} from '@/lib/valueSourceOptions'
import {
  correctionKind,
  type ValueReviewItem,
  valueReviewGroupId,
  valueReviewItem,
  valueReviewLabel,
  valueReviewTone,
} from '@/lib/valueReview'

interface DataCorrectionsSectionProps {
  activity: Activity
  recordings?: RecordingContext
  /** From useActivityValueCheck; null for a multisport parent, undefined while loading. */
  valueCheck?: ValueCheck | null
  /** Names the group candidates (values of the matching recordings). */
  recordingGroup?: RecordingGroup | null
}

const blockList =
  'divide-y divide-neutral-100 overflow-hidden rounded-xl border border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800'

/**
 * Source of distance, elevation and moving time per activity: the imported
 * value, the values computed from the recording, the matching recording of
 * the group, and the elevation model. Each metric group starts with what the
 * value check found or is changing (correction, hint, preliminary finding,
 * running or failed change) and its actions. It is the body of the values and
 * sources dialog (`DataCorrectionsDialog`), which the metrics' menu entry,
 * markers and summary line open.
 * Selecting an option only marks it; the apply button below the group
 * stores the user decision, so stepping through the radios with the arrow
 * keys saves nothing and starts no job. The elevation model and the recorded
 * altitude change the stored altitude in a background job. Values are the
 * stored totals (lift distance and ascent included).
 */
export function DataCorrectionsSection({
  activity,
  valueCheck,
  recordingGroup,
  recordings,
}: DataCorrectionsSectionProps) {
  const { t } = useTranslation()
  if (!valueCheck) return null
  return (
    <SourceSelector
      key={activity.id}
      recordings={recordings ?? recordingContext(t, activity, recordingGroup)}
      activity={activity}
      valueCheck={valueCheck}
      recordingGroup={recordingGroup ?? null}
    />
  )
}

interface SourceOptionRowProps {
  metric: ValueMetricName
  option: SourceOption
  /** Radio state: the marked option, else the effective source. */
  selected: boolean
  /** A request or transition of the metric is running: the radios ignore changes. */
  locked: boolean
  /** A request goes to this option. */
  spinning: boolean
  /** The radio was changed (mark the option, or clear the mark when it is the effective source). */
  onToggle: () => void
}

function SourceOptionRow({ metric, option: o, selected, locked, spinning, onToggle }: SourceOptionRowProps) {
  const { t } = useTranslation()
  const fmt = useValueFormatters()
  const label = o.label ?? t(sourceKey(metric, o.source, null))
  const reasonId = o.disabledReason ? `value-source-${metric}-${o.key}-reason` : undefined
  // An option with a note has no value yet; the note sits under the label so
  // it never squeezes the label on narrow screens.
  const gain = o.note
    ? null
    : metric === 'elevation' && o.value != null
      ? `+${fmt.value(metric, o.value)}`
      : fmt.value(metric, o.value)
  const loss = !o.note && metric === 'elevation' && o.lossValue != null ? `−${fmt.value(metric, o.lossValue)}` : null
  return (
    <li>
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
            if (!locked) onToggle()
          }}
        />
        <span className="min-w-0 flex-1">
          <span
            className={cn(
              'flex items-center gap-1.5',
              // Greyed label only: the reason below must stay readable.
              o.disabled ? 'text-neutral-400 dark:text-neutral-500' : 'text-neutral-800 dark:text-neutral-200',
            )}
          >
            {label}
            {spinning && (
              <span role="img" aria-label={t('valueCheck.notice.title.pending', { metric: t(metricKey(metric)) })}>
                <Spinner className="h-3.5 w-3.5 text-accent-DEFAULT" />
              </span>
            )}
          </span>
          {o.sub && <span className="block wrap-anywhere text-xs text-neutral-500 dark:text-neutral-400">{o.sub}</span>}
          {o.reasons && o.reasons.length > 0 && (
            <span className="block text-xs text-neutral-500 dark:text-neutral-400">{o.reasons.join(' · ')}</span>
          )}
          {o.disabledReason && (
            <span id={reasonId} className="block text-xs text-neutral-500 dark:text-neutral-400">
              {o.disabledReason}
            </span>
          )}
          {o.note && <span className="block text-xs text-neutral-500 dark:text-neutral-400">{o.note}</span>}
        </span>
        <span className="shrink-0 text-right tabular-nums text-neutral-900 dark:text-neutral-100">
          {gain && <span className="block">{gain}</span>}
          {loss && <span className="block text-xs text-neutral-500 dark:text-neutral-400">{loss}</span>}
        </span>
        <span className="flex w-14 shrink-0 justify-end pt-0.5">{o.tier && <QualityPill tier={o.tier} />}</span>
      </label>
    </li>
  )
}

/**
 * An automatic or device-rule correction the user has confirmed: it no longer
 * has a review item, but it still is not the user's own choice.
 */
function confirmedCorrection(state: ValueMetricState, item: ValueReviewItem | null): boolean {
  const d = state.decision
  return !item && !!d && d.origin !== 'user' && d.source !== 'file' && state.review_state === 'acknowledged'
}

function omit<K extends string, V>(record: Partial<Record<K, V>>, keys: readonly K[]): Partial<Record<K, V>> {
  const next = { ...record }
  for (const key of keys) delete next[key]
  return next
}

function SourceSelector({
  recordings,
  activity,
  valueCheck,
  recordingGroup,
}: {
  activity: Activity
  valueCheck: ValueCheck
  recordings: RecordingContext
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
    setMarked(prev => omit(prev, settled))
    setRequested(prev => omit(prev, settled))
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
    groupName: (aid: string | undefined) => siblingLabel(recordings, id, aid) ?? t('valueCheck.selector.groupMember'),
    method: (m: string) => t(`valueCheck.movingMethod.${m}`),
    fileDescription: (metric: ValueMetricName, state: ValueMetricState) =>
      importDescription(t, recordings, metric, state),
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

  // After a user decision: offer the matching device rule once per metric.
  // Each request carries its own callback, so the offer of a metric whose
  // request ends first survives another metric's request.
  const offerAfter = (metric: ValueMetricName, action: UserDecisionAction) => () => {
    const policy = offeredDevicePolicy(metric, action)
    setOffers(prev =>
      deviceId && policy && !dismissed.has(metric) ? { ...prev, [metric]: policy } : omit(prev, [metric]),
    )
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

  // A source of the metric's options: the spinner goes to its option.
  const putSource = (
    metric: ValueMetricName,
    options: SourceOption[],
    source: ValueSource,
    sourceActivityId?: string,
    action?: UserDecisionAction,
  ) => put(metric, optionKeyFor(options, source, sourceActivityId), sourceBody(source, sourceActivityId), action)

  const choose = (metric: ValueMetricName, o: SourceOption) =>
    put(metric, o.key, sourceBody(o.source, o.source === 'group' ? o.sourceActivityId : undefined), {
      kind: 'choose',
      source: o.source,
    })

  const dismissOffer = (metric: ValueMetricName) => {
    refocusAfterOffer.current = metric
    setDismissed(prev => new Set(prev).add(metric))
    setOffers(prev => omit(prev, [metric]))
  }

  const mark = (metric: ValueMetricName, key: string | null) =>
    setMarked(prev => (key === null ? omit(prev, [metric]) : { ...prev, [metric]: key }))

  // Label of the apply button: the elevation model and the recorded altitude
  // start a background job, so the button names it.
  const applyLabel = (metric: ValueMetricName, o: SourceOption, state: ValueMetricState) => {
    if (o.source === 'dem') return t('valueCheck.selector.applyDem')
    if (metric === 'elevation' && o.source === 'recording' && state.dem_availability?.applied)
      return t('valueCheck.selector.applyRecording')
    return t('valueCheck.notice.actions.apply')
  }

  const reasonText = (metric: ValueMetricName, s: ValueMetricState) =>
    t(reasonKey(s.reason_code, s.reason_params), fmt.reasonParams(metric, s.reason_params))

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
        putSource(m, options, 'dem'),
      )
    const fileValue = (s: ValueMetricState) =>
      s.file_value == null ? t(sourceKey(m, 'file', null)) : fmt.value(m, s.file_value)
    // The suggestion of a finding (hint or preliminary) when a candidate
    // backs it; adds the descent line when the suggestion has a descent.
    const findingSuggestion = (
      f: Extract<ValueReviewItem, { kind: 'hint' | 'preliminary' }>,
    ): ValueSuggestion | null => {
      const s = f.state
      const sug = f.kind === 'hint' ? s.suggested : f.preliminary.suggested
      const candidate = sug ? findCandidate(s, sug.source, sug.source_activity_id) : undefined
      if (candidate && s.file_loss_value != null && candidate.loss_value != null) {
        lines.push(
          t('valueCheck.notice.lossLine', {
            from: fmt.value(m, s.file_loss_value),
            to: fmt.value(m, candidate.loss_value),
          }),
        )
      }
      return sug && candidate ? sug : null
    }
    // Selects the suggested option and applies it in one step.
    const applyButton = (label: string, sug: ValueSuggestion) =>
      button(primaryButtonXs, 'apply', label, () =>
        putSource(m, options, sug.source, sug.source_activity_id, { kind: 'choose', source: sug.source }),
      )
    const confirmButton = () =>
      button(primaryButtonXs, 'confirm', t('valueCheck.notice.actions.confirm'), () => {
        request(m, '')
        decision.acknowledge(m)
      })
    // Removes the failed change only: the decision and its origin stay.
    const dismissFailure = () =>
      actions.push(
        button(linkButtonXs, 'dismiss', t('valueCheck.notice.actions.dismiss'), () => {
          request(m, '')
          decision.dismiss(m)
        }),
      )

    switch (item.kind) {
      case 'split':
        icon = <Spinner className="h-4 w-4" />
        heading = valueReviewLabel(t, item)
        // Replaces the elevation actions: the backend refuses them until the split is done.
        lines.push(t('valueCheck.selector.splitPending'))
        if (polling.stopped) lines.push(pollingStopped)
        break
      case 'pending':
        icon = <Spinner className="h-4 w-4" />
        heading = valueReviewLabel(t, item)
        if (polling.stopped) lines.push(pollingStopped)
        break
      case 'splitFailed': {
        icon = <AlertTriangle className="h-4 w-4" aria-hidden="true" />
        const split = item.transition.split
        lines.push(t(transitionFailureKey(item.transition.failed_code)))
        if (split?.done) {
          heading = valueReviewLabel(t, item)
          actions.push(reapplyDem())
          actions.push(
            <Link key="part2" to={`/activities/${split.new_activity_id}`} className={linkButtonXs}>
              {t('valueCheck.notice.actions.openPart2')}
            </Link>,
          )
          dismissFailure()
        } else {
          heading = valueReviewLabel(t, item)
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
        heading = valueReviewLabel(t, item)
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
            actions.push(button(linkButtonXs, 'retry', retry, () => putSource(m, options, 'group', sibling)))
          }
        } else if (tr.target_source) {
          const source = tr.target_source
          actions.push(button(linkButtonXs, 'retry', retry, () => putSource(m, options, source)))
        }
        dismissFailure()
        break
      }
      case 'fallback': {
        icon = <AlertTriangle className="h-4 w-4" aria-hidden="true" />
        const s = item.state
        heading = t('valueCheck.notice.title.fallback', { metric: metricName })
        lines.push(reasonText(m, s))
        withLift = true
        actions.push(confirmButton())
        if (s.reason_code === 'dem_unavailable' && s.dem_availability?.available) actions.push(reapplyDem())
        break
      }
      case 'correction': {
        icon = <Sparkles className="h-4 w-4" aria-hidden="true" />
        const s = item.state
        heading = t(`valueCheck.notice.title.${correctionKind(s)}`, {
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
        lines.push(reasonText(m, s))
        withLift = true
        actions.push(confirmButton())
        // An automatic correction is taken back with its finding left open;
        // a device rule's correction becomes the user's own file decision.
        actions.push(
          button(secondaryButtonXs, 'undo', t('valueCheck.notice.actions.undo'), () => {
            if (s.decision?.origin === 'auto') {
              request(m, 'file')
              decision.revert(m, { onSuccess: offerAfter(m, { kind: 'undo' }) })
            } else put(m, 'file', { source: 'file' }, { kind: 'undo' })
          }),
        )
        break
      }
      case 'preliminary': {
        // Computed on read, stored nowhere: applying the suggestion is the user's own decision.
        const p = item.preliminary
        heading = findingHeading(t, fmt, item)
        const sug = findingSuggestion(item)
        lines.push(t(reasonKey(p.reason_code, p.reason_params), fmt.reasonParams(m, p.reason_params)))
        lines.push(t('valueCheck.notice.preliminaryNote'))
        withLift = true
        if (sug) actions.push(applyButton(t('valueCheck.notice.actions.applySuggestion'), sug))
        break
      }
      case 'hint': {
        const s = item.state
        heading = findingHeading(t, fmt, item)
        const sug = findingSuggestion(item)
        lines.push(reasonText(m, s))
        withLift = true
        if (sug) actions.push(applyButton(t('valueCheck.notice.actions.apply'), sug))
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
    <div className="space-y-3">
      {groups.length === 0 && (
        <p className="rounded-lg border border-neutral-200 bg-neutral-50 px-3 py-2 text-sm text-neutral-600 dark:border-neutral-700 dark:bg-neutral-800/50 dark:text-neutral-400">
          {t('valueCheck.selector.nothingToChoose')}
        </p>
      )}
      {groups.length > 0 && (
        <div className={blockList}>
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
                  {reasonText(metric, state)}
                </p>,
              )
            }
            const lift = fmt.liftNote(activity, metric)
            const liftInState =
              item?.kind === 'fallback' ||
              item?.kind === 'correction' ||
              item?.kind === 'hint' ||
              item?.kind === 'preliminary'
            if (lift && !liftInState) notes.push(<p key="lift">{lift}</p>)

            return (
              // Focus target when the dialog opens at a metric; the fieldset below names the group once.
              <div
                key={metric}
                id={valueReviewGroupId(metric)}
                tabIndex={-1}
                className="scroll-mt-4 px-4 py-3 focus:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-DEFAULT sm:grid sm:grid-cols-[8rem_minmax(0,1fr)] sm:gap-4"
                data-metric={metric}
              >
                <h3
                  id={legendId}
                  className="pb-2 text-sm font-semibold text-neutral-800 dark:text-neutral-200 sm:pt-1.5"
                >
                  {t(metricKey(metric))}
                </h3>
                <div className="min-w-0 space-y-1">
                  {item && renderState(item, options, inFlight, !markedOption)}
                  {confirmedCorrection(state, item) && (
                    <p className="flex items-center gap-1.5 px-2 pb-1 text-xs text-neutral-600 dark:text-neutral-400">
                      <Sparkles className="h-3.5 w-3.5 shrink-0 text-accent-DEFAULT" aria-hidden="true" />
                      {t(`valueCheck.selector.confirmed.${correctionKind(state)}`)}
                    </p>
                  )}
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
                      {options.map(o => (
                        <SourceOptionRow
                          key={o.key}
                          metric={metric}
                          option={o}
                          selected={markedOption ? markedOption.key === o.key : isSelected(state, o)}
                          locked={locked}
                          spinning={spinnerKey === o.key}
                          onToggle={() => mark(metric, isSelected(state, o) ? null : o.key)}
                        />
                      ))}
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
                  {state.decision?.origin === 'user' && !markedOption && !state.split_pending && (
                    // Removes the user's decision: the value check decides again (a hint returns, an automatic correction is redone).
                    <div className="flex flex-wrap items-center gap-x-3 gap-y-1 px-2 pt-1 text-xs text-neutral-500 dark:text-neutral-400">
                      <span>{t('valueCheck.selector.ownChoice')}</span>
                      <button
                        type="button"
                        className={cn(linkButtonXs, 'aria-disabled:cursor-not-allowed aria-disabled:opacity-50')}
                        aria-disabled={locked || undefined}
                        onClick={() => {
                          if (locked) return
                          request(metric, '')
                          decision.clear(metric)
                        }}
                      >
                        {t('valueCheck.selector.useAutomatic')}
                      </button>
                    </div>
                  )}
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
      )}
      {/* Activity-wide states; a stopped poll of a metric change shows in its group. */}
      {(valueCheck.recompute_pending || (polling.stopped && !runningGroup)) && (
        <div className="space-y-1 text-xs text-neutral-500 dark:text-neutral-400">
          {valueCheck.recompute_pending && (
            <p className="flex items-center gap-2">
              <Spinner className="h-3.5 w-3.5 text-accent-DEFAULT" />
              {t('valueCheck.recomputePending')}
            </p>
          )}
          {polling.stopped && !runningGroup && <p>{pollingStopped}</p>}
        </div>
      )}
    </div>
  )
}
