import { useTranslation } from 'react-i18next'
import type { WorkshopLegacyTotals, WorkshopMetric, WorkshopTakeoverExplanation } from '@/api/workshop'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatUsageMetric, readingMetrics, usageMetricLabels } from '@/lib/gearUsageMetrics'
import { fmtNumber } from '@/lib/format'

const reviewCounts = [
  'gear',
  'parts',
  'assignments',
  'activityAssignments',
  'swaps',
  'rotations',
  'members',
  'costs',
  'unknownCurrency',
] as const
type Count = (typeof reviewCounts)[number]
type Scope = 'gearUsage' | 'partUsage'

type Total = { before: number; after: number } & (
  | { count: Count }
  | { currency: string }
  | { scope: Scope; metric: WorkshopMetric }
)

/** The totals of both sides by row; those that stay at zero are left out. */
function totals(before: WorkshopLegacyTotals, after: WorkshopLegacyTotals): Total[] {
  const currencies = new Set([...Object.keys(before.amounts ?? {}), ...Object.keys(after.amounts ?? {})])
  const rows: Total[] = [
    ...reviewCounts.map(count => ({ count, before: before[count], after: after[count] })),
    ...[...currencies].map(currency => ({
      currency,
      before: before.amounts?.[currency] ?? 0,
      after: after.amounts?.[currency] ?? 0,
    })),
    ...(['gearUsage', 'partUsage'] as const).flatMap(scope =>
      readingMetrics.map(metric => ({
        scope,
        metric,
        before: before[scope]?.[metric] ?? 0,
        after: after[scope]?.[metric] ?? 0,
      })),
    ),
  ]
  return rows.filter(row => row.before !== 0 || row.after !== 0)
}

export function changedTotals(before: WorkshopLegacyTotals, after: WorkshopLegacyTotals) {
  return totals(before, after).some(row => row.before !== row.after)
}

/** Formats an amount in hundredths of a currency unit. */
function money(value: number, currency: string, locale: string) {
  try {
    return fmtNumber(value / 100, { style: 'currency', currency }, locale)
  } catch {
    return `${value / 100} ${currency}`
  }
}

/**
 * Legacy totals before a takeover beside those of the dated history after it. A changed usage total names its
 * causes below it when they are known. On a phone each row puts its label above the two values, which stay side by
 * side and carry their column name.
 */
export function LegacyTotalsTable({
  before,
  after,
  explanations = [],
  changedOnly = false,
}: {
  before: WorkshopLegacyTotals
  after: WorkshopLegacyTotals
  explanations?: readonly WorkshopTakeoverExplanation[] | null
  changedOnly?: boolean
}) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const locale = units.options.locale
  const nums = (value: number) => fmtNumber(value, {}, locale)
  const usage = (metric: WorkshopMetric, value: number) => formatUsageMetric(metric, value, units, { fixedHours: true })
  const label = (row: Total) =>
    'count' in row
      ? t(`workshop.review.takeover.counts.${row.count}`)
      : 'currency' in row
        ? t('workshop.review.takeover.costCurrency', { currency: row.currency })
        : t(`workshop.review.takeover.${row.scope}`, { metric: t(usageMetricLabels[row.metric]) })
  const format = (row: Total, value: number) =>
    'count' in row ? nums(value) : 'currency' in row ? money(value, row.currency, locale) : usage(row.metric, value)
  const causes = (row: Total) =>
    'scope' in row
      ? (explanations ?? []).filter(
          e => (e.scope === 'gear') === (row.scope === 'gearUsage') && e.metric === row.metric && e.delta,
        )
      : []
  const cell =
    'px-3 pb-1.5 sm:py-1.5 sm:text-end max-sm:before:block max-sm:before:text-xs max-sm:before:text-neutral-500 max-sm:before:content-[attr(data-label)] dark:max-sm:before:text-neutral-400'
  return (
    <div className="rounded-lg border border-neutral-200 dark:border-neutral-800">
      <table className="w-full text-start tabular-nums max-sm:block">
        <thead className="bg-neutral-50 max-sm:sr-only dark:bg-neutral-900">
          <tr>
            <th className="px-3 py-1.5 text-start">{t('workshop.review.metric')}</th>
            <th className="px-3 py-1.5 text-end">{t('workshop.changes.preview.before')}</th>
            <th className="px-3 py-1.5 text-end">{t('workshop.changes.preview.after')}</th>
          </tr>
        </thead>
        <tbody className="divide-y divide-neutral-200 max-sm:block dark:divide-neutral-800">
          {totals(before, after)
            .filter(row => !changedOnly || row.before !== row.after)
            .map(row => (
              <tr key={label(row)} className="max-sm:grid max-sm:grid-cols-2">
                <th scope="row" className="px-3 py-1.5 text-start align-top font-medium max-sm:col-span-2">
                  {label(row)}
                  {causes(row).map(e => (
                    <p key={e.code} className="mt-0.5 text-xs font-normal text-neutral-600 dark:text-neutral-400">
                      {t(`workshop.review.takeover.explanations.${e.code}`, {
                        delta: (e.delta < 0 ? '\u2212' : '+') + usage(e.metric, Math.abs(e.delta)),
                        entries: t(`workshop.review.takeover.entries.${e.scope}`, { count: e.count }),
                      })}
                    </p>
                  ))}
                </th>
                <td data-label={t('workshop.changes.preview.before')} className={cell}>
                  {format(row, row.before)}
                </td>
                <td data-label={t('workshop.changes.preview.after')} className={cell}>
                  {format(row, row.after)}
                </td>
              </tr>
            ))}
        </tbody>
      </table>
    </div>
  )
}
