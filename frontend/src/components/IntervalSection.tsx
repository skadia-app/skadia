import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchActivityIntervals } from '@/api/enrichment'
import type { ActivityInterval } from '@/api/types'
import { fmtDuration, fmtPower } from '@/lib/format'
import { formatSpeedValue } from '@/lib/sportFieldLabels'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

interface Props {
  activityId: string
  sportType: string
}

const intensityStyles: Record<string, { key: string; bg: string; text: string; dot: string }> = {
  hard: { key: 'hard', bg: 'bg-red-100 dark:bg-red-900/30', text: 'text-red-700 dark:text-red-300', dot: 'bg-red-500' },
  moderate: {
    key: 'moderate',
    bg: 'bg-orange-100 dark:bg-orange-900/30',
    text: 'text-orange-700 dark:text-orange-300',
    dot: 'bg-orange-500',
  },
  easy: {
    key: 'easy',
    bg: 'bg-green-100 dark:bg-green-900/30',
    text: 'text-green-700 dark:text-green-300',
    dot: 'bg-green-500',
  },
  recovery: {
    key: 'recovery',
    bg: 'bg-blue-100 dark:bg-blue-900/30',
    text: 'text-blue-700 dark:text-blue-300',
    dot: 'bg-blue-400',
  },
}

function IntensityBadge({ intensity }: { intensity: ActivityInterval['intensity'] }) {
  const { t } = useTranslation()
  const style = intensityStyles[intensity] ?? intensityStyles.recovery
  return (
    <span
      className={`inline-flex items-center gap-1.5 px-2 py-0.5 rounded text-xs font-medium ${style.bg} ${style.text}`}
    >
      <span className={`w-1.5 h-1.5 rounded-full ${style.dot}`} />
      {t(`activityOperations.intervals.intensity.${style.key}`)}
    </span>
  )
}

export default function IntervalSection({ activityId, sportType }: Props) {
  const { t } = useTranslation()
  const { options } = useUnitFormatters()
  const [collapsed, setCollapsed] = useState(false)

  const {
    data: intervals = [],
    isLoading,
    isError,
  } = useQuery({
    queryKey: ['activity-intervals', activityId],
    queryFn: () => fetchActivityIntervals(activityId),
  })

  if (isLoading) return null
  if (isError) return null
  if (intervals.length === 0) return null

  const hardCount = intervals.filter(iv => iv.intensity === 'hard').length

  return (
    <div>
      <button onClick={() => setCollapsed(!collapsed)} className="cursor-pointer flex items-center gap-2 mb-3 group">
        <svg
          className={`w-4 h-4 text-neutral-400 transition-transform ${collapsed ? '' : 'rotate-90'}`}
          fill="none"
          viewBox="0 0 24 24"
          stroke="currentColor"
          strokeWidth={2}
        >
          <path strokeLinecap="round" strokeLinejoin="round" d="M9 5l7 7-7 7" />
        </svg>
        <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100 group-hover:text-accent-DEFAULT transition-colors">
          {t('activityOperations.intervals.title')}
        </h2>
        <span className="text-sm text-neutral-400">
          {t('activityOperations.intervals.summary', { count: intervals.length, hardCount })}
        </span>
      </button>

      {!collapsed && (
        <div className="overflow-x-auto rounded-lg border border-neutral-200 dark:border-neutral-800">
          <table className="w-full text-sm">
            <thead>
              <tr className="border-b border-neutral-200 dark:border-neutral-700 bg-neutral-50 dark:bg-neutral-800/50">
                <th className="text-center px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">#</th>
                <th className="text-right px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('activityOperations.intervals.duration')}
                </th>
                <th className="text-right px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('activityOperations.intervals.power')}
                </th>
                <th className="text-right px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">HR</th>
                <th className="text-right px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('activityOperations.intervals.pace')}
                </th>
                <th className="text-right px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('activityOperations.intervals.cadence')}
                </th>
                <th className="text-left px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('activityOperations.intervals.intensityLabel')}
                </th>
              </tr>
            </thead>
            <tbody>
              {intervals.map((iv, i) => (
                <tr
                  key={iv.id}
                  className={`border-b border-neutral-100 dark:border-neutral-800 transition-colors ${
                    i % 2 !== 0 ? 'bg-neutral-50/50 dark:bg-neutral-800/20' : ''
                  }`}
                >
                  <td className="px-3 py-2 text-center text-xs text-neutral-600 dark:text-neutral-400">
                    {iv.segment_num}
                  </td>
                  <td className="px-3 py-2 text-right tabular-nums text-neutral-900 dark:text-neutral-100 font-medium">
                    {fmtDuration(iv.duration_s, 'abbr')}
                  </td>
                  <td className="px-3 py-2 text-right tabular-nums text-neutral-700 dark:text-neutral-300">
                    {iv.avg_power_w != null ? fmtPower(iv.avg_power_w) : '--'}
                  </td>
                  <td className="px-3 py-2 text-right tabular-nums text-neutral-700 dark:text-neutral-300">
                    {iv.avg_heart_rate != null ? `${iv.avg_heart_rate} bpm` : '--'}
                  </td>
                  <td className="px-3 py-2 text-right tabular-nums text-neutral-700 dark:text-neutral-300">
                    {iv.avg_speed_ms != null ? formatSpeedValue(iv.avg_speed_ms, sportType, undefined, options) : '--'}
                  </td>
                  <td className="px-3 py-2 text-right tabular-nums text-neutral-700 dark:text-neutral-300">
                    {iv.avg_cadence != null ? `${Math.round(iv.avg_cadence)} rpm` : '--'}
                  </td>
                  <td className="px-3 py-2">
                    <IntensityBadge intensity={iv.intensity} />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}
