import { useTranslation } from 'react-i18next'
import type { WorkshopInterval, WorkshopTarget } from '@/api/workshop'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { compareChangeInstants } from '../changeTimeValue'
import { formatWorkshopTotal } from '../format'
import { mountedSpan } from '../mountedSpan'
import { historyTargetName, TargetLink, type FactProps } from './HistoryFacts'

export function IntervalList({
  intervals,
  snapshot,
  takenOverAt,
  ...props
}: FactProps & {
  intervals: readonly WorkshopInterval[]
  snapshot?: string
  takenOverAt?: string
  historicalTarget?: WorkshopTarget
}) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const name = (target: WorkshopTarget) => historyTargetName(target, props.rows, props.targetLabel, t)
  const place = (interval: WorkshopInterval) =>
    interval.position ? (props.positionLabel?.(interval.position) ?? interval.position) : ''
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
        // On an equipment's own page every row would name that equipment.
        const showGear = props.historicalTarget?.kind !== 'gear'
        // Many parts are called after their position, e.g. a front wheel.
        const position = place(interval)
        const showPosition = !!position && !name({ kind: 'part', id: interval.partId }).includes(position)
        return (
          <li
            key={`${interval.partId}:${interval.gearId}:${interval.position}:${interval.start}`}
            className="flex min-w-0 items-center gap-3 px-2 py-2 text-sm"
          >
            <div className="grid min-w-0 grow grid-cols-[minmax(0,1fr)_auto] gap-x-4 gap-y-0.5 @xl:grid-cols-[minmax(0,1.2fr)_minmax(0,1fr)_6rem] @xl:items-center">
              <div className="col-span-2 min-w-0 @xl:col-span-1">
                <p className="font-medium">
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
                {mountedSpan(interval, { t, zone: props.zone, locale: i18n.language, takenOverAt })}
                {interval.atAsOf && snapshot && (
                  <span className="block text-xs text-accent-DEFAULT">{t('workshop.parts.timeline.atSnapshot')}</span>
                )}
              </div>
              <div className="text-end tabular-nums">
                {interval.totals.distance_m && formatWorkshopTotal('distance_m', interval.totals, units)}
              </div>
            </div>
          </li>
        )
      })}
    </ul>
  )
}
