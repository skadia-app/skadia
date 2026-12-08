import { AlertTriangle, ChevronDown, Info, RefreshCw, Sparkles } from 'lucide-react'
import { type ReactNode, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import type { Activity, RecordingGroup } from '@/api/types'
import {
  VALUE_METRICS,
  type ValueCheck,
  type ValueMetricName,
  type ValueMetricState,
  type ValuePolicy,
  type ValueTransition,
} from '@/api/valueCheck'
import { DeviceRuleOffer } from '@/components/activity/DeviceRuleOffer'
import { QualityPill, ValueCandidateTable } from '@/components/activity/ValueCandidateTable'
import {
  linkButtonXs,
  type NoticeTone,
  noticeDivider,
  noticeFrame,
  primaryButtonXs,
  secondaryButtonXs,
} from '@/components/activity/valueCheckStyles'
import { Spinner } from '@/components/ui/Spinner'
import { useValueCheckPolling, useValueDecision } from '@/hooks/useActivityValueCheck'
import { cn } from '@/lib/utils'
import { findCandidate, offeredDevicePolicy, type UserDecisionAction, useValueFormatters } from '@/lib/valueCheckFormat'
import { metricKey, reasonKey, sourceKey, transitionFailureKey } from '@/lib/valueCheckLabels'

type Entry =
  | { kind: 'split'; metric: ValueMetricName }
  | { kind: 'splitFailed'; metric: ValueMetricName; transition: ValueTransition }
  | { kind: 'pending'; metric: ValueMetricName }
  | { kind: 'failed'; metric: ValueMetricName; transition: ValueTransition }
  | { kind: 'fallback'; metric: ValueMetricName; state: ValueMetricState }
  | { kind: 'correction'; metric: ValueMetricName; state: ValueMetricState }
  | { kind: 'hint'; metric: ValueMetricName; state: ValueMetricState }

/**
 * One entry per metric, in the order distance, elevation, moving time. A
 * transition (pending, failed, or a split in one step) takes precedence over
 * the metric's open item: while a split is pending the backend refuses every
 * other elevation request, so neither the fallback nor its actions show.
 */
export function noticeEntries(vc: ValueCheck): Entry[] {
  const out: Entry[] = []
  for (const metric of VALUE_METRICS) {
    const state = vc[metric]
    const tr = state.transition
    if (state.split_pending) {
      out.push({ kind: 'split', metric })
      continue
    }
    if (tr?.split && tr.state === 'failed') {
      out.push({ kind: 'splitFailed', metric, transition: tr })
      continue
    }
    if (tr?.state === 'pending') {
      out.push({ kind: 'pending', metric })
      continue
    }
    if (tr?.state === 'failed') {
      out.push({ kind: 'failed', metric, transition: tr })
      continue
    }
    if (state.review_state !== 'open') continue
    if (state.fallback) {
      out.push({ kind: 'fallback', metric, state })
    } else if (state.decision && (state.decision.origin === 'auto' || state.decision.origin === 'device_rule')) {
      out.push({ kind: 'correction', metric, state })
    } else if (!state.decision) {
      // Any verdict: an impossible one is a hint too when automatic
      // correction is off or the device is trusted.
      out.push({ kind: 'hint', metric, state })
    }
  }
  return out
}

type Tone = 'correction' | 'hint' | 'warning' | 'error' | 'neutral'

/** Icon colour per entry tone; the frame carries the tone only when all entries share it. */
const ICON_TONE: Record<Tone, string> = {
  correction: 'text-accent-DEFAULT',
  hint: 'text-amber-500',
  warning: 'text-amber-500',
  error: 'text-red-500',
  neutral: 'text-neutral-500 dark:text-neutral-400',
}

const FRAME_TONE: Record<Tone, NoticeTone> = {
  correction: 'neutral',
  hint: 'warning',
  warning: 'warning',
  error: 'error',
  neutral: 'neutral',
}

interface ValueCheckNoticeProps {
  activity: Activity
  valueCheck: ValueCheck
  recordingGroup?: RecordingGroup | null
}

/**
 * Corrections, hints and source changes of the activity's distance,
 * elevation and moving time, below the summary metrics. Values are the
 * stored totals (lift distance and ascent included).
 */
export function ValueCheckNotice({ activity, valueCheck, recordingGroup }: ValueCheckNoticeProps) {
  const { t } = useTranslation()
  const fmt = useValueFormatters()
  const id = activity.id
  const polling = useValueCheckPolling(id)
  const decision = useValueDecision(id, valueCheck, {
    groupId: recordingGroup?.id,
    memberIds: recordingGroup?.members.map(m => m.activity_id),
    parentId: activity.parent_id,
  })
  const [open, setOpen] = useState<ReadonlySet<ValueMetricName>>(new Set())
  const [offer, setOffer] = useState<{ metric: ValueMetricName; policy: ValuePolicy } | null>(null)
  const [dismissed, setDismissed] = useState<ReadonlySet<ValueMetricName>>(new Set())

  const deviceId = activity.recording_device_id ?? null
  const entries = noticeEntries(valueCheck)

  const toggle = (m: ValueMetricName) =>
    setOpen(prev => {
      const next = new Set(prev)
      if (next.has(m)) next.delete(m)
      else next.add(m)
      return next
    })

  const afterUserDecision = (metric: ValueMetricName, action: UserDecisionAction) => () => {
    const policy = offeredDevicePolicy(metric, action)
    if (deviceId && policy && !dismissed.has(metric)) setOffer({ metric, policy })
  }

  const dismissOffer = () => {
    if (offer) setDismissed(prev => new Set(prev).add(offer.metric))
    setOffer(null)
  }

  if (entries.length === 0 && !offer && !valueCheck.recompute_pending && !polling.stopped) return null

  const title = (m: ValueMetricName) => t(metricKey(m))
  const fileValue = (m: ValueMetricName, s: ValueMetricState) =>
    s.file_value == null ? t(sourceKey(m, 'file', null)) : fmt.value(m, s.file_value)
  const reasonText = (m: ValueMetricName, s: ValueMetricState) =>
    t(reasonKey(s.reason_code, s.reason_params), fmt.reasonParams(m, s.reason_params))
  const liftNote = (m: ValueMetricName) => {
    const lift = fmt.liftAmount(activity, m)
    return lift ? t('valueCheck.notice.liftIncluded', { lift }) : null
  }

  const entryTone = (e: Entry): Tone => {
    switch (e.kind) {
      case 'split':
      case 'pending':
        return 'neutral'
      case 'splitFailed':
      case 'failed':
        return 'error'
      case 'fallback':
        return 'warning'
      case 'correction':
        return 'correction'
      case 'hint':
        return 'hint'
    }
  }

  const renderEntry = (e: Entry): ReactNode => {
    const m = e.metric
    const busy = decision.pendingMetric === m
    const tone = entryTone(e)
    let icon: ReactNode = <Info className="h-4 w-4" aria-hidden="true" />
    let heading: ReactNode
    const lines: ReactNode[] = []
    const actions: ReactNode[] = []
    let details: ValueMetricState | null = null

    const primary = (key: string, label: string, onClick: () => void) => (
      <button key={key} type="button" className={primaryButtonXs} disabled={busy} onClick={onClick}>
        {label}
      </button>
    )
    const secondary = (key: string, label: string, onClick: () => void) => (
      <button key={key} type="button" className={secondaryButtonXs} disabled={busy} onClick={onClick}>
        {label}
      </button>
    )
    const reapplyDem = () =>
      secondary('reapplyDem', t('valueCheck.notice.actions.reapplyDem'), () =>
        decision.put('elevation', { source: 'dem' }),
      )

    switch (e.kind) {
      case 'split':
        icon = <Spinner className="h-4 w-4 text-accent-DEFAULT" />
        heading = t('valueCheck.notice.title.split')
        break
      case 'pending':
        icon = <Spinner className="h-4 w-4 text-accent-DEFAULT" />
        heading = t('valueCheck.notice.title.pending', { metric: title(m) })
        break
      case 'splitFailed': {
        icon = <AlertTriangle className="h-4 w-4" aria-hidden="true" />
        const split = e.transition.split
        lines.push(t(transitionFailureKey(e.transition.failed_code)))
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
        }
        break
      }
      case 'failed': {
        icon = <AlertTriangle className="h-4 w-4" aria-hidden="true" />
        heading = t('valueCheck.notice.title.failed', { metric: title(m) })
        lines.push(t(transitionFailureKey(e.transition.failed_code)))
        const tr = e.transition
        if (tr.clear) {
          actions.push(primary('retry', t('valueCheck.notice.actions.retry'), () => decision.clear(m)))
        } else if (tr.target_source) {
          const source = tr.target_source
          actions.push(primary('retry', t('valueCheck.notice.actions.retry'), () => decision.put(m, { source })))
        }
        break
      }
      case 'fallback': {
        icon = <AlertTriangle className="h-4 w-4" aria-hidden="true" />
        const s = e.state
        heading = t('valueCheck.notice.title.fallback', { metric: title(m) })
        lines.push(reasonText(m, s))
        actions.push(primary('confirm', t('valueCheck.notice.actions.confirm'), () => decision.acknowledge(m)))
        if (s.reason_code === 'dem_unavailable' && s.dem_availability?.available) actions.push(reapplyDem())
        details = s
        break
      }
      case 'correction': {
        icon = <Sparkles className="h-4 w-4" aria-hidden="true" />
        const s = e.state
        const key = s.decision?.origin === 'device_rule' ? 'deviceRule' : 'auto'
        heading = t(`valueCheck.notice.title.${key}`, {
          metric: title(m),
          from: fileValue(m, s),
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
        actions.push(primary('confirm', t('valueCheck.notice.actions.confirm'), () => decision.acknowledge(m)))
        actions.push(
          secondary('undo', t('valueCheck.notice.actions.undo'), () =>
            decision.put(m, { source: 'file' }, { onSuccess: afterUserDecision(m, { kind: 'undo' }) }),
          ),
        )
        details = s
        break
      }
      case 'hint': {
        const s = e.state
        const sug = s.suggested
        const candidate = sug ? findCandidate(s, sug.source, sug.source_activity_id) : undefined
        if (sug && candidate) {
          heading = (
            <span className="inline-flex flex-wrap items-center gap-1.5">
              {t('valueCheck.notice.title.hint', {
                metric: title(m),
                from: fileValue(m, s),
                to: fmt.value(m, candidate.value),
              })}
              <QualityPill tier={candidate.quality.tier} />
            </span>
          )
          if (s.file_loss_value != null && candidate.loss_value != null) {
            lines.push(
              t('valueCheck.notice.lossLine', {
                from: fmt.value(m, s.file_loss_value),
                to: fmt.value(m, candidate.loss_value),
              }),
            )
          }
        } else {
          heading = t('valueCheck.notice.title.hintNoSuggestion', { metric: title(m), from: fileValue(m, s) })
        }
        lines.push(reasonText(m, s))
        if (sug && candidate) {
          const body = sug.source_activity_id
            ? { source: sug.source, source_activity_id: sug.source_activity_id }
            : { source: sug.source }
          actions.push(
            primary('apply', t('valueCheck.notice.actions.apply'), () =>
              decision.put(m, body, { onSuccess: afterUserDecision(m, { kind: 'choose', source: sug.source }) }),
            ),
          )
        }
        // One PUT closes the hint: a user decision needs no acknowledgement.
        actions.push(
          secondary('ignore', t('valueCheck.notice.actions.ignore'), () =>
            decision.put(
              m,
              { source: 'file' },
              { onSuccess: afterUserDecision(m, { kind: 'ignore', verdict: s.verdict }) },
            ),
          ),
        )
        details = s
        break
      }
    }

    if (details) {
      const lift = liftNote(m)
      if (lift) lines.push(lift)
    }
    const detailsId = `value-check-details-${m}`
    const expanded = open.has(m)
    if (details) {
      actions.push(
        <button
          key="details"
          type="button"
          className={cn(linkButtonXs, 'inline-flex items-center gap-1')}
          aria-expanded={expanded}
          aria-controls={detailsId}
          onClick={() => toggle(m)}
        >
          {t(expanded ? 'valueCheck.notice.actions.hideDetails' : 'valueCheck.notice.actions.details')}
          <ChevronDown
            className={cn('h-3.5 w-3.5 transition-transform', expanded && 'rotate-180')}
            aria-hidden="true"
          />
        </button>,
      )
    }

    return (
      <li key={m} className="px-3 py-2" data-kind={e.kind}>
        <div className="flex items-start gap-2.5">
          <span className={cn('mt-0.5 shrink-0', ICON_TONE[tone])}>{icon}</span>
          <div className="min-w-0 flex-1">
            <div
              className={cn(
                'font-medium',
                tone === 'error' ? 'text-red-700 dark:text-red-300' : 'text-neutral-900 dark:text-neutral-100',
              )}
            >
              {heading}
            </div>
            {lines.map((line, i) => (
              <p key={i} className="mt-0.5 text-neutral-600 dark:text-neutral-400">
                {line}
              </p>
            ))}
            {actions.length > 0 && <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-2">{actions}</div>}
            {details && expanded && (
              <div
                id={detailsId}
                className="mt-2 rounded-lg border border-neutral-200 bg-white p-2 dark:border-neutral-800 dark:bg-neutral-900"
              >
                <ValueCandidateTable metric={m} state={details} groupMembers={recordingGroup?.members} />
              </div>
            )}
          </div>
        </div>
      </li>
    )
  }

  // One frame for all entries: it takes a state colour only when every entry
  // shares it; mixed entries keep their colour on the icon.
  const frameTones = new Set(entries.map(e => FRAME_TONE[entryTone(e)]))
  const frame: NoticeTone = frameTones.size === 1 ? [...frameTones][0] : 'neutral'

  return (
    <div className="mt-3 space-y-2 text-sm" aria-live="polite">
      {entries.length > 0 && (
        <ul className={cn(noticeFrame[frame], noticeDivider[frame])}>{entries.map(renderEntry)}</ul>
      )}
      {offer && deviceId && (
        <DeviceRuleOffer
          key={`${offer.metric}-${offer.policy}`}
          deviceId={deviceId}
          metric={offer.metric}
          policy={offer.policy}
          activityId={id}
          onDismiss={dismissOffer}
        />
      )}
      {valueCheck.recompute_pending && (
        <p className="flex items-center gap-2 text-xs text-neutral-500 dark:text-neutral-400">
          <Spinner className="h-3.5 w-3.5" />
          {t('valueCheck.recomputePending')}
        </p>
      )}
      {polling.stopped && (
        <p className="flex flex-wrap items-center gap-2 text-xs text-neutral-500 dark:text-neutral-400">
          {t('valueCheck.pollingStopped')}
          <button
            type="button"
            className={cn(linkButtonXs, 'inline-flex items-center gap-1')}
            onClick={polling.refreshStatus}
          >
            <RefreshCw className="h-3 w-3" aria-hidden="true" />
            {t('valueCheck.notice.actions.refreshStatus')}
          </button>
        </p>
      )}
    </div>
  )
}
