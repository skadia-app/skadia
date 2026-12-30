import { ActivityMetricCard } from './ActivityMetricCard'
import { useState, useMemo, useCallback, useRef } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { fetchChildActivities, fetchActivityStreams } from '@/api/activities'
import { useActivityTrackSummaries } from '@/api/trackSummary'
import type { Activity, StreamPoint } from '@/api/types'
import ActivityCharts, { type SplitMarker } from '@/components/ActivityCharts'
import MultisportSection from '@/components/MultisportSection'
import { MultisportMap, type MultisportMapHandle } from '@/components/activity/MultisportMap'
import MultisportEnrichments from '@/components/activity/MultisportEnrichments'
import { ActivityPartLoadError } from '@/components/activity/ActivityPartLoadError'
import { multisportSummitPois, type MultisportSummitPoi } from '@/components/activity/highlightedPois'
import { normalizeSportTuple } from '@/lib/sportTaxonomy'
import { formatDuration } from '@/lib/utils'
import { useUnitFormatters } from '@/lib/useUnitFormatters'

function getSportEmoji(sportType: string): string {
  const normalized = normalizeSportTuple(sportType)
  const map: Record<string, string> = {
    swimming: '🏊',
    cycling: '🚴',
    running: '🏃',
    transition: '⚡',
    walking: '🚶',
    hiking: '🚶',
  }
  return map[normalized.sportType] ?? '●'
}

export function useActivityMultisportDetail(
  activity: Activity | undefined,
  activeActivityId: string,
  geoPOIAvailable: boolean,
) {
  const [hoveredChildId, setHoveredChildId] = useState<string | null>(null)
  const multisportMapRef = useRef<MultisportMapHandle>(null)
  // Load child activities for multisport parent
  const { data: childActivities, isError: childrenError } = useQuery<Activity[]>({
    queryKey: ['activity-children', activeActivityId],
    queryFn: () => fetchChildActivities(activeActivityId!),
    enabled: !!activeActivityId && activity?.sport_type === 'multisport',
  })

  // Load child streams for multisport combined chart
  const { data: childStreams } = useQuery({
    queryKey: ['multisport-streams', activeActivityId, childActivities?.map(c => c.id)],
    queryFn: async () => {
      if (!childActivities || childActivities.length === 0) return null
      const results = await Promise.all(childActivities.map(child => fetchActivityStreams(child.id)))
      return results // StreamPoint[][] — one array per child
    },
    enabled:
      !!activeActivityId && activity?.sport_type === 'multisport' && !!childActivities && childActivities.length > 0,
  })

  // Compute merged streams + split markers for multisport combined chart
  const multisportChartData = useMemo(() => {
    if (!childStreams?.length || !childActivities) return null

    const pairs = childActivities
      .map((child, i) => ({ child, streams: childStreams[i] ?? [] }))
      .filter(p => p.streams.length > 0)
      .sort((a, b) => new Date(a.child.started_at).getTime() - new Date(b.child.started_at).getTime())

    if (pairs.length === 0) return null

    const merged: StreamPoint[] = []
    let distanceOffset = 0
    const splitMarkers: SplitMarker[] = []

    const t0 = new Date(pairs[0].streams[0].time).getTime()

    for (let i = 0; i < pairs.length; i++) {
      const { streams: childStream } = pairs[i]

      if (i > 0) {
        const prevSport = pairs[i - 1].child.sport_type
        const currSport = pairs[i].child.sport_type
        const elapsedMin = (new Date(childStream[0].time).getTime() - t0) / 60000
        const distKm = distanceOffset / 1000
        const label = `${getSportEmoji(prevSport)}→${getSportEmoji(currSport)}`
        splitMarkers.push({ elapsedMin, distanceKm: distKm, label })
      }

      for (const point of childStream) {
        merged.push(
          point.distance_m == null ? { ...point } : { ...point, distance_m: point.distance_m + distanceOffset },
        )
      }

      const lastPoint = childStream[childStream.length - 1]
      distanceOffset += lastPoint?.distance_m ?? 0
    }

    return { merged, splitMarkers }
  }, [childStreams, childActivities])

  const handleMultisportHover = useCallback(
    (index: number | null) => {
      if (index == null) {
        multisportMapRef.current?.setHoverPoint(null)
        return
      }
      const pt = multisportChartData?.merged[index]
      if (pt?.lat != null && pt?.lng != null) {
        multisportMapRef.current?.setHoverPoint({ lat: pt.lat, lng: pt.lng })
      }
    },
    [multisportChartData],
  )

  // Summits and passes of the sub-activities, shown on the multisport map.
  const gpsChildIds = useMemo(() => (childActivities ?? []).filter(c => c.has_gps).map(c => c.id), [childActivities])
  const childTrackSummaries = useActivityTrackSummaries(gpsChildIds, geoPOIAvailable)
  const multisportSummits = useMemo<MultisportSummitPoi[]>(() => {
    if (!childActivities) return []
    return multisportSummitPois(
      gpsChildIds.map((id, i) => {
        const streamsIdx = childActivities.findIndex(c => c.id === id)
        const childGpsStreams = (childStreams?.[streamsIdx] ?? []).filter(
          (s): s is StreamPoint & { lat: number; lng: number } => s.lat != null && s.lng != null,
        )
        return { activityId: id, summary: childTrackSummaries[i], gpsStreams: childGpsStreams }
      }),
    )
  }, [childActivities, childStreams, gpsChildIds, childTrackSummaries])

  return {
    childActivities,
    childrenError,
    hoveredChildId,
    setHoveredChildId,
    multisportMapRef,
    multisportChartData,
    handleMultisportHover,
    multisportSummits,
  }
}

