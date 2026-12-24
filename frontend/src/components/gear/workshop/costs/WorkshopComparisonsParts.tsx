import { ChevronRight } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import { useWorkshop, type LifetimeAverage, type LifetimeRow } from '@/api/workshop'
import { supportedLanguageFrom } from '@/i18n/localizedString'
import { formatList, fmtNumber } from '@/lib/format'
import { useGearSchema } from '@/lib/gearSchema'
import { componentTypeMap, typeAncestry } from '@/lib/gearSchemaHelpers'
import { formatUsageMetric, readingMetrics } from '@/lib/gearUsageMetrics'
import { useUnitFormatters, type UnitFormatters } from '@/lib/useUnitFormatters'
import { positionLabels } from '../positionLabels'
import { fieldClass, inputClass, linkClass, mutedClass } from '../controls'
import { partDate } from '../dates'
import { useCostName } from './costNames'
import { nameOf } from '../rows'
import { useCurrencyOrder } from './currencyOrder'
import { formatCostAmount } from './ledgerCommands'
import { useUsageRatio } from './usageRatio'
import { ComparisonReading, ComparisonState } from './WorkshopComparisonsReading'
import { useComponentTypeLabel } from './WorkshopComparisonsSubjects'
import { useRowNames } from '../equipmentNames'
import type { WorkshopComparisonsProps } from './types'
import { statusLabel } from '../partPresentation'

/** Hours up to two days, whole days beyond, so long mountings stay readable. */
function formatMounted(seconds: number | undefined, units: UnitFormatters) {
  if (seconds === undefined || !Number.isFinite(seconds)) return '—'
  if (seconds <= 48 * 3600) return formatUsageMetric('elapsed_time_s', seconds, units)
  return fmtNumber(
    seconds / 86400,
    {
      style: 'unit',
      unit: 'day',
      unitDisplay: 'short',
      maximumFractionDigits: 0,
    },
    units.options.locale,
  )
}

type Names = (kind: 'gear' | 'part', id: string) => string

/** Parts in use come first, then the finished ones, the latest first; same dates go by name. */
function compareEntries(names: Names, language: string) {
  const ended = (row: LifetimeRow) => (row.end ? Date.parse(row.end) : row.completed ? 0 : Infinity)
  const rank = (row: LifetimeRow) => (row.status === 'active' ? 0 : row.completed ? 2 : 1)
  return (a: LifetimeRow, b: LifetimeRow) =>
    rank(a) - rank(b) ||
    (ended(a) === ended(b) ? 0 : ended(b) - ended(a)) ||
    names('part', a.partId).localeCompare(names('part', b.partId), language, { numeric: true })
}

/**
 * Parts of the same basic type side by side with the average of the finished lives. Front and rear tires are both
 * tires and compare with each other; the filter narrows them down.
 */
