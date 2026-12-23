import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopMetric, ComparisonMetric, PeriodComparison } from '@/api/workshop'
import { formatUsageMetric, readingMetrics } from '@/lib/gearUsageMetrics'
import { useUnitFormatters, type UnitFormatters } from '@/lib/useUnitFormatters'
import { mutedClass } from '../controls'
import { ComparisonReading } from './WorkshopComparisonsReading'

/** Writes out the first and last day of a period in the chosen language. */
export function useDaySpan(dateStyle: 'medium' | 'long') {
  const { t, i18n } = useTranslation()
  const format = new Intl.DateTimeFormat(i18n.language, { dateStyle, timeZone: 'UTC' })
  const day = (value: string) => format.format(new Date(`${value}T00:00:00Z`))
  return (from: string, through: string) => t('workshop.range.dateSpan', { from: day(from), through: day(through) })
}

function signed(value: number, display: string) {
  if (value > 0) return `+${display}`
  if (value < 0) return `−${display}`
  return display
}

/** Signed difference of the first minus the second period. A lower bound on either side proves none. */
function metricDifference(
  metric: WorkshopMetric,
  first: ComparisonMetric | undefined,
  second: ComparisonMetric | undefined,
  units: UnitFormatters,
) {
  if (!first || !second || first.certainty === 'minimum' || second.certainty === 'minimum') return '—'
  const value = first.value - second.value
  const display = signed(value, formatUsageMetric(metric, Math.abs(value), units))
  const open = [first, second].some(item => item.certainty === 'estimate' || item.provisional || item.conflict)
  return open ? `≈ ${display}` : display
}

interface Row {
  key: string
  label: string
  first: ReactNode
  second: ReactNode
  difference: string
}

const headClass = 'break-words py-1 text-end align-bottom font-medium sm:px-2'
const cellClass = 'break-words text-end sm:px-2 sm:py-1.5 sm:align-top'

/**
 * Usage of both periods in shared columns. On a phone the name of a value takes its own line, so both
 * periods and the difference still fit side by side.
 */
export function Periods({ first, second }: { first: PeriodComparison; second: PeriodComparison }) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const span = useDaySpan('medium')
  const number = new Intl.NumberFormat(i18n.language)
  const days = first.calendarDays - second.calendarDays
  const rows: Row[] = [
    {
      key: 'days',
      label: t('workshop.care.metrics.elapsed_days'),
      first: number.format(first.calendarDays),
      second: number.format(second.calendarDays),
      difference: signed(days, number.format(Math.abs(days))),
    },
    ...readingMetrics.map(metric => ({
      key: metric,
      label: t(`workshop.care.metrics.${metric}`),
      first: <ComparisonReading metric={metric} reading={first.usage[metric]} />,
      second: <ComparisonReading metric={metric} reading={second.usage[metric]} />,
      difference: metricDifference(metric, first.usage[metric], second.usage[metric], units),
    })),
  ]
  const bounded = readingMetrics.some(metric =>
    [first, second].some(({ usage }) => usage[metric]?.certainty === 'minimum'),
  )
  const line = 'grid grid-cols-3 gap-x-3 sm:table-row'
  return (
    <section className="space-y-2">
      <table className="block w-full table-fixed text-sm sm:table">
        <caption className="sr-only">{t('workshop.costs.comparison.title')}</caption>
        <thead className="block sm:table-header-group">
          <tr className={line}>
            <th scope="col" className="text-start align-bottom font-medium max-sm:sr-only sm:py-1">
              {t('workshop.care.fields.metric')}
            </th>
            {[first, second].map(({ period }, index) => (
              <th key={index} scope="col" className={headClass}>
                {t(index === 0 ? 'workshop.costs.comparison.first' : 'workshop.costs.comparison.second')}
                <span className="block text-xs font-normal text-neutral-600 dark:text-neutral-400">
                  {span(period.from, period.through)}
                </span>
              </th>
            ))}
            <th scope="col" className={headClass}>
              {t('workshop.costs.comparison.difference')}
            </th>
          </tr>
        </thead>
        <tbody className="block divide-y divide-neutral-200 border-t border-neutral-200 tabular-nums sm:table-row-group dark:divide-neutral-800 dark:border-neutral-800">
          {rows.map(row => (
            <tr key={row.key} className={`${line} max-sm:py-2`}>
              <th
                scope="row"
                className="break-words text-start font-normal max-sm:col-span-3 max-sm:text-neutral-600 sm:py-1.5 sm:align-top dark:max-sm:text-neutral-400"
              >
                {row.label}
              </th>
              <td className={`${cellClass}`}>{row.first}</td>
              <td className={`${cellClass}`}>{row.second}</td>
              <td className={`${cellClass} font-medium`}>{row.difference}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {bounded && <p className={mutedClass}>{t('workshop.costs.comparison.noDifference')}</p>}
    </section>
  )
}
