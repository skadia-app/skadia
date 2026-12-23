import { useId, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import {
  useWorkshopPages,
  type WorkshopInterval,
  type WorkshopFilters,
  type WorkshopQuery,
  type WorkshopView,
} from '@/api/workshop'
import { WORKSHOP_PAGE_LIMIT } from '@/api/workshopGuard'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { PartEvidence } from './PartEvidence'
import { secondaryClass, inlineLinkClass } from './controls'
import { mountedSpan } from './mountedSpan'
import { compareChangeInstants } from './changeTimeValue'
import { nameOf } from './rows'
import { LoadMore, ReadState } from './readState'
import { useAllPages } from './useRecords'

export interface TimelineProps {
  query: WorkshopFilters
  view?: WorkshopView
  onSnapshot?: (at: string) => void
  equipmentNames?: ReadonlyMap<string, string>
  partNames?: ReadonlyMap<string, string>
  positionLabel?: (position: string) => string
  /** Set when the page shows the chosen section itself: the list then only selects and opens no detail of its own. */
  selection?: { selected?: WorkshopInterval; onSelect: (interval: WorkshopInterval) => void }
  /** Replaces the plain list with the page's own. */
  renderList?: (intervals: readonly WorkshopInterval[]) => ReactNode
}

function intervalKey(interval: WorkshopInterval) {
  return JSON.stringify([interval.partId, interval.gearId, interval.start, interval.position])
}

export function Timeline({
  query,
  view,
  onSnapshot,
  equipmentNames,
  partNames,
  positionLabel,
  selection,
  renderList,
}: TimelineProps) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const [ownSelected, setOwnSelected] = useState<string>()
  const selected = selection ? selection.selected && intervalKey(selection.selected) : ownSelected
  const [whole, setWhole] = useState(false)
  const heading = useId()
  const timelineQuery = {
    ...query,
    view: query.part ? 'part' : 'history',
    mount: 'period',
    interval: undefined,
    search: undefined,
    status: undefined,
    limit: WORKSHOP_PAGE_LIMIT,
  } satisfies WorkshopQuery
  const intervals = useWorkshopPages({ ...timelineQuery, section: 'intervals' })
  const catalog = useWorkshopPages({ ...timelineQuery, section: 'items' }, !query.part && !partNames)
  const first = intervals.data?.pages[0]
  const rows = intervals.data?.pages.flatMap(page => page.intervals) ?? []
  const names = new Map(partNames)
  useAllPages(catalog, !query.part && !partNames)
  for (const item of [
    first?.part,
    view?.part,
    ...(view?.items ?? []),
    ...(catalog.data?.pages.flatMap(page => page.items) ?? []),
  ]) {
    if (item?.target.kind !== 'part') continue
    if (!names.has(item.target.id)) names.set(item.target.id, nameOf(item))
  }
  const partName = (id: string) => names.get(id) ?? t('workshop.parts.unnamedPart')
  const selectedInterval = selection ? undefined : rows.find(row => intervalKey(row) === selected)
  const positionName = (row: WorkshopInterval) =>
    (row.position && (positionLabel?.(row.position) || row.position)) || ''
  const equipmentName = (gearId: string) => equipmentNames?.get(gearId) ?? ''
  const location = (row: WorkshopInterval) =>
    [equipmentNames?.get(row.gearId), positionName(row)].filter(Boolean).join(' · ')
  function select(row: WorkshopInterval) {
    if (selection) return selection.onSelect(row)
    setOwnSelected(intervalKey(row))
    setWhole(false)
  }
  if (!first) return <ReadState pending failed={intervals.isError} onRetry={intervals.refetch} />
  const zone = first.zone
  const locale = units.options.locale
  const { takenOverAt } = first
  const label = (interval: WorkshopInterval) => mountedSpan(interval, { t, zone, locale, takenOverAt })
  // Equipment, then position, then the start of the section, so a position's parts follow each other.
  const shown = [...rows].sort(
    (a, b) =>
      equipmentName(a.gearId).localeCompare(equipmentName(b.gearId), locale) ||
      a.gearId.localeCompare(b.gearId) ||
      positionName(a).localeCompare(positionName(b), locale) ||
      compareChangeInstants(a.visible.start ?? a.start, b.visible.start ?? b.start) ||
      partName(a.partId).localeCompare(partName(b.partId), locale),
  )

  return (
    <section className="min-w-0 space-y-3" aria-labelledby={heading}>
      <h3 id={heading} className="text-base font-semibold">
        {t('workshop.parts.timeline.title')}
      </h3>
      {!rows.length && (
        <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('workshop.parts.timeline.empty')}</p>
      )}
      {rows.length > 0 && renderList?.(shown)}
      {rows.length > 0 && !renderList && (
        <ul className="divide-y divide-neutral-200 rounded-lg border border-neutral-200 text-sm dark:divide-neutral-800 dark:border-neutral-800">
          {shown.map(interval => (
            <li key={intervalKey(interval)} className="space-y-1 px-3 py-2">
              <button
                type="button"
                className={inlineLinkClass}
                aria-pressed={intervalKey(interval) === selected}
                aria-current={interval.atAsOf ? 'date' : undefined}
                onClick={() => select(interval)}
              >
                {partName(interval.partId)} · {label(interval)}
              </button>
              <p className="text-xs text-neutral-600 dark:text-neutral-400">
                {location(interval)} {interval.atAsOf && t('workshop.parts.timeline.atSnapshot')}
                {interval.continuesBefore && ` · ${t('workshop.parts.timeline.continuesBefore')}`}
                {interval.continuesAfter && ` · ${t('workshop.parts.timeline.continuesAfter')}`}
              </p>
            </li>
          ))}
        </ul>
      )}
      {/* A page that shows the sections itself also loads more of them. */}
      {!selection && <LoadMore query={intervals} />}
      {selectedInterval && (
        <div className="space-y-3 rounded-lg border border-neutral-200 p-3 dark:border-neutral-800">
          <div className="flex flex-wrap items-baseline justify-between gap-2">
            <div>
              <h4 className="font-semibold">{partName(selectedInterval.partId)}</h4>
              <p className="text-sm text-neutral-600 dark:text-neutral-400">
                {label(selectedInterval)} · {location(selectedInterval)}
              </p>
            </div>
            <div className="flex flex-wrap gap-2">
              {onSnapshot && (
                <button type="button" className={secondaryClass} onClick={() => onSnapshot(selectedInterval.start)}>
                  {t('workshop.parts.timeline.snapshotAtStart')}
                </button>
              )}
              {/* A section that lies within the range is shown whole already. */}
              {(selectedInterval.continuesBefore || selectedInterval.continuesAfter) && (
                <button
                  type="button"
                  className={secondaryClass}
                  aria-pressed={whole}
                  onClick={() => setWhole(value => !value)}
                >
                  {t(whole ? 'workshop.parts.timeline.selectedRange' : 'workshop.parts.timeline.wholeSpan')}
                </button>
              )}
            </div>
          </div>
          <PartEvidence
            query={{
              view: 'part',
              part: selectedInterval.partId,
              gear: selectedInterval.gearId,
              position: selectedInterval.position,
              interval: selectedInterval.start,
              from: whole ? undefined : query.from,
              through: whole ? undefined : query.through,
            }}
            equipmentNames={equipmentNames}
          />
        </div>
      )}
    </section>
  )
}