export function PartComparison({ rows, zone, query, onTargetSelect }: WorkshopComparisonsProps) {
  const { t, i18n } = useTranslation()
  const typeLabel = useComponentTypeLabel()
  const types = componentTypeMap(useGearSchema())
  /** The type and its parents, the basic type last. */
  const lineage = (id: string) => (types.has(id) ? typeAncestry(types, id).map(type => type.key) : [id])
  const family = (id: string) => lineage(id).at(-1) ?? id
  const subjectName = useRowNames(rows)
  const costName = useCostName()
  const equipment = rows.filter(row => row.target.kind === 'gear')
  const [gear, setGear] = useState(query.gear ?? '')
  const [type, setType] = useState(() =>
    family(rows.find(row => row.target.kind === 'part' && row.target.id === query.part)?.typeKey ?? ''),
  )
  const comparison = useWorkshop({ view: 'compare', gear: gear || undefined, position: query.position })
  const costs = comparison.data?.costs
  const report = costs?.lifetimes
  const entries = report?.rows ?? []
  const byLabel = (a: string, b: string) => typeLabel(a).localeCompare(typeLabel(b), i18n.language)
  const present = [...new Set(entries.map(row => row.typeId))].sort(byLabel)
  const families = [...new Set(present.map(family))].sort(byLabel)
  // A narrower type is a choice of its own once its basic type has other parts, too.
  const options = families.flatMap(root => {
    const within = present.filter(id => family(id) === root)
    return [root, ...(within.length > 1 ? within.filter(id => id !== root) : [])]
  })
  const selected = options.includes(type) ? type : ''
  const shown = selected ? [selected] : families
  const groups = shown.map(id => ({
    id,
    entries: entries.filter(row => lineage(row.typeId).includes(id)),
    average: report?.averages?.find(average => average.typeId === id),
  }))
  // A single part without an average has nothing to compare with, unless it is all there is.
  const single = shown.length > 1 ? groups.filter(group => group.entries.length < 2 && !group.average) : []
  const names: Names = (kind, id) => {
    const row = rows.find(row => row.target.kind === kind && row.target.id === id)
    return row ? nameOf(row) : costs?.names?.[id] || costName(kind, id)
  }
  const order = compareEntries(names, i18n.language)
  const typeGroup = ({ id, entries, average }: (typeof groups)[number]) => (
    <TypeGroup
      key={id}
      label={typeLabel(id)}
      open={shown.length === 1}
      entries={entries.sort(order)}
      average={average}
      names={names}
      rows={rows}
      zone={zone}
      gear={gear}
      onTargetSelect={onTargetSelect}
    />
  )
  // Equipment without parts, such as shoes, has nothing to compare; the section appears once there is something.
  if (query.gear && equipment.length < 2 && !entries.length && !comparison.isError) return null
  return (
    <section className="space-y-3">
      <h3 className="text-lg font-semibold">{t('workshop.costs.comparison.parts')}</h3>
      {(equipment.length > 1 || options.length > 1) && (
        <div className="grid gap-3 sm:grid-cols-2 lg:max-w-2xl">
          {equipment.length > 1 && (
            <label className={fieldClass}>
              {t('workshop.changes.targets.gear')}
              <select className={inputClass} value={gear} onChange={event => setGear(event.target.value)}>
                <option value="">{t('workshop.costs.comparison.allGear')}</option>
                {equipment.map(row => (
                  <option key={row.target.id} value={row.target.id}>
                    {subjectName(row)}
                  </option>
                ))}
              </select>
            </label>
          )}
          {options.length > 1 && (
            <label className={fieldClass}>
              {t('workshop.costs.comparison.type')}
              <select className={inputClass} value={selected} onChange={event => setType(event.target.value)}>
                <option value="">{t('workshop.costs.comparison.allTypes')}</option>
                {options.map(id => (
                  <option key={id} value={id}>
                    {family(id) === id ? typeLabel(id) : `${typeLabel(family(id))} · ${typeLabel(id)}`}
                  </option>
                ))}
              </select>
            </label>
          )}
        </div>
      )}
      <ComparisonState query={comparison} />
      {report && !shown.length && <p className={mutedClass}>{t('workshop.costs.comparison.noLifetimes')}</p>}
      {groups.some(group => !group.average) && <p className={mutedClass}>{t('workshop.costs.comparison.noAverage')}</p>}
      {!!shown.length && (
        <div className="divide-y divide-neutral-200 border-y border-neutral-200 dark:divide-neutral-800 dark:border-neutral-800">
          {groups.filter(group => !single.includes(group)).map(typeGroup)}
          {!!single.length && (
            <details className="group/single" open={single.length === groups.length}>
              <summary className={summaryClass}>
                <ChevronRight
                  className={`${chevronClass} group-open/single:rotate-90 rtl:group-open/single:rotate-90`}
                  aria-hidden="true"
                />
                {t('workshop.costs.comparison.singles', { count: single.length })}
              </summary>
              <div className="divide-y divide-neutral-200 border-t border-neutral-200 ps-3 sm:ps-6 dark:divide-neutral-800 dark:border-neutral-800">
                {single.map(typeGroup)}
              </div>
            </details>
          )}
        </div>
      )}
    </section>
  )
}

type PartsProps = Pick<WorkshopComparisonsProps, 'rows' | 'zone' | 'onTargetSelect'> & {
  names: Names
  /** The equipment all parts are compared for, if any; it then need not be repeated. */
  gear: string
}

const summaryClass =
  'flex cursor-pointer list-none flex-wrap items-center gap-x-2 rounded py-2.5 hover:bg-neutral-50 focus-visible:outline-2 focus-visible:outline-accent-DEFAULT [&::-webkit-details-marker]:hidden dark:hover:bg-neutral-900'
const chevronClass = 'size-4 shrink-0 text-neutral-500 rtl:rotate-180'
const columns = 'sm:grid sm:grid-cols-[minmax(0,2fr)_minmax(0,1.5fr)_repeat(4,minmax(0,1fr))] sm:gap-x-4'

