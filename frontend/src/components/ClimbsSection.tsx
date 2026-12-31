import { useEffect, useState } from 'react'
import { keepPreviousData, useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { CircleHelp } from 'lucide-react'
import { fetchActivityClimbs } from '@/api/enrichment'
import type { Activity, Climb } from '@/api/types'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { fmtNumber } from '@/lib/format'

interface Props {
  activity: Pick<Activity, 'id' | 'lift_count' | 'lift_duration_s' | 'lift_distance_m' | 'exclude_lift_subtraction'>
  onClimbHover?: (range: { startKm: number; endKm: number } | null) => void
}

const categoryStyles: Record<string, { bg: string; text: string }> = {
  HC: { bg: 'bg-purple-100 dark:bg-purple-900/30', text: 'text-purple-700 dark:text-purple-300' },
  '1': { bg: 'bg-red-100 dark:bg-red-900/30', text: 'text-red-700 dark:text-red-300' },
  '2': { bg: 'bg-accent-100 dark:bg-orange-900/30', text: 'text-orange-700 dark:text-orange-300' },
  '3': { bg: 'bg-yellow-100 dark:bg-yellow-900/30', text: 'text-yellow-700 dark:text-yellow-300' },
  '4': { bg: 'bg-green-100 dark:bg-green-900/30', text: 'text-green-700 dark:text-green-300' },
}

const sportClassStyles: Record<string, { bg: string; text: string }> = {
  S1: { bg: 'bg-green-100 dark:bg-green-900/30', text: 'text-green-700 dark:text-green-300' },
  S2: { bg: 'bg-blue-100 dark:bg-blue-900/30', text: 'text-blue-700 dark:text-blue-300' },
  S3: { bg: 'bg-yellow-100 dark:bg-yellow-900/30', text: 'text-yellow-700 dark:text-yellow-300' },
  S4: { bg: 'bg-orange-100 dark:bg-orange-900/30', text: 'text-orange-700 dark:text-orange-300' },
  S5: { bg: 'bg-red-100 dark:bg-red-900/30', text: 'text-red-700 dark:text-red-300' },
  leicht: { bg: 'bg-green-100 dark:bg-green-900/30', text: 'text-green-700 dark:text-green-300' },
  mittel: { bg: 'bg-yellow-100 dark:bg-yellow-900/30', text: 'text-yellow-700 dark:text-yellow-300' },
  schwer: { bg: 'bg-red-100 dark:bg-red-900/30', text: 'text-red-700 dark:text-red-300' },
}

function gradientColor(pct: number): string {
  if (pct >= 10) return 'bg-red-500'
  if (pct >= 6) return 'bg-yellow-500'
  if (pct >= 3) return 'bg-green-500'
  return 'bg-neutral-400'
}

function CategoryBadge({ climb }: { climb: Climb }) {
  const { t } = useTranslation()
  const displayKey = climb.sport_class ?? climb.category
  const style = sportClassStyles[displayKey] ?? categoryStyles[climb.category]
  if (!style) {
    return (
      <span className="inline-flex items-center px-2 py-0.5 rounded text-xs font-medium bg-neutral-100 dark:bg-neutral-800 text-neutral-500 dark:text-neutral-400">
        --
      </span>
    )
  }
  const isSportClass = climb.sport_class != null && sportClassStyles[climb.sport_class] != null
  const label = t(`climbs.categoryLabels.${displayKey}`)
  return (
    <span
      className={`inline-flex items-center gap-1 px-2 py-0.5 rounded text-xs font-bold ${style.bg} ${style.text}`}
      title={isSportClass ? `${climb.sport_class} — ${label}` : label}
    >
      {isSportClass ? (
        <>
          <span>{climb.sport_class}</span>
          <span className="font-normal opacity-75">{label}</span>
        </>
      ) : (
        label
      )}
    </span>
  )
}

function GradientBar({ pct }: { pct: number }) {
  const width = Math.min(Math.max((pct / 15) * 100, 8), 100)
  return (
    <div className="flex items-center gap-2">
      <div className="w-16 h-2 rounded-full bg-neutral-200 dark:bg-neutral-700 overflow-hidden">
        <div className={`h-full rounded-full ${gradientColor(pct)}`} style={{ width: `${width}%` }} />
      </div>
      <span className="tabular-nums text-neutral-700 dark:text-neutral-300">{fmtNumber(pct, 1)}%</span>
    </div>
  )
}

export default function ClimbsSection({ activity, onClimbHover }: Props) {
  const { t } = useTranslation()
  const { formatDistanceCompact, formatElevation } = useUnitFormatters()
  const [collapsed, setCollapsed] = useState(false)
  const [pinnedId, setPinnedId] = useState<string | null>(null)

  const { data, isLoading, isError } = useQuery({
    // The server leaves out what was ridden in a lift, so a decision about the lifts changes the list.
    queryKey: [
      'activity-climbs',
      activity.id,
      activity.lift_count ?? 0,
      activity.lift_duration_s ?? 0,
      activity.lift_distance_m ?? 0,
      activity.exclude_lift_subtraction ?? false,
    ],
    queryFn: () => fetchActivityClimbs(activity.id),
    placeholderData: keepPreviousData,
  })

  const climbs = data ?? []

  // Another list has other climbs: what was marked may be gone.
  useEffect(
    () => () => {
      setPinnedId(null)
      onClimbHover?.(null)
    },
    [data, onClimbHover],
  )

  if (isLoading) return null
  if (isError) return null

  if (climbs.length === 0) {
    return (
      <div>
        <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100 mb-2">{t('climbs.title')}</h2>
        <p className="text-sm text-neutral-400 dark:text-neutral-500">{t('climbs.empty')}</p>
      </div>
    )
  }

  return (
    <div>
      <button onClick={() => setCollapsed(!collapsed)} className="flex items-center gap-2 mb-3 cursor-pointer group">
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
          {t('climbs.title')}
        </h2>
        <span className="text-sm text-neutral-400">({climbs.length})</span>
      </button>

      {!collapsed && (
        <div className="overflow-x-auto rounded-lg border border-neutral-200 dark:border-neutral-800">
          <table className="w-full text-sm">
            <thead>
              <tr className="border-b border-neutral-200 dark:border-neutral-700 bg-neutral-50 dark:bg-neutral-800/50">
                <th className="text-center px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">#</th>
                <th className="text-right px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('climbs.table.length')}
                </th>
                <th className="text-right px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('climbs.table.elevationGain')}
                </th>
                <th className="text-left px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('climbs.table.gradient')}
                </th>
                <th className="text-left px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  <span className="inline-flex items-center gap-1">
                    {t('climbs.table.maxGradient')}
                    <span aria-label={t('climbs.maxGradientHintAria')} title={t('climbs.maxGradientHint')}>
                      <CircleHelp className="h-3.5 w-3.5 text-neutral-400" aria-hidden="true" />
                    </span>
                  </span>
                </th>
                <th className="text-center px-3 py-2 text-xs font-medium text-neutral-500 dark:text-neutral-400">
                  {t('climbs.table.category')}
                </th>
              </tr>
            </thead>
            <tbody>
              {climbs.map((climb, i) => {
                const range = { startKm: climb.start_distance_m / 1000, endKm: climb.end_distance_m / 1000 }
                const pinned = pinnedId === climb.id
                return (
                  <tr
                    key={climb.id}
                    className={`border-b border-neutral-100 dark:border-neutral-800 transition-colors cursor-default hover:bg-orange-50 dark:hover:bg-orange-900/10 ${
                      pinned
                        ? 'bg-orange-50 dark:bg-orange-900/10'
                        : i % 2 !== 0
                          ? 'bg-neutral-50/50 dark:bg-neutral-800/20'
                          : ''
                    }`}
                    onMouseEnter={() => onClimbHover?.(range)}
                    onMouseLeave={() => {
                      if (pinnedId) {
                        const p = climbs.find(c => c.id === pinnedId)
                        if (p) onClimbHover?.({ startKm: p.start_distance_m / 1000, endKm: p.end_distance_m / 1000 })
                      } else {
                        onClimbHover?.(null)
                      }
                    }}
                    onClick={() => {
                      const next = pinned ? null : climb.id
                      setPinnedId(next)
                      onClimbHover?.(next ? range : null)
                    }}
                  >
                    <td className="px-3 py-2 text-center text-xs text-neutral-600 dark:text-neutral-400">
                      {climb.climb_number}
                    </td>
                    <td className="px-3 py-2 text-right tabular-nums text-neutral-900 dark:text-neutral-100 font-medium">
                      {formatDistanceCompact(climb.length_m)}
                    </td>
                    <td className="px-3 py-2 text-right tabular-nums text-neutral-700 dark:text-neutral-300">
                      {formatElevation(climb.elevation_gain_m)}
                    </td>
                    <td className="px-3 py-2">
                      <GradientBar pct={climb.avg_gradient_pct} />
                    </td>
                    <td className="px-3 py-2">
                      <GradientBar pct={climb.max_gradient_pct} />
                    </td>
                    <td className="px-3 py-2 text-center">
                      <CategoryBadge climb={climb} />
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}