export function ActivityMultisportDetail({
  activity,
  detail,
}: {
  activity: Activity
  detail: ReturnType<typeof useActivityMultisportDetail>
}) {
  const { t } = useTranslation()
  const { formatDistance, formatElevation } = useUnitFormatters()
  const {
    childActivities,
    childrenError,
    hoveredChildId,
    setHoveredChildId,
    multisportMapRef,
    multisportChartData,
    handleMultisportHover,
    multisportSummits,
  } = detail
  return (
    <>
      {/* Multisport parent — combined view */}
      {activity.sport_type === 'multisport' && (
        <div className="space-y-4">
          {/* Combined map */}
          <MultisportMap
            ref={multisportMapRef}
            activityId={activity.id}
            className="h-80 w-full rounded-xl overflow-hidden border border-neutral-200 dark:border-neutral-800"
            hoveredActivityId={hoveredChildId}
            summits={multisportSummits}
          />

          <div className="grid grid-cols-3 gap-3">
            <ActivityMetricCard label={t('activityDetail.totalDuration')}>
              {formatDuration(activity.elapsed_time_s ?? 0)}
            </ActivityMetricCard>
            <ActivityMetricCard label={t('activityDetail.totalDistance')}>
              {formatDistance(activity.distance_m)}
            </ActivityMetricCard>
            {(activity.elevation_gain_m ?? 0) > 0 && (
              <ActivityMetricCard label={t('activityDetail.elevationGain')}>
                {formatElevation(activity.elevation_gain_m)}
              </ActivityMetricCard>
            )}
          </div>

          {/* Discipline list + ungroup */}
          {childrenError && <ActivityPartLoadError part="children" />}
          {childActivities && childActivities.length > 0 && (
            <div className="space-y-2">
              <h3 className="text-sm font-medium text-neutral-500 dark:text-neutral-400">
                {t('activityDetail.multisportDisciplines')}
              </h3>
              <MultisportSection children={childActivities} onHoverChild={setHoveredChildId} />
            </div>
          )}

          {/* Combined time-series data streams */}
          {multisportChartData && multisportChartData.merged.length > 0 && (
            <ActivityCharts
              streams={multisportChartData.merged}
              onHover={handleMultisportHover}
              splitMarkers={multisportChartData.splitMarkers}
              defaultXMode={childActivities?.some(c => c.has_gps) ? 'distance' : 'time'}
            />
          )}

          {/* Enrichments from child activities */}
          {childActivities && childActivities.length > 0 && (
            <MultisportEnrichments childActivities={childActivities} timezone={activity.timezone} />
          )}
        </div>
      )}
    </>
  )
}
