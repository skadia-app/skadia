import { AlertTriangle } from 'lucide-react'
import { type ReactNode, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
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
import { QualityPill } from '@/components/activity/ValueCandidateTable'
import { linkButtonXs, primaryButtonXs } from '@/components/activity/valueCheckStyles'
import { Spinner } from '@/components/ui/Spinner'
import { useValueDecision } from '@/hooks/useActivityValueCheck'
import { cn } from '@/lib/utils'
import { groupMemberName, offeredDevicePolicy, useValueFormatters } from '@/lib/valueCheckFormat'
import {
  demReasonKey,
  fileOriginKey,
  metricKey,
  reasonKey,
  sourceKey,
  transitionFailureKey,
} from '@/lib/valueCheckLabels'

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

const sectionBox = 'rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden'

/**
 * Source of distance, elevation and moving time per activity: the imported
 * value, the values computed from the recording, the matching recording of
 * the group, and the elevation model. Selecting an option only marks it;
 * the apply button below the group stores the user decision, so stepping
 * through the radios with the arrow keys saves nothing and starts no job.
 * The elevation model and the recorded altitude change the stored altitude
 * in a background job. Values are the stored totals (lift distance and
 * ascent included).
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
  const decision = useValueDecision(id, valueCheck, {
    groupId: recordingGroup?.id,
    memberIds: recordingGroup?.members.map(m => m.activity_id),
    parentId: activity.parent_id,
  })
  // Option clicked last, for the spinner while its request is in flight.
  const [requested, setRequested] = useState<{ metric: ValueMetricName; key: string } | null>(null)
  // Option marked per metric and not applied yet.
  const [marked, setMarked] = useState<Partial<Record<ValueMetricName, string>>>({})
  const groupRefs = useRef<Partial<Record<ValueMetricName, HTMLFieldSetElement | null>>>({})
  const inFlightMetric = decision.pendingMetric
  const lastInFlight = useRef<ValueMetricName | null>(null)
  // When a request settles, the marked option is done (applied, or reported
  // by a toast) and the apply button goes away: keep the keyboard focus in
  // the metric's group instead of letting it fall back to the page.
  useEffect(() => {
    const settled = lastInFlight.current
    lastInFlight.current = inFlightMetric
    if (!settled || settled === inFlightMetric) return
    setMarked(prev => {
      const next = { ...prev }
      delete next[settled]
      return next
    })
    const group = groupRefs.current[settled]
    const active = document.activeElement
    if (group && (!active || active === document.body || group.contains(active))) {
      group.querySelector<HTMLInputElement>('input[type="radio"]:checked')?.focus()
    }
  }, [inFlightMetric])
  const [offer, setOffer] = useState<{ metric: ValueMetricName; policy: ValuePolicy } | null>(null)
  const [dismissed, setDismissed] = useState<ReadonlySet<ValueMetricName>>(new Set())
  const deviceId = activity.recording_device_id ?? null

  const text = {
    groupName: (aid: string | undefined) =>
      groupMemberName(recordingGroup?.members, aid) ?? t('valueCheck.selector.groupMember'),
    method: (m: string) => t(`valueCheck.movingMethod.${m}`),
    fileOrigin: (o: string) => t(fileOriginKey(o)),
    demReason: (da: DEMAvailability) =>
      t(demReasonKey(da.reason), { pct: da.coverage_pct != null ? Math.round(da.coverage_pct) : undefined }),
    demAfterApply: t('valueCheck.selector.demValueAfterApply'),
    switchBack: t('valueCheck.selector.recordingRequiresSwitchBack'),
  }

  const groups = VALUE_METRICS.map(metric => ({
    metric,
    state: valueCheck[metric],
    options: sourceOptions(metric, valueCheck[metric], text),
  })).filter(g => g.options.length > 1)

  if (groups.length === 0) return null

  const choose = (metric: ValueMetricName, o: SourceOption) => {
    setRequested({ metric, key: o.key })
    const body =
      o.source === 'group' && o.sourceActivityId
        ? { source: o.source, source_activity_id: o.sourceActivityId }
        : { source: o.source }
    decision.put(metric, body, {
      onSuccess: () => {
        const policy = offeredDevicePolicy(metric, { kind: 'choose', source: o.source })
        if (deviceId && policy && !dismissed.has(metric)) setOffer({ metric, policy })
        else setOffer(prev => (prev?.metric === metric ? null : prev))
      },
    })
  }

  const dismissOffer = () => {
    if (offer) setDismissed(prev => new Set(prev).add(offer.metric))
    setOffer(null)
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

  return (
    <div className={sectionBox}>
      <div className="px-4 py-3 bg-neutral-50 dark:bg-neutral-900/60 border-b border-neutral-200 dark:border-neutral-800">
        <h3 className="text-sm font-semibold text-neutral-700 dark:text-neutral-300">
          {t('activityDetail.dataCorrections.title')}
        </h3>
        <p className="text-xs text-neutral-500 dark:text-neutral-400">{t('valueCheck.selector.title')}</p>
      </div>
      <div className="divide-y divide-neutral-100 dark:divide-neutral-800">
        {groups.map(({ metric, state, options }) => {
          const tr = state.transition
          const pendingTransition = tr?.state === 'pending'
          const inFlight = decision.pendingMetric === metric
          const locked = state.split_pending || pendingTransition || inFlight
          const markedOption = options.find(o => o.key === marked[metric] && !isSelected(state, o)) ?? null
          // Spinner on the option the change goes to.
          const spinnerKey = inFlight
            ? requested?.metric === metric
              ? requested.key
              : null
            : pendingTransition
              ? (options.find(o => o.source === (tr.clear ? 'file' : tr.target_source))?.key ?? null)
              : null
          const failed = tr?.state === 'failed' && !tr.split ? tr : null
          const retrySource = failed && !failed.clear && failed.target_source !== 'group' ? failed.target_source : null
          const lift = fmt.liftAmount(activity, metric)
          const legendId = `value-source-${metric}-legend`
          const notes: ReactNode[] = []
          if (state.split_pending) {
            notes.push(
              <p key="split" className="flex items-center gap-1.5 text-neutral-600 dark:text-neutral-400">
                <Spinner className="h-3.5 w-3.5 text-accent-DEFAULT" />
                {t('valueCheck.selector.splitPending')}
              </p>,
            )
          } else if (state.fallback) {
            notes.push(
              <p key="fallback" className="flex items-start gap-1.5 text-amber-700 dark:text-amber-400">
                <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden="true" />
                {t(reasonKey(state.reason_code, state.reason_params), fmt.reasonParams(metric, state.reason_params))}
              </p>,
            )
          }
          if (failed) {
            notes.push(
              <div key="failed" className="flex flex-wrap items-center gap-x-2 gap-y-1 text-red-700 dark:text-red-400">
                <AlertTriangle className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
                <span>{t(transitionFailureKey(failed.failed_code))}</span>
                {retrySource && (
                  <button
                    type="button"
                    className={cn(linkButtonXs, 'aria-disabled:cursor-not-allowed aria-disabled:opacity-50')}
                    aria-disabled={locked || undefined}
                    onClick={() => {
                      if (locked) return
                      const o = options.find(x => x.source === retrySource)
                      setRequested({ metric, key: o?.key ?? retrySource })
                      decision.put(metric, { source: retrySource })
                    }}
                  >
                    {t('valueCheck.notice.actions.retry')}
                  </button>
                )}
              </div>,
            )
          }
          if (lift) notes.push(<p key="lift">{t('valueCheck.notice.liftIncluded', { lift })}</p>)

          return (
            <div
              key={metric}
              className="px-4 py-3 sm:grid sm:grid-cols-[8rem_minmax(0,1fr)] sm:gap-4"
              data-metric={metric}
            >
              <div id={legendId} className="pb-2 text-sm font-medium text-neutral-800 dark:text-neutral-200 sm:pt-1.5">
                {t(metricKey(metric))}
              </div>
              <div className="min-w-0 space-y-1">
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
                {offer?.metric === metric && deviceId && (
                  <DeviceRuleOffer
                    key={`${offer.metric}-${offer.policy}`}
                    deviceId={deviceId}
                    metric={offer.metric}
                    policy={offer.policy}
                    activityId={id}
                    onDismiss={dismissOffer}
                  />
                )}
              </div>
            </div>
          )
        })}
      </div>
    </div>
  )
}
