import { useTranslation } from 'react-i18next'
import type { WorkshopEffects } from '@/api/workshop'
import { counterMetrics, formatUsageMetric, usageMetricLabels } from '@/lib/gearUsageMetrics'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { mutedClass } from '../controls'

/** The usage an entry states: an opening balance, or the share of one since a mounting. */
export function BalanceFacts({ data }: { data?: WorkshopEffects | null }) {
  const { t } = useTranslation()
  const units = useUnitFormatters()
  const metrics = counterMetrics.filter(metric => data?.balances?.[metric] !== undefined)
  if (!metrics.length) return null
  return (
    <>
      <dl className="space-y-0.5">
        {metrics.map(metric => (
          <div key={metric} className="flex flex-wrap items-baseline gap-x-2">
            <dt className={mutedClass}>{t(usageMetricLabels[metric])}</dt>
            <dd>{formatUsageMetric(metric, data?.balances?.[metric] ?? 0, units)}</dd>
          </div>
        ))}
      </dl>
      {data?.estimated && <p className={mutedClass}>{t('workshop.editor.estimated')}</p>}
    </>
  )
}
