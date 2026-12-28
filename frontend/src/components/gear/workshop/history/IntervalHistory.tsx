import { CalendarPlus, CalendarSearch, ChevronRight, type LucideIcon } from 'lucide-react'
import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopEvidence, WorkshopInterval, WorkshopTarget, WorkshopTotals } from '@/api/workshop'
import { formatUsageMetric, readingMetrics, usageMetricLabels } from '@/lib/gearUsageMetrics'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { ActivityUsage } from '../ActivityUsage'
import { compareChangeInstants } from '../changeTimeValue'
import { formatChangeInstant } from '../dates'
import { CertaintyNotes } from '../CertaintyNotes'
import { formatWorkshopTotal } from '../format'
import { linkClass, mutedClass, secondaryClass } from '../controls'
import { mountedSpan, startUnknown } from '../mountedSpan'
import { lookup } from '../rows'
import { sectionTakeover, timelinePosition, positionChange, type TimelineSection } from '../timelineLanes'
import { intervalEvidence, sameInterval } from './historyModel'
import { ActivityLink, historyTargetName, TargetLink, type FactProps } from './HistoryFacts'
import { IntervalSidePrecision, hasShifterSide } from './SidePrecision'
import type { WorkshopHistoryProps } from './types'

function HistoryUsage({ totals }: { totals: WorkshopTotals }) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  return (
    <dl className="flex flex-wrap gap-x-4 gap-y-2 text-sm">
      {readingMetrics.map(metric => {
        const counter = totals[metric]
        return (
          <div key={metric} className="space-y-0.5">
            <dt className={mutedClass}>{t(usageMetricLabels[metric])}</dt>
            <dd className="font-medium">{formatWorkshopTotal(metric, totals, units)}</dd>
            {counter && (
              <dd>
                <CertaintyNotes
                  reading={counter}
                  minimum={formatUsageMetric(metric, counter.minimum, units)}
                  className={mutedClass}
                />
              </dd>
            )}
            {counter?.opening && <dd className={mutedClass}>{t('workshop.history.usage.opening')}</dd>}
          </div>
        )
      })}
    </dl>
  )
}

export function IntervalList({
  intervals,
  selected,
  onSelect,
  snapshot,
  takenOverAt,
  ...props
}: FactProps & {
  intervals: readonly TimelineSection[]
  selected?: WorkshopInterval
  snapshot?: string
  takenOverAt?: string
  historicalTarget?: WorkshopTarget
  onSelect: (interval: WorkshopInterval) => void
}) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const name = (target: WorkshopTarget) => historyTargetName(target, props.rows, props.targetLabel, t)
  const place = (interval: WorkshopInterval) => timelinePosition(interval, t, props.positionLabel)
  // Stable order: equipment, then position, then start, so the list matches the parts of each equipment.
  const ordered = [...intervals].sort(
    (a, b) =>
      name({ kind: 'gear', id: a.gearId }).localeCompare(name({ kind: 'gear', id: b.gearId }), i18n.language) ||
      a.gearId.localeCompare(b.gearId) ||
      place(a).localeCompare(place(b), i18n.language) ||
      compareChangeInstants(a.start, b.start) ||
      name({ kind: 'part', id: a.partId }).localeCompare(name({ kind: 'part', id: b.partId }), i18n.language),
  )
  return (
    <ul className="@container divide-y divide-neutral-200 border-y border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800">
      {ordered.map(interval => {
        const mounting = interval.mounting ?? interval
        const chosen = sameInterval(mounting, selected)
        // On an equipment's own page every row would name that equipment.
        const showGear = props.historicalTarget?.kind !== 'gear'
        // Many parts are called after their position, e.g. a front wheel.
        const position = place(interval)
        const showPosition = !!position && !name({ kind: 'part', id: interval.partId }).includes(position)
        return (
          <li
            key={`${interval.partId}:${interval.gearId}:${interval.position}:${interval.start}`}
            className={`relative flex min-w-0 items-center gap-3 px-2 py-2 text-sm ${chosen ? 'bg-accent-DEFAULT/10' : 'hover:bg-neutral-50 dark:hover:bg-neutral-900/40'}`}
          >
            <div className="grid min-w-0 grow grid-cols-[minmax(0,1fr)_auto] gap-x-4 gap-y-0.5 @xl:grid-cols-[minmax(0,1.2fr)_minmax(0,1fr)_6rem] @xl:items-center">
              <div className="col-span-2 min-w-0 @xl:col-span-1">
                <p className="font-medium [&_button]:relative [&_button]:z-10">
                  <TargetLink target={{ kind: 'part', id: interval.partId }} {...props} />
                </p>
                {(showGear || showPosition) && (
                  <p className="flex flex-wrap gap-x-1.5 text-xs text-neutral-600 dark:text-neutral-400">
                    {showGear && <span>{name({ kind: 'gear', id: interval.gearId })}</span>}
                    {showGear && showPosition && <span aria-hidden="true">·</span>}
                    {showPosition && <span>{position}</span>}
                  </p>
                )}
              </div>
              <div className="text-neutral-700 dark:text-neutral-300">
                {/* The real mounting bounds; the edges of the selected range are no events of the part. */}
                {mountedSpan(interval, {
                  t,
                  zone: props.zone,
                  locale: i18n.language,
                  takenOverAt: sectionTakeover(interval, takenOverAt),
                })}
                {interval.atAsOf && snapshot && (
                  <span className="block text-xs text-accent-DEFAULT">{t('workshop.parts.timeline.atSnapshot')}</span>
                )}
              </div>
              <div className="text-end tabular-nums">
                {interval.totals.distance_m && formatWorkshopTotal('distance_m', interval.totals, units)}
              </div>
            </div>
            <button
              type="button"
              className="shrink-0 cursor-pointer rounded text-neutral-400 after:absolute after:inset-0 after:content-[''] focus-visible:outline-2 focus-visible:outline-accent-DEFAULT"
              onClick={() => onSelect(mounting)}
              aria-pressed={chosen}
              aria-label={t('workshop.history.interval.openDetails')}
            >
              <ChevronRight className="size-4 rtl:rotate-180" aria-hidden="true" />
            </button>
          </li>
        )
      })}
    </ul>
  )
}