function TypeGroup({
  label,
  open,
  entries,
  average,
  ...props
}: PartsProps & { label: string; open: boolean; entries: LifetimeRow[]; average?: LifetimeAverage }) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  return (
    <details className="group" open={open}>
      <summary className={summaryClass}>
        <ChevronRight className={`${chevronClass} group-open:rotate-90 rtl:group-open:rotate-90`} aria-hidden="true" />
        <span className="font-medium">{label}</span>
        <span className={mutedClass}>{t('workshop.costs.comparison.generations', { count: entries.length })}</span>
        {average && (
          <span className={`${mutedClass} ms-auto`}>
            {t('workshop.costs.comparison.averageMounted', { duration: formatMounted(average.mountedSeconds, units) })}
          </span>
        )}
      </summary>
      <div className="pb-3 sm:ps-6">
        {average && <AverageFacts average={average} names={props.names} />}
        {/* Every value carries its own label for screen readers and phones. */}
        <div className={`hidden pt-2 text-xs text-neutral-600 dark:text-neutral-400 ${columns}`} aria-hidden="true">
          <span>{t('workshop.changes.targets.part')}</span>
          <span>{t('workshop.costs.comparison.position')}</span>
          <span>{t('workshop.care.metrics.distance_m')}</span>
          <span>{t('workshop.costs.comparison.mountedTime')}</span>
          <span>{t('workshop.costs.title')}</span>
          <span>{t('workshop.costs.comparison.status')}</span>
        </div>
        <ul className="divide-y divide-neutral-200 dark:divide-neutral-800">
          {entries.map(entry => (
            <Part key={entry.partId} {...props} entry={entry} />
          ))}
        </ul>
      </div>
    </details>
  )
}

/** Mean of the finished lives with the parts behind it; values fewer parts know say so. */
function AverageFacts({ average, names }: { average: LifetimeAverage; names: Names }) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const ratioOf = useUsageRatio()
  const order = useCurrencyOrder()
  const distance = average.usage.distance_m
  const { count } = average
  return (
    <section className="space-y-2 rounded-lg bg-neutral-50 p-3 text-sm dark:bg-neutral-900">
      <h4 className="font-medium">{t('workshop.costs.comparison.average', { count })}</h4>
      <p className={`${mutedClass} [overflow-wrap:anywhere]`}>
        {t('workshop.costs.comparison.averageParts', {
          names: formatList(average.partIds.map(id => names('part', id))),
        })}
      </p>
      <dl className="flex flex-wrap gap-x-6 gap-y-2">
        <Fact label={t('workshop.costs.comparison.mountedTime')}>{formatMounted(average.mountedSeconds, units)}</Fact>
        {readingMetrics.map(metric => {
          const known = average.usageCount[metric] ?? 0
          return (
            <Fact key={metric} label={t(`workshop.care.metrics.${metric}`)}>
              {formatUsageMetric(metric, average.usage[metric], units)}
              {known < count && (
                <span className="block text-xs text-neutral-600 dark:text-neutral-400">
                  {t('workshop.costs.comparison.averageBasis', { known, count })}
                </span>
              )}
            </Fact>
          )
        })}
        {[...(average.costs ?? [])]
          .sort((a, b) => order(a.currency, b.currency))
          .map(cost => {
            // Only averages over the same lifetimes give the type's cost per km.
            const perKm =
              distance && average.usageCount.distance_m === count
                ? (Number(cost.amount) / (distance / 1000)).toFixed(12)
                : null
            const ratio = ratioOf('perKm', perKm, cost.currency)
            return (
              <div key={cost.currency} className="contents">
                <Fact label={t('workshop.costs.title')}>
                  {formatCostAmount(cost.amount, cost.currency, i18n.language)}
                </Fact>
                <Fact label={ratio.label}>{ratio.text}</Fact>
              </div>
            )
          })}
      </dl>
    </section>
  )
}

function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div>
      <dt className={mutedClass}>{label}</dt>
      <dd className="tabular-nums">{children}</dd>
    </div>
  )
}

/** A value under its column heading; on a phone it carries the heading itself. */
function Cell({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="flex min-w-0 justify-between gap-3 sm:block">
      <dt className={`${mutedClass} sm:sr-only`}>{label}</dt>
      <dd className="min-w-0 break-words text-end tabular-nums sm:text-start">{children}</dd>
    </div>
  )
}

