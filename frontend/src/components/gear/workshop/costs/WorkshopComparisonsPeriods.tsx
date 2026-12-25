import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { WorkshopMetric, ComparisonMetric, CurrencyCost, PeriodComparison } from '@/api/workshop'
import { formatUsageMetric, readingMetrics } from '@/lib/gearUsageMetrics'
import { useUnitFormatters, type UnitFormatters } from '@/lib/useUnitFormatters'
import { mutedClass } from '../controls'
import { toUnits, unitsToAmount } from './costBreakdown'
import { useCurrencyOrder } from './currencyOrder'
import { formatCostAmount } from './ledgerCommands'
import { useUsageRatio } from './usageRatio'
import { ComparisonReading } from './WorkshopComparisonsReading'
import { dateFormat, fmtNumber } from '@/lib/format'

/** Writes out the first and last day of a period in the chosen language. */
export function useDaySpan(dateStyle: 'medium' | 'long') {
  const { t, i18n } = useTranslation()
  const format = dateFormat({ dateStyle, timeZone: 'UTC' }, undefined, i18n.language)
  const day = (value: string) => format.format(new Date(`${value}T00:00:00Z`))
  return (from: string, through: string) => t('workshop.range.dateSpan', { from: day(from), through: day(through) })
}

function signed(value: number | bigint, display: string) {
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

/** The booked sum of a period. Without any booking it is zero; otherwise a missing sum is unknown. */
function periodCost({ costs }: PeriodComparison, currency: string): Partial<CurrencyCost> | undefined {
  const total = costs.totals?.find(total => total.currency === currency)
  return total ?? (costs.postings?.length ? undefined : { amount: '0', complete: true })
}

/** Sums and ratios of every currency either period has. */
function useCostRows(first: PeriodComparison, second: PeriodComparison): Row[] {
  const { t, i18n } = useTranslation()
  const ratioOf = useUsageRatio()
  const currencies = [
    ...new Set([first, second].flatMap(({ costs }) => (costs.totals ?? []).map(total => total.currency))),
  ].sort(useCurrencyOrder())
  const named = (label: string, currency: string) => (currencies.length > 1 ? `${label} (${currency})` : label)
  if (!currencies.length)
    return [{ key: 'costs', label: t('workshop.costs.title'), first: '—', second: '—', difference: '—' }]
  return currencies.flatMap(currency => {
    const [a, b] = [periodCost(first, currency), periodCost(second, currency)]
    const amount = (cost: typeof a) => (
      <>
        {formatCostAmount(cost?.amount, currency, i18n.language)}
        {cost && !cost.complete && (
          <p className="text-xs text-neutral-600 dark:text-neutral-400">{t('workshop.costs.postings.partialTotal')}</p>
        )}
      </>
    )
    const [unitsA, unitsB] = [a, b].map(cost => (cost?.complete ? toUnits(cost.amount) : undefined))
    const rest = unitsA === undefined || unitsB === undefined ? undefined : unitsA - unitsB
    const ratios = (['perKm', 'perMovingHour'] as const)
      .filter(key => a?.[key] || b?.[key])
      .map(key => {
        const change = a?.[key] && b?.[key] ? Number(a[key]) - Number(b[key]) : undefined
        const ratio = ratioOf(key, a?.[key], currency)
        return {
          key: `${key}:${currency}`,
          label: named(ratio.label, currency),
          first: ratio.text,
          second: ratioOf(key, b?.[key], currency).text,
          difference:
            change === undefined ? '—' : signed(change, ratioOf(key, Math.abs(change).toFixed(12), currency).text),
        }
      })
    return [
      {
        key: `costs:${currency}`,
        label: named(t('workshop.costs.title'), currency),
        first: amount(a),
        second: amount(b),
        difference:
          rest === undefined
            ? '—'
            : signed(rest, formatCostAmount(unitsToAmount(rest < 0n ? -rest : rest), currency, i18n.language)),
      },
      ...ratios,
    ]
  })
}

const headClass = 'break-words py-1 text-end align-bottom font-medium sm:px-2'
const cellClass = 'break-words text-end sm:px-2 sm:py-1.5 sm:align-top'

/**
 * Usage and costs of both periods in shared columns. On a phone the name of a value takes its own line, so both
 * periods and the difference still fit side by side.
 */
export function Periods({ first, second }: { first: PeriodComparison; second: PeriodComparison }) {
  const { t, i18n } = useTranslation()
  const units = useUnitFormatters()
  const span = useDaySpan('medium')
  const number = (value: number) => fmtNumber(value, {}, i18n.language)
  const days = first.calendarDays - second.calendarDays
  const rows: Row[] = [
    {
      key: 'days',
      label: t('workshop.care.metrics.elapsed_days'),
      first: number(first.calendarDays),
      second: number(second.calendarDays),
      difference: signed(days, number(Math.abs(days))),
    },
    ...readingMetrics.map(metric => ({
      key: metric,
      label: t(`workshop.care.metrics.${metric}`),
      first: <ComparisonReading metric={metric} reading={first.usage[metric]} />,
      second: <ComparisonReading metric={metric} reading={second.usage[metric]} />,
      difference: metricDifference(metric, first.usage[metric], second.usage[metric], units),
    })),
    ...useCostRows(first, second),
  ]
  const bounded =
    readingMetrics.some(metric => [first, second].some(({ usage }) => usage[metric]?.certainty === 'minimum')) ||
    [first, second].some(({ costs }) => costs.totals?.some(total => !total.complete))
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