export function IntervalDetail({
  interval,
  whole,
  endReason,
  detailState,
  detailAfter,
  totals,
  evidence,
  more,
  loadingMore,
  onMore,
  onWhole,
  onClose,
  onRetroactive,
  onSnapshot,
  renderEvidence,
  takenOverAt,
  revision,
  onReview,
  ...props
}: FactProps & {
  interval: WorkshopInterval
  takenOverAt?: string
  whole: boolean
  endReason?: string
  detailState?: ReactNode
  detailAfter?: ReactNode
  totals: WorkshopTotals
  evidence: readonly WorkshopEvidence[]
  more?: boolean
  loadingMore?: boolean
  onMore?: () => void
  onWhole?: (whole: boolean) => void
  onClose: () => void
  onRetroactive?: WorkshopHistoryProps['onRetroactive']
  onSnapshot?: WorkshopHistoryProps['onSnapshot']
  renderEvidence?: WorkshopHistoryProps['renderEvidence']
  revision?: string
  onReview?: WorkshopHistoryProps['onReview']
}) {
  const { t, i18n } = useTranslation()
  const date = (value: string) => formatChangeInstant(value, i18n.language, props.zone)
  // Only then do the usage in the range and the usage of the whole section differ.
  const limited = interval.continuesBefore || interval.continuesAfter
  const visible = intervalEvidence(evidence, interval, whole)
  const changedPosition = positionChange(interval, takenOverAt)
  return (
    <section className="space-y-3 rounded-xl border border-neutral-200 p-3 dark:border-neutral-800">
      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0 space-y-0.5">
          <h4 className="font-semibold">
            <span className="sr-only">{t('workshop.history.interval.details')}: </span>
            <TargetLink target={{ kind: 'part', id: interval.partId }} {...props} />
          </h4>
          <p className={`flex flex-wrap gap-x-1.5 ${mutedClass}`}>
            <TargetLink target={{ kind: 'gear', id: interval.gearId }} {...props} />
            {interval.position && !changedPosition && (
              <span>· {timelinePosition(interval, t, props.positionLabel)}</span>
            )}
            <span>
              ·{' '}
              <time dateTime={interval.start}>
                {startUnknown(interval, takenOverAt)
                  ? t('workshop.parts.timeline.earlier', { date: date(interval.start) })
                  : date(interval.start)}
              </time>
              {' – '}
              {interval.end ? (
                <time dateTime={interval.end}>{date(interval.end)}</time>
              ) : (
                t('workshop.history.interval.open')
              )}
            </span>
          </p>
          <DatedSide interval={interval} at={changedPosition?.at} date={date} positionLabel={props.positionLabel} />
          {endReason && (
            <p className={mutedClass}>{t('workshop.history.interval.removalReason', { reason: endReason })}</p>
          )}
        </div>
        <button type="button" className={secondaryClass} onClick={onClose}>
          {t('common.close')}
        </button>
      </div>
      {(whole || limited) && (
        <p className={mutedClass}>
          {t(whole ? 'workshop.history.interval.wholeUsage' : 'workshop.history.interval.selectedUsage')}
        </p>
      )}
      <HistoryUsage totals={totals} />
      <div className="flex flex-wrap gap-x-3 gap-y-1">
        <IntervalSidePrecision
          interval={interval}
          part={lookup(props.rows, { kind: 'part', id: interval.partId })}
          holderLabel={holder => historyTargetName(holder, props.rows, props.targetLabel, t)}
          zone={props.zone}
          takenOverAt={takenOverAt}
          revision={revision}
          onReview={onReview}
        />
        {onWhole && limited && (
          <button type="button" className={linkClass} onClick={() => onWhole(!whole)}>
            {t(whole ? 'workshop.history.interval.limitToSelection' : 'workshop.history.interval.showWhole')}
          </button>
        )}
        {onSnapshot && (
          <button type="button" className={linkClass} onClick={() => onSnapshot(interval.start)}>
            {t('workshop.parts.timeline.snapshotAtStart')}
          </button>
        )}
        {onRetroactive && (
          <button
            type="button"
            className={linkClass}
            onClick={() =>
              onRetroactive({
                target: { kind: 'part', id: interval.partId },
                at: interval.start,
                interval,
              })
            }
          >
            {t('workshop.history.actions.retroactive')}
          </button>
        )}
      </div>
      {detailState ||
        (renderEvidence ? (
          renderEvidence({ interval, whole })
        ) : (
          <EvidenceList
            evidence={visible}
            more={more}
            loadingMore={loadingMore}
            onMore={onMore}
            onSnapshot={onSnapshot}
            {...props}
          />
        ))}
      {detailAfter}
    </section>
  )
}