function Part({ entry, rows, zone, names, gear, onTargetSelect }: PartsProps & { entry: LifetimeRow }) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const ratioOf = useUsageRatio()
  const order = useCurrencyOrder()
  const schema = useGearSchema()
  const positionLabel = positionLabels(rows, schema, supportedLanguageFrom(i18n.language))
  const date = (value: string) => partDate(value, zone, i18n.language)
  const name = names('part', entry.partId)
  const spans = entry.positions ?? []
  const last = spans.reduce<(typeof spans)[number] | undefined>(
    (latest, span) => (latest && Date.parse(latest.start) > Date.parse(span.start) ? latest : span),
    undefined,
  )
  const place = (span: (typeof spans)[number]) =>
    span.position ? positionLabel(span.position) : t('workshop.costs.comparison.unspecifiedPosition')
  return (
    <li className="space-y-1.5 py-2.5 text-sm">
      <div className={`space-y-1 sm:space-y-0 ${columns}`}>
        <div className="min-w-0 [overflow-wrap:anywhere]">
          {onTargetSelect ? (
            <button
              className={`${linkClass} text-start`}
              type="button"
              onClick={() => onTargetSelect({ kind: 'part', id: entry.partId })}
            >
              {name}
            </button>
          ) : (
            <p className="font-medium">{name}</p>
          )}
          {entry.removalReason && (
            <p className={mutedClass}>
              {t('workshop.costs.comparison.removalReason', { reason: entry.removalReason })}
            </p>
          )}
        </div>
        <dl className="space-y-1 sm:contents">
          <Cell label={t('workshop.costs.comparison.position')}>
            {last ? place(last) : '—'}
            {last && last.gearId !== gear && (
              <span className={`${mutedClass} block`}>{names('gear', last.gearId)}</span>
            )}
          </Cell>
          <Cell label={t('workshop.care.metrics.distance_m')}>
            <ComparisonReading metric="distance_m" reading={entry.usage.distance_m} />
          </Cell>
          <Cell label={t('workshop.costs.comparison.mountedTime')}>{formatMounted(entry.mountedSeconds, units)}</Cell>
          <Cell label={t('workshop.costs.title')}>
            {entry.costs.totals?.length
              ? [...entry.costs.totals]
                  .sort((a, b) => order(a.currency, b.currency))
                  .map(total => {
                    const ratio = ratioOf('perKm', total.perKm, total.currency)
                    return (
                      <div key={total.currency}>
                        {formatCostAmount(total.amount, total.currency, i18n.language)}
                        {!total.complete && (
                          <span className={`${mutedClass} block`}>{t('workshop.costs.postings.partialTotal')}</span>
                        )}
                        {total.perKm && (
                          <span className={`${mutedClass} block`}>
                            {ratio.label} {ratio.text}
                          </span>
                        )}
                      </div>
                    )
                  })
              : '—'}
          </Cell>
          <Cell label={t('workshop.costs.comparison.status')}>
            {t(statusLabel(entry.status === 'active' ? 'mounted' : entry.status))}
            {entry.end && (
              <time className={`${mutedClass} block`} dateTime={entry.end}>
                {date(entry.end)}
              </time>
            )}
            {!entry.completed && (
              <span className={`${mutedClass} block`}>{t('workshop.costs.comparison.ongoing')}</span>
            )}
            {!entry.complete && (
              <span className="block text-amber-800 dark:text-amber-300">
                {t('workshop.costs.comparison.incomplete')}
              </span>
            )}
          </Cell>
        </dl>
      </div>
      <details>
        <summary
          className={`${mutedClass} w-fit cursor-pointer rounded focus-visible:outline-2 focus-visible:outline-accent-DEFAULT`}
        >
          {t('workshop.costs.comparison.details')}
          <span className="sr-only"> · {name}</span>
        </summary>
        <dl className="mt-2 flex flex-wrap gap-x-6 gap-y-2">
          {readingMetrics.map(metric => (
            <Fact key={metric} label={t(`workshop.care.metrics.${metric}`)}>
              <ComparisonReading metric={metric} reading={entry.usage[metric]} />
            </Fact>
          ))}
        </dl>
        {!!spans.length && (
          <ul className="mt-2 space-y-1" aria-label={t('workshop.costs.comparison.positions')}>
            {spans.map(span => (
              <li key={`${span.gearId}:${span.position}:${span.start}`} className="flex flex-wrap gap-x-2">
                <span>
                  {names('gear', span.gearId)} · {place(span)}
                </span>
                <span className={mutedClass}>
                  {span.end
                    ? t('workshop.range.dateSpan', { from: date(span.start), through: date(span.end) })
                    : t('workshop.costs.comparison.since', { date: date(span.start) })}
                </span>
              </li>
            ))}
          </ul>
        )}
      </details>
    </li>
  )
}
