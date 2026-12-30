import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchStops } from '@/api/enrichment'
import { fmtDuration, fmtTime } from '@/lib/format'
import type { ActivityStop } from '@/api/types'
import StopPoiIcon from '@/components/activity/StopPoiIcon'

interface Props {
  activityId: string
  timezone?: string | null
}

function getStopTitle(stop: ActivityStop, poiTypeLabels: Record<string, string>, fallback: string): string {
  if (stop.poi_name) return stop.poi_name
  if (stop.poi_type && poiTypeLabels[stop.poi_type]) return poiTypeLabels[stop.poi_type]
  if (stop.name) return stop.name
  return fallback
}

export default function StopsSection({ activityId, timezone }: Props) {
  const { t } = useTranslation()
  const [collapsed, setCollapsed] = useState(false)

  const {
    data: stops = [],
    isLoading,
    isError,
  } = useQuery({
    queryKey: ['activity-stops', activityId],
    queryFn: () => fetchStops(activityId),
  })

  if (isLoading) return null
  if (isError) return null
  if (stops.length === 0) return null

  return (
    <div>
      <button onClick={() => setCollapsed(!collapsed)} className="flex items-center gap-2 mb-3 group cursor-pointer">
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
          {t('activityOperations.stops.title')}
        </h2>
        <span className="text-sm text-neutral-400">({stops.length})</span>
      </button>

      {!collapsed && (
        <div className="space-y-1.5">
          {stops.map(stop => {
            const title = getStopTitle(
              stop,
              t('activityOperations.stops.poiTypes', { returnObjects: true }) as Record<string, string>,
              t('activityOperations.stops.fallbackTitle'),
            )
            const isFallback = !stop.poi_name && !stop.name
            return (
              <div
                key={stop.id}
                className="flex items-center justify-between text-sm px-3 py-2 rounded-lg bg-neutral-50 dark:bg-neutral-800/40"
              >
                <div className="flex items-center gap-3">
                  <span className="text-xs tabular-nums text-neutral-500 dark:text-neutral-400">
                    {fmtTime(stop.started_at, timezone)}
                  </span>
                  <StopPoiIcon poiType={stop.poi_type} variant="activity" />
                  <span
                    className={
                      isFallback
                        ? 'text-neutral-500 dark:text-neutral-400'
                        : 'font-medium text-neutral-800 dark:text-neutral-200'
                    }
                  >
                    {title}
                  </span>
                  {stop.confidence === 'speed_fallback' && stop.poi_type && (
                    <span className="text-xs px-1.5 py-0.5 rounded bg-neutral-100 dark:bg-neutral-800 text-neutral-500">
                      {t('activityOperations.stops.pause')}
                    </span>
                  )}
                </div>
                <span className="tabular-nums text-neutral-600 dark:text-neutral-400">
                  {fmtDuration(stop.duration_s, 'short')}
                </span>
              </div>
            )
          })}
        </div>
      )}
    </div>
  )
}
