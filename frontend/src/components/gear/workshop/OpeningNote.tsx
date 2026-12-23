import { useTranslation } from 'react-i18next'
import type { WorkshopMetric, WorkshopTotals } from '@/api/workshop'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatUsageMetric } from '@/lib/gearUsageMetrics'
import { partDate } from './dates'

/** The opening balance a total contains, so usage without any activity explains itself. */
export function OpeningNote({
  totals,
  metrics,
  zone = 'UTC',
}: {
  totals: WorkshopTotals
  metrics: readonly WorkshopMetric[]
  zone?: string
}) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const byDate = new Map<string, string[]>()
  for (const metric of metrics) {
    const opening = totals[metric]?.opening
    if (!opening) continue
    const date = partDate(opening.at, zone, units.options.locale)
    byDate.set(date, [...(byDate.get(date) ?? []), formatUsageMetric(metric, opening.value, units)])
  }
  if (!byDate.size) return null
  return (
    <ul className="text-xs text-neutral-600 max-sm:basis-full dark:text-neutral-400">
      {[...byDate].map(([date, values]) => (
        <li key={date}>{t('workshop.parts.opening', { value: values.join(' · '), date })}</li>
      ))}
    </ul>
  )
}
