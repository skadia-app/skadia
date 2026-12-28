import { Fragment, useId, useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { ArrowLeft, ArrowRight, ChartGantt, Check, ChevronDown, ChevronRight, List } from 'lucide-react'
import {
  useWorkshopPages,
  type WorkshopInterval,
  type WorkshopMetric,
  type WorkshopFilters,
  type WorkshopQuery,
  type WorkshopView,
} from '@/api/workshop'
import { WORKSHOP_PAGE_LIMIT } from '@/api/workshopGuard'
import { useUnitFormatters, type UnitFormatters } from '@/lib/useUnitFormatters'
import { PartEvidence } from './PartEvidence'
import { legacyPointLabel } from './review/legacyPoints'
import { fieldClass, inputClass, secondaryClass, inlineLinkClass, partSegment, partSegmentItem } from './controls'
import { addDays } from '@/lib/accountDay'
import { partDate, workshopDay } from './dates'
import { usageMetricLabels } from '@/lib/gearUsageMetrics'
import { useCompactScreen } from './compactScreen'
import { DAY, mountedSpan, startUnknown } from './mountedSpan'
import {
  sectionTakeover,
  timelinePosition,
  timelineLanes,
  timelineSections,
  type TimelineLane,
  type TimelineSection,
} from './timelineLanes'
import { compareChangeInstants, resolveLocalInstant } from './changeTimeValue'
import { formatWorkshopReading, sumReadings } from './format'
import { nameOf } from './rows'
import { IntervalSidePrecision } from './history/SidePrecision'
import type { WorkshopHistoryProps } from './history/types'
import { LoadMore, ReadState } from './readState'
import { useAllPages } from './useRecords'
import { dateFormat } from '@/lib/format'

export interface TimelineProps {
  query: WorkshopFilters
  view?: WorkshopView
  onSelect?: (id: string) => void
  onSnapshot?: (at: string) => void
  equipmentNames?: ReadonlyMap<string, string>
  partNames?: ReadonlyMap<string, string>
  positionLabel?: (position: string) => string
  /** Assigns an interval to an assembly group; with two or more groups the chart can be narrowed to one. */
  groupOf?: (interval: WorkshopInterval) => TimelineGroup
  /** Set when the page shows the chosen section itself: the chart then only selects and opens no detail of its own. */
  selection?: { selected?: WorkshopInterval; onSelect: (interval: WorkshopInterval) => void }
  /** Replaces the plain list with the page's own, for the sections the group filter leaves. */
  renderList?: (intervals: readonly TimelineSection[]) => ReactNode
  onReviewPrecision?: WorkshopHistoryProps['onReview']
}

export interface TimelineGroup {
  key: string
  label: string
}

const HOUR = 60 * 60 * 1000

// The chart fits the box it sits in, a side panel as well as a full page: a narrow box puts the names above
// their bars, so neither long names nor the bars lose room.
const columns = 'grid-cols-1 @2xl:grid-cols-[17rem_minmax(0,1fr)]'

/** Date ticks a narrow chart leaves out, so the ones it shows fit: start and end always, the middle from 32rem, the quarters from 48rem. */
const tickVisibility: Record<number, string> = {
  0.25: 'hidden @3xl:inline',
  0.5: 'hidden @lg:inline',
  0.75: 'hidden @3xl:inline',
}

// Vertical guide lines at the quarter points of the date axis.
const gridLines = {
  backgroundImage: 'linear-gradient(to right, color-mix(in srgb, currentColor 14%, transparent) 1px, transparent 1px)',
  backgroundSize: '25% 100%',
}

const hatching = {
  backgroundImage: 'repeating-linear-gradient(135deg, currentColor 0 2px, transparent 2px 6px)',
}

function intervalKey(interval: WorkshopInterval) {
  return JSON.stringify([interval.partId, interval.gearId, interval.start, interval.position])
}

function timelineWindow(rows: WorkshopInterval[], view: WorkshopView) {
  let earliest = Number.POSITIVE_INFINITY
  let latest = Number.NEGATIVE_INFINITY
  const now = Date.parse(view.now)
  for (const interval of rows) {
    earliest = Math.min(earliest, Date.parse(interval.visible.start ?? interval.start))
    latest = Math.max(latest, intervalEnd(interval, now))
  }
  const start = view.range.start ? Date.parse(view.range.start) : earliest
  const end = view.range.end ? Date.parse(view.range.end) : latest
  const duration = Math.max(end - start, HOUR)
  return { start, end: start + duration, duration, now }
}

/** Sum of one metric over the shown sections of a part. */
function sectionTotal(entries: readonly WorkshopInterval[], metric: WorkshopMetric, units: UnitFormatters) {
  return formatWorkshopReading(metric, sumReadings(entries.flatMap(entry => entry.totals[metric] ?? [])), units)
}

const readingMetrics = ['distance_m', 'moving_time_s'] as const satisfies readonly WorkshopMetric[]

/** Fades an edge that is no known start or end of the mounting. */
function OpenEdge({ side }: { side: 'start' | 'end' }) {
  return (
    <span
      data-open={side}
      aria-hidden="true"
      className={`absolute inset-y-0 w-2 max-w-1/4 from-white to-transparent dark:from-neutral-950 ${side === 'start' ? 'start-0 bg-linear-to-r rtl:bg-linear-to-l' : 'end-0 bg-linear-to-l rtl:bg-linear-to-r'}`}
    />
  )
}

function intervalEnd(interval: WorkshopInterval, now: number) {
  const end = interval.visible.end ?? interval.end
  return end ? Date.parse(end) : now
}

export function Timeline({
  query,
  view,
  onSelect,
  onSnapshot,
  equipmentNames,
  partNames,
  positionLabel,
  groupOf,
  selection,
  renderList,
  onReviewPrecision,
}: TimelineProps) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const compact = useCompactScreen()
  // A phone starts with the list; the switch leads to the chart there too.
  const [picked, setMode] = useState<'chart' | 'list'>()
  const mode = picked ?? (compact ? 'list' : 'chart')
  const [ownSelected, setOwnSelected] = useState<string>()
  const selected = selection ? selection.selected && intervalKey(selection.selected) : ownSelected
  const [whole, setWhole] = useState(false)
  const [group, setGroup] = useState('')
  const [collapsed, setCollapsed] = useState<ReadonlySet<string>>(new Set())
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
  const conflicts = useWorkshopPages({ ...timelineQuery, section: 'legacyConflicts' }, !!first?.counts.legacyConflicts)
  const returnedConflicts = conflicts.data?.pages.flatMap(page => page.legacyConflicts) ?? view?.legacyConflicts ?? []
  // Points that wait for a part's place leave its period unclear. The view carries no period for them, so they
  // are listed instead of drawn.
  const mountingConflicts = returnedConflicts.filter(conflict => conflict.action === 'mount')
  const positionName = (row: WorkshopInterval) => timelinePosition(row, t, positionLabel)
  const equipmentName = (gearId: string) => equipmentNames?.get(gearId) ?? ''
  const location = (row: WorkshopInterval) =>
    [equipmentNames?.get(row.gearId), positionName(row)].filter(Boolean).join(' · ')
  const isSelected = (row: TimelineSection) => intervalKey(selection ? (row.mounting ?? row) : row) === selected
  function select(row: TimelineSection) {
    if (selection) return selection.onSelect(row.mounting ?? row)
    setOwnSelected(intervalKey(row))
    setWhole(false)
  }
  if (!first) return <ReadState pending failed={intervals.isError} onRetry={intervals.refetch} />
  const zone = first.zone
  const locale = units.options.locale
  const { takenOverAt } = first
  const sectionsForRows = rows.flatMap(row => timelineSections(row, first.asOf, takenOverAt))
  const selectedInterval = selection ? undefined : sectionsForRows.find(isSelected)
  const label = (interval: TimelineSection) =>
    mountedSpan(interval, { t, zone, locale, takenOverAt: sectionTakeover(interval, takenOverAt) })
  const evidence = selectedInterval?.mounting ?? selectedInterval
  const window = rows.length ? timelineWindow(rows, first) : undefined
  // A selected pair of calendar days can last 47 or 49 hours. Unbounded windows measure elapsed time.
  const hours =
    !!window &&
    (first.range.start && first.range.end
      ? workshopDay(zone, new Date(window.end)) <= addDays(workshopDay(zone, new Date(window.start)), 2)
      : window.duration <= 2 * DAY)
  const shortTick = dateFormat(
    {
      timeZone: zone,
      ...(hours
        ? { day: 'numeric', month: 'numeric', hour: '2-digit', minute: '2-digit' }
        : { dateStyle: 'short' as const }),
    },
    undefined,
    locale,
  )
  const groups = new Map<string, string>()
  if (groupOf) for (const row of rows) groups.set(groupOf(row).key, groupOf(row).label)
  const filtering = groups.size > 1 && groups.has(group)
  // Equipment, then position, then the start of the section, so a position's parts follow each other.
  const shown = (
    filtering && groupOf ? sectionsForRows.filter(row => groupOf(row.mounting ?? row).key === group) : sectionsForRows
  ).sort(
    (a, b) =>
      equipmentName(a.gearId).localeCompare(equipmentName(b.gearId), locale) ||
      a.gearId.localeCompare(b.gearId) ||
      positionName(a).localeCompare(positionName(b), locale) ||
      compareChangeInstants(a.visible.start ?? a.start, b.visible.start ?? b.start) ||
      partName(a.partId).localeCompare(partName(b.partId), locale),
  )
  // Across the account the chart groups its rows by equipment; a part moved between equipment appears under each.
  const byEquipment = !query.gear && !query.part
  const offset = (value: number) =>
    window ? Math.max(0, Math.min(100, (100 * (value - window.start)) / window.duration)) : 0
  const marker = Date.parse(first.asOf)
  const sections = new Map<string, TimelineLane[]>()
  for (const lane of timelineLanes(shown)) {
    const key = byEquipment ? lane.gearId : ''
    sections.set(key, [...(sections.get(key) ?? []), lane])
  }
  // On the page of one part its places tell the lanes apart, elsewhere the position does.
  const laneName = (lane: TimelineLane) => (query.part ? location(lane.entries[0]) : positionName(lane.entries[0]))
  function toggle(gearId: string) {
    setCollapsed(current => {
      const next = new Set(current)
      if (!next.delete(gearId)) next.add(gearId)
      return next
    })
  }

  return (
    <section className="min-w-0 space-y-3" aria-labelledby={heading}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 id={heading} className="text-base font-semibold">
          {t('workshop.parts.timeline.title')}
        </h3>
        {rows.length > 0 && (
          <div className="flex flex-wrap items-end gap-2">
            {groups.size > 1 && (
              <label className={`${fieldClass} font-normal`}>
                <span className="sr-only">{t('workshop.parts.timeline.group')}</span>
                <select
                  className={inputClass}
                  value={filtering ? group : ''}
                  onChange={event => setGroup(event.target.value)}
                >
                  <option value="">{t('workshop.parts.timeline.allGroups')}</option>
                  {[...groups]
                    .sort(([, a], [, b]) => a.localeCompare(b, locale))
                    .map(([key, label]) => (
                      <option key={key} value={key}>
                        {label}
                      </option>
                    ))}
                </select>
              </label>
            )}
            <div className={partSegment}>
              {(['chart', 'list'] as const).map(value => {
                const Icon = value === 'chart' ? ChartGantt : List
                return (
                  <button
                    key={value}
                    type="button"
                    className={partSegmentItem(mode === value)}
                    aria-pressed={mode === value}
                    onClick={() => setMode(value)}
                  >
                    <Icon className="size-4" aria-hidden="true" />
                    {t(`workshop.parts.timeline.${value}`)}
                  </button>
                )
              })}
            </div>
          </div>
        )}
      </div>
      {!rows.length && (
        <p className="text-sm text-neutral-500 dark:text-neutral-400">{t('workshop.parts.timeline.empty')}</p>
      )}
      {mode === 'chart' && window && (
        <div className="@container overflow-x-auto rounded-xl border border-neutral-200 dark:border-neutral-800">
          <div>
            <div
              className={`grid items-center border-b border-neutral-200 text-xs text-neutral-600 dark:border-neutral-800 dark:text-neutral-400 ${columns}`}
            >
              <span className="hidden p-2 @2xl:inline">{t('workshop.parts.timeline.dateAxis')}</span>
              <div className="flex justify-between gap-2 px-2 py-1.5 tabular-nums">
                {[0, 0.25, 0.5, 0.75, 1]
                  .map(fraction => {
                    // A selected range ends at the start of the following day; its last tick names the last day.
                    const instant = window.start + window.duration * fraction
                    let at = new Date(instant).toISOString()
                    if (fraction === 1 && first.range.end && !hours) {
                      const last = new Date(instant - 1)
                      const boundary = resolveLocalInstant(workshopDay(zone, last), '', zone)
                      at = boundary.ok ? boundary.at : last.toISOString()
                    }
                    const short = shortTick.format(new Date(at))
                    return { fraction, at, label: hours ? short : partDate(at, zone, locale), short }
                  })
                  .map((tick, index, ticks) => {
                    // A short window repeats a day across ticks: name it once and keep the other ticks in place.
                    const repeated = ticks.slice(0, index).some(earlier => earlier.label === tick.label)
                    return (
                      <time
                        key={tick.fraction}
                        dateTime={tick.at}
                        className={
                          [tickVisibility[tick.fraction], repeated && 'invisible'].filter(Boolean).join(' ') ||
                          undefined
                        }
                        aria-hidden={repeated || undefined}
                      >
                        {/* The narrowest charts name the day in its short form, so start and end fit side by side. */}
                        <span className="@sm:hidden">{tick.short}</span>
                        <span className="hidden @sm:inline">{tick.label}</span>
                      </time>
                    )
                  })}
              </div>
            </div>
            {[...sections].map(([gearId, lanes]) => (
              <div key={gearId} role="group" aria-label={byEquipment ? equipmentName(gearId) || undefined : undefined}>
                {byEquipment && (
                  <div className="sticky start-0 border-b border-neutral-200 bg-neutral-50 dark:border-neutral-800 dark:bg-neutral-900/60">
                    <button
                      type="button"
                      className="flex w-full cursor-pointer items-center gap-1.5 px-2 py-1.5 text-start text-sm font-semibold focus-visible:outline-2 focus-visible:outline-accent-DEFAULT"
                      aria-expanded={!collapsed.has(gearId)}
                      onClick={() => toggle(gearId)}
                    >
                      {collapsed.has(gearId) ? (
                        <ChevronRight className="size-4 shrink-0" aria-hidden="true" />
                      ) : (
                        <ChevronDown className="size-4 shrink-0" aria-hidden="true" />
                      )}
                      <span className="wrap-anywhere">
                        {equipmentName(gearId) || t('workshop.changes.targets.gear')}
                      </span>
                      <span className="font-normal text-neutral-500 dark:text-neutral-400">
                        {t('workshop.parts.timeline.partCount', {
                          count: new Set(lanes.flatMap(lane => lane.parts)).size,
                        })}
                      </span>
                    </button>
                  </div>
                )}
                {!collapsed.has(gearId) &&
                  lanes.map(lane => (
                    <div
                      key={lane.key}
                      className={`grid items-stretch border-b border-neutral-200 last:border-b-0 dark:border-neutral-800 ${columns}`}
                    >
                      <div className="min-w-0 space-y-1 px-2 py-1.5 text-sm @2xl:border-e @2xl:border-neutral-200 @2xl:dark:border-neutral-800">
                        {laneName(lane) && <p className="font-medium wrap-anywhere">{laneName(lane)}</p>}
                        <ol className="space-y-1">
                          {lane.parts.map((id, index) => {
                            const entries = lane.entries.filter(entry => entry.partId === id)
                            const numbers = readingMetrics
                              .filter(metric => entries.every(entry => entry.totals[metric]))
                              .map(metric => `${t(usageMetricLabels[metric])} ${sectionTotal(entries, metric, units)}`)
                            return (
                              <li key={id}>
                                <span className="flex gap-1.5">
                                  {lane.parts.length > 1 && (
                                    <span className="text-neutral-500 tabular-nums dark:text-neutral-400">
                                      {index + 1}
                                    </span>
                                  )}
                                  {onSelect ? (
                                    <button
                                      type="button"
                                      className={`min-w-0 text-start wrap-anywhere ${inlineLinkClass}`}
                                      onClick={() => onSelect(id)}
                                    >
                                      {partName(id)}
                                    </button>
                                  ) : (
                                    <span className="min-w-0 wrap-anywhere">{partName(id)}</span>
                                  )}
                                </span>
                                {numbers.length > 0 && (
                                  <span className="block text-xs text-neutral-600 tabular-nums dark:text-neutral-400">
                                    {numbers.map((number, index) => (
                                      <Fragment key={number}>
                                        {index > 0 && ' · '}
                                        <span className="whitespace-nowrap">{number}</span>
                                      </Fragment>
                                    ))}
                                  </span>
                                )}
                              </li>
                            )
                          })}
                        </ol>
                      </div>
                      <div className="relative min-h-9 min-w-0" style={gridLines}>
                        {marker >= window.start && marker <= window.end && (
                          <span
                            className="absolute inset-y-0 w-0 border-s border-dashed border-neutral-700 dark:border-neutral-300"
                            style={{ insetInlineStart: `${offset(marker)}%` }}
                            aria-hidden="true"
                          />
                        )}
                        {lane.entries.map(interval => {
                          const id = interval.partId
                          const openStart =
                            interval.continuesBefore || startUnknown(interval, sectionTakeover(interval, takenOverAt))
                          const openEnd = interval.continuesAfter || !interval.end
                          const start = offset(Date.parse(interval.visible.start ?? interval.start))
                          const width = Math.max(0.25, offset(intervalEnd(interval, window.now)) - start)
                          const described = [
                            partName(id),
                            label(interval),
                            location(interval),
                            interval.atAsOf && t('workshop.parts.timeline.atSnapshot'),
                          ]
                            .filter(Boolean)
                            .join(' · ')
                          const chosen = isSelected(interval)
                          const current = !interval.end
                          const border =
                            current && !interval.atAsOf && !chosen ? 'border-accent-DEFAULT' : 'border-current'
                          const tone =
                            interval.atAsOf || chosen
                              ? 'bg-accent-DEFAULT/20 text-accent-DEFAULT'
                              : current
                                ? 'bg-accent-DEFAULT text-white'
                                : 'bg-neutral-300 dark:bg-neutral-600'
                          return (
                            <button
                              key={intervalKey(interval)}
                              type="button"
                              aria-label={described}
                              title={described}
                              aria-pressed={chosen}
                              aria-current={interval.atAsOf ? 'date' : undefined}
                              className={`absolute top-1/2 flex h-5 min-w-3 -translate-y-1/2 cursor-pointer items-center justify-between overflow-hidden ${border} ${openStart ? '' : 'rounded-s-sm'} ${openEnd ? '' : 'rounded-e-sm'} focus-visible:z-10 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-DEFAULT ${interval.atAsOf ? 'border-2' : 'border'} ${openStart ? 'border-s-0' : ''} ${openEnd ? 'border-e-0' : ''} ${chosen ? 'ring-2 ring-current ring-offset-1 ring-offset-white dark:ring-offset-neutral-950' : ''} ${tone} ${interval.atAsOf || chosen || current ? '' : 'text-neutral-700 dark:text-neutral-300'}`}
                              style={{
                                // A bar at its minimum width ends at the edge of the chart instead of running past it.
                                insetInlineStart: start < 90 ? `${start}%` : `min(${start}%, 100% - 0.75rem)`,
                                width: `${width}%`,
                              }}
                              onClick={() => select(interval)}
                            >
                              {openStart && <OpenEdge side="start" />}
                              {openEnd && <OpenEdge side="end" />}
                              {openStart ? <ArrowLeft className="size-3 shrink-0" aria-hidden="true" /> : <span />}
                              {chosen && <Check className="size-3 shrink-0" aria-hidden="true" />}
                              {lane.parts.length > 1 && (
                                <span className="truncate px-0.5 text-xs leading-none" aria-hidden="true">
                                  {lane.parts.indexOf(id) + 1}
                                </span>
                              )}
                              {openEnd ? <ArrowRight className="size-3 shrink-0" aria-hidden="true" /> : <span />}
                            </button>
                          )
                        })}
                      </div>
                    </div>
                  ))}
              </div>
            ))}
          </div>
          <div className="flex flex-wrap items-center gap-x-4 gap-y-1 border-t border-neutral-200 px-3 py-2 text-xs text-neutral-600 dark:border-neutral-800 dark:text-neutral-400">
            <span className="flex items-center gap-1.5">
              <span className="inline-block h-2.5 w-5 rounded-sm bg-accent-DEFAULT" aria-hidden="true" />
              {t('workshop.parts.timeline.legendMounted')}
            </span>
            <span className="flex items-center gap-1.5">
              <span
                className="inline-block h-2.5 w-5 rounded-sm bg-neutral-300 dark:bg-neutral-600"
                aria-hidden="true"
              />
              {t('workshop.parts.timeline.legendRemoved')}
            </span>
            <span className="flex items-center gap-1.5">
              <ArrowRight className="size-3" aria-hidden="true" />
              {t('workshop.parts.timeline.legendOpen')}
            </span>
            <span className="flex items-center gap-1.5">
              <svg className="h-3 w-3" viewBox="0 0 2 12" aria-hidden="true">
                <line x1="1" y1="0" x2="1" y2="12" stroke="currentColor" strokeWidth="1.5" strokeDasharray="3 2" />
              </svg>
              {t('workshop.parts.timeline.legendSnapshot')}
            </span>
            <span className="basis-full">{t('workshop.parts.timeline.barMeaning')}</span>
          </div>
        </div>
      )}
      {mode === 'list' && renderList?.(shown)}
      {mode === 'list' && !renderList && (
        <ul className="divide-y divide-neutral-200 rounded-lg border border-neutral-200 text-sm dark:divide-neutral-800 dark:border-neutral-800">
          {shown.map(interval => (
            <li key={intervalKey(interval)} className="space-y-1 px-3 py-2">
              <button
                type="button"
                className={inlineLinkClass}
                aria-pressed={isSelected(interval)}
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
      {!!mountingConflicts.length && (
        <div className="space-y-1.5 text-sm">
          <p className="text-amber-800 dark:text-amber-300">
            {t('workshop.parts.timeline.unknown', { count: mountingConflicts.length })}
          </p>
          <ul className="divide-y divide-neutral-200 rounded-lg border border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800">
            {mountingConflicts.map(conflict => (
              <li
                key={JSON.stringify([conflict.target.id, conflict.record, conflict.code])}
                className="flex flex-wrap items-center gap-x-2 gap-y-1 px-3 py-2"
              >
                <span
                  className="inline-block h-4 w-8 shrink-0 rounded-sm border border-current text-neutral-500 dark:text-neutral-400"
                  style={hatching}
                  aria-hidden="true"
                />
                <span className="font-medium">{t('workshop.parts.timeline.unclear')}</span>
                {onSelect ? (
                  <button
                    type="button"
                    className={`wrap-anywhere ${inlineLinkClass}`}
                    onClick={() => onSelect(conflict.target.id)}
                  >
                    {partName(conflict.target.id)}
                  </button>
                ) : (
                  <span className="wrap-anywhere">{partName(conflict.target.id)}</span>
                )}
                <span className="text-xs text-neutral-600 dark:text-neutral-400">
                  {legacyPointLabel(conflict.code, t)} · {t('workshop.parts.timeline.unclearNoPeriod')}
                </span>
              </li>
            ))}
          </ul>
        </div>
      )}
      {/* A page that shows the sections itself also loads more of them. */}
      {!selection && <LoadMore query={intervals} />}
      {selectedInterval && evidence && (
        <div className="space-y-3 rounded-lg border border-neutral-200 p-3 dark:border-neutral-800">
          <div className="flex flex-wrap items-baseline justify-between gap-2">
            <div>
              <h4 className="font-semibold">{partName(selectedInterval.partId)}</h4>
              <p className="text-sm text-neutral-600 dark:text-neutral-400">
                {label(evidence)} · {selectedInterval.mounting ? equipmentName(evidence.gearId) : location(evidence)}
              </p>
            </div>
            <div className="flex flex-wrap gap-2">
              <IntervalSidePrecision
                interval={evidence}
                part={view?.part}
                holderLabel={target => (target.kind === 'part' ? names.get(target.id) : equipmentName(target.id))}
                zone={zone}
                takenOverAt={takenOverAt}
                revision={first.revision}
                onReview={onReviewPrecision}
              />
              {onSnapshot && (
                <button type="button" className={secondaryClass} onClick={() => onSnapshot(evidence.start)}>
                  {t('workshop.parts.timeline.snapshotAtStart')}
                </button>
              )}
              {/* A section that lies within the range is shown whole already. */}
              {(evidence.continuesBefore || evidence.continuesAfter) && (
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
              position: evidence.position,
              interval: evidence.start,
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