function DatedSide({
  interval,
  at,
  date,
  positionLabel,
}: Pick<FactProps, 'positionLabel'> & {
  interval: WorkshopInterval
  at?: string
  date: (instant: string) => string
}) {
  const { t } = useTranslation()
  if (!at || !hasShifterSide(interval.position)) return null
  return (
    <p className={mutedClass}>
      {t('workshop.bike.precisionPositionFrom', {
        defaultValue: '{{position}} since {{at}}',
        position: timelinePosition(interval, t, positionLabel),
        at: date(at),
      })}
    </p>
  )
}

export function EvidenceList({
  evidence,
  more,
  loadingMore,
  onMore,
  onSnapshot,
  onRetroactive,
  ...props
}: FactProps & {
  evidence: readonly WorkshopEvidence[]
  more?: boolean
  loadingMore?: boolean
  onMore?: () => void
  onSnapshot?: WorkshopHistoryProps['onSnapshot']
  onRetroactive?: WorkshopHistoryProps['onRetroactive']
}) {
  const { t, i18n } = useTranslation()
  if (!evidence.length && !more) return <p className={mutedClass}>{t('workshop.history.activity.empty')}</p>
  return (
    <div className="space-y-2">
      {evidence.length > 0 && (
        <ActivityUsage
          rows={evidence.map(item => {
            const countedElsewhere = !!item.firstActivityId && item.firstActivityId !== item.activityId
            return {
              key: `${item.target.id}:${item.gearId}:${item.activityId}`,
              evidence: item,
              title: (
                <ActivityLink
                  id={item.activityId}
                  title={item.activityTitle || t('workshop.history.activity.untitled')}
                  {...props}
                />
              ),
              subtitle: (
                <>
                  <time dateTime={item.startedAt}>
                    {formatChangeInstant(item.startedAt, i18n.language, props.zone)}
                  </time>
                  {item.provisional && <span>{t('workshop.history.activity.provisional')}</span>}
                </>
              ),
              notes: (item.suppressed || countedElsewhere) && (
                <>
                  {item.suppressed && <p>{t('workshop.history.activity.suppressed')}</p>}
                  {item.firstActivityId && countedElsewhere && (
                    <p>
                      {t('workshop.history.activity.countedAt')} · <ActivityLink id={item.firstActivityId} {...props} />
                    </p>
                  )}
                </>
              ),
              actions: (onSnapshot || onRetroactive) && (
                <>
                  {onSnapshot && (
                    <IconAction
                      icon={CalendarSearch}
                      label={t('workshop.history.actions.snapshot')}
                      onClick={() => onSnapshot(item.startedAt)}
                    />
                  )}
                  {onRetroactive && (
                    <IconAction
                      icon={CalendarPlus}
                      label={t('workshop.history.actions.retroactive')}
                      onClick={() =>
                        onRetroactive({
                          target: item.target,
                          at: item.startedAt,
                          anchor: { activityId: item.activityId, boundary: 'start' },
                        })
                      }
                    />
                  )}
                </>
              ),
            }
          })}
        />
      )}
      {more && onMore && (
        <button type="button" className={secondaryClass} disabled={loadingMore} onClick={onMore}>
          {t(loadingMore ? 'workshop.parts.loading' : 'workshop.history.actions.more')}
        </button>
      )}
    </div>
  )
}

/** A repeated action of a list row, named by its tooltip so the row stays on one line. */
function IconAction({ icon: Icon, label, onClick }: { icon: LucideIcon; label: string; onClick: () => void }) {
  return (
    <button
      type="button"
      className="cursor-pointer rounded p-1 text-neutral-500 hover:bg-neutral-100 hover:text-accent-DEFAULT focus-visible:outline-2 focus-visible:outline-accent-DEFAULT dark:text-neutral-400 dark:hover:bg-neutral-800"
      aria-label={label}
      title={label}
      onClick={onClick}
    >
      <Icon className="size-4" aria-hidden="true" />
    </button>
  )
}
