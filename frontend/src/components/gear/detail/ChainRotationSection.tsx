import { useTranslation } from 'react-i18next'
import type { ChainRotationMember } from '@/api/types'
import { USAGE_METRIC_LABELS, type ServiceMetricKey } from '@/lib/gearUsageMetrics'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { formatGearUsageMetricValue } from './gearMetrics'

export const CHAIN_ROTATION_METRICS = [
  'distance_m',
  'moving_time_s',
  'elapsed_time_s',
  'elevation_gain_m',
  'elevation_loss_m',
] as const satisfies readonly ServiceMetricKey[]
export type ChainRotationMetricKey = (typeof CHAIN_ROTATION_METRICS)[number]

/** Return the member's accumulated value for the given metric. */
function chainRotationMemberValue(member: ChainRotationMember, metric: ChainRotationMetricKey): number {
  switch (metric) {
    case 'distance_m':
      return member.total_distance_m ?? 0
    case 'moving_time_s':
      return member.total_moving_time_s ?? 0
    case 'elapsed_time_s':
      return member.total_time_s ?? 0
    case 'elevation_gain_m':
      return member.total_elevation_gain_m ?? 0
    case 'elevation_loss_m':
      return member.total_elevation_loss_m ?? 0
  }
}

export function RotationMembers({
  members,
  metric,
  intervalValue,
  sortMetric,
  setSortMetric,
}: {
  members: ChainRotationMember[]
  metric: ChainRotationMetricKey
  intervalValue: number
  sortMetric: ChainRotationMetricKey
  setSortMetric: (metric: ChainRotationMetricKey) => void
}) {
  const { t } = useTranslation()
  const unitFormatters = useUnitFormatters()
  if (!members?.length) return null
  const sortedMembers = [...members].sort(
    (a, b) => chainRotationMemberValue(b, sortMetric) - chainRotationMemberValue(a, sortMetric),
  )
  return (
    <div className="space-y-1.5">
      <div className="flex items-center justify-between mb-1">
        <span className="text-xs text-neutral-400">{t('gearPages.chainRotation.sorting')}</span>
        <select
          value={sortMetric}
          onChange={e => setSortMetric(e.target.value as ChainRotationMetricKey)}
          className="text-xs rounded border border-neutral-200 dark:border-neutral-700 bg-white dark:bg-neutral-900 px-1.5 py-0.5 text-neutral-700 dark:text-neutral-300"
        >
          {CHAIN_ROTATION_METRICS.map(m => (
            <option key={m} value={m}>
              {USAGE_METRIC_LABELS[m]}
            </option>
          ))}
        </select>
      </div>
      {sortedMembers.map(m => {
        const currentValue = chainRotationMemberValue(m, metric)
        const progress = intervalValue > 0 ? Math.min((currentValue / intervalValue) * 100, 100) : 0
        const isDue = progress >= 100

        return (
          <div key={m.id} className="flex items-center gap-3">
            <div
              className={`w-2 h-2 rounded-full flex-shrink-0 ${m.is_active ? 'bg-emerald-500' : 'bg-neutral-300 dark:bg-neutral-600'}`}
            />
            <div className="flex-1 min-w-0">
              <div className="flex items-center justify-between text-xs">
                <span
                  className={`font-medium ${m.is_active ? 'text-neutral-900 dark:text-neutral-100' : 'text-neutral-500 dark:text-neutral-400'}`}
                >
                  {m.component_name}
                  {m.is_active && (
                    <span className="ml-1 text-emerald-600 dark:text-emerald-400">
                      ({t('gearPages.chainRotation.installed')})
                    </span>
                  )}
                </span>
                <span className={isDue ? 'text-rose-500 font-medium' : 'text-neutral-500'}>
                  {formatGearUsageMetricValue(metric, currentValue, unitFormatters)} /{' '}
                  {formatGearUsageMetricValue(metric, intervalValue, unitFormatters)}
                </span>
              </div>
              <div className="w-full h-1 rounded-full bg-neutral-200 dark:bg-neutral-700 mt-0.5">
                <div
                  className={`h-full rounded-full transition-all ${isDue ? 'bg-rose-500' : 'bg-accent-400'}`}
                  style={{ width: `${progress}%` }}
                />
              </div>
            </div>
          </div>
        )
      })}
    </div>
  )
}
