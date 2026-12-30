import { useState, useRef, useEffect, useCallback, useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import type { Activity, StreamPoint, GeoTag, ActivityStop } from '@/api/types'
import { useActivityTrackSummary, type TrackSummaryGeoTagItem } from '@/api/trackSummary'
import { fetchGeoTags, fetchStops } from '@/api/enrichment'
import { fetchTags } from '@/api/tags'
import type { ZoomRange } from '@/components/ActivityCharts'
import { useSportColor } from '@/lib/globalSportSettings'
import ActivityLocationTagSection from '@/components/ActivityLocationTagSection'
import MapFullscreen from '@/components/MapFullscreen'
import SurfacesSection from '@/components/SurfacesSection'
import TrackMap, {
  type HighlightedPoi,
  type HighlightedPoiHoverKind,
  type SurfaceHighlightKey,
} from '@/components/activity/TrackMap'
import { resolveTrackSummaryPoiCoords, summitPoisFromTrackSummary } from '@/components/activity/highlightedPois'
import { PiPMap } from '@/components/activity/PiPMap'
import { useStickyHighlight, type HighlightKind } from '@/hooks/useStickyHighlight'
import TrackSummary, { buildStatsRowProps, type ScaleKind } from '@/components/track-summary/TrackSummary'
import StatsRow from '@/components/track-summary/StatsRow'

function appendPoi(
  pois: HighlightedPoi[],
  item: TrackSummaryGeoTagItem,
  gpsStreams: (StreamPoint & { lat: number; lng: number })[],
  id: string,
  category: HighlightedPoi['category'],
) {
  const coords = resolveTrackSummaryPoiCoords(item, gpsStreams)
  if (!coords) return
  pois.push({
    id,
    category,
    name: item.name,
    lat: coords.lat,
    lng: coords.lng,
    trackPos: item.track_pos,
    distM: item.dist_m,
    eleM: item.ele_m,
  })
}

export function useActivityTrackDetail(
  activity: Activity | undefined,
  activeActivityId: string,
  streams: StreamPoint[] | undefined,
  geoPOIAvailable: boolean,
  surfaceEnrichmentAvailable: boolean,
) {
  const { data: geoTags } = useQuery<GeoTag[]>({
    queryKey: ['activity-geo-tags', activeActivityId],
    queryFn: () => fetchGeoTags(activeActivityId!),
    enabled: !!activeActivityId && (activity?.has_gps ?? false) && geoPOIAvailable,
  })

  const { data: stops } = useQuery<ActivityStop[]>({
    queryKey: ['activity-stops', activeActivityId],
    queryFn: () => fetchStops(activeActivityId!),
    enabled: !!activeActivityId && geoPOIAvailable,
  })

  const trackSummaryEnabled =
    !!activity && activity.sport_type !== 'multisport' && (geoPOIAvailable || surfaceEnrichmentAvailable)
  const trackSummaryQuery = useActivityTrackSummary(activeActivityId, trackSummaryEnabled)

  const [mapFullscreen, setMapFullscreen] = useState(false)
  const [highlightedPoiHoverKind, setHighlightedPoiHoverKind] = useState<HighlightedPoiHoverKind | null>(null)

  // The surface chart and map share the same hover and pin.
  const surfaceHighlight = useStickyHighlight<SurfaceHighlightKey>()

  // Scale (SAC/MTB/VF) hover+pin state — drives TrackMap rainbow highlight + ScaleLegend.
  const [scaleHover, setScaleHover] = useState<ScaleKind | null>(null)
  const [scalePin, setScalePin] = useState<ScaleKind | null>(null)
  const scaleEffective = scaleHover ?? scalePin

  const handleScaleHover = useCallback((kind: ScaleKind | null) => {
    setScaleHover(kind)
  }, [])

  const handleScalePin = useCallback((kind: ScaleKind) => {
    setScalePin(prev => (prev === kind ? null : kind))
  }, [])
  const mapContainerRef = useRef<HTMLDivElement>(null)
  const [mapInView, setMapInView] = useState(true)

  useEffect(() => {
    const el = mapContainerRef.current
    if (!el) return
    const obs = new IntersectionObserver(([entry]) => setMapInView(entry.isIntersecting), { threshold: 0.75 })
    obs.observe(el)
    return () => obs.disconnect()
  }, [activity?.id])

  const gpsStreams = useMemo(
    () =>
      (streams ?? []).filter((s): s is StreamPoint & { lat: number; lng: number } => s.lat != null && s.lng != null),
    [streams],
  )

  const highlightedPois = useMemo<HighlightedPoi[]>(() => {
    const summary = trackSummaryQuery.data
    if (!summary || activity?.sport_type === 'multisport') return []

    const pois: HighlightedPoi[] = summitPoisFromTrackSummary(summary, gpsStreams)
    for (const item of summary.waters ?? []) {
      appendPoi(
        pois,
        item,
        gpsStreams,
        `summary-water-${item.id}`,
        item.kind === 'still' ? 'still_water' : 'flowing_water',
      )
    }
    for (const item of summary.settlements ?? []) {
      appendPoi(pois, item, gpsStreams, `summary-settlement-${item.id}`, 'settlement')
    }

    return pois.sort((a, b) => (a.distM ?? Number.MAX_SAFE_INTEGER) - (b.distM ?? Number.MAX_SAFE_INTEGER))
  }, [activity?.sport_type, gpsStreams, trackSummaryQuery.data])

  const handleTrackSummarySymbolHover = useCallback((kind: HighlightedPoiHoverKind) => {
    setHighlightedPoiHoverKind(kind)
  }, [])

  const handleTrackSummarySymbolLeave = useCallback(() => {
    setHighlightedPoiHoverKind(null)
  }, [])

  // Load tags for the location section on indoor activities
  const { data: allTagsForLocation = [] } = useQuery({
    queryKey: ['tags'],
    queryFn: fetchTags,
    enabled: activity != null && !activity.has_gps,
  })
  const locationTagsForActivity = allTagsForLocation.filter(t => t.lat != null && t.lng != null)
  const assignedLocationTag = locationTagsForActivity.find(t => (activity?.tags ?? []).includes(t.name)) ?? null

  return {
    trackSummaryEnabled,
    trackSummaryQuery,
    geoTags,
    stops,
    mapFullscreen,
    setMapFullscreen,
    highlightedPoiHoverKind,
    surfaceHighlight,
    summaryInteractions: {
      onSymbolHover: handleTrackSummarySymbolHover,
      onSymbolLeave: handleTrackSummarySymbolLeave,
      pinnedScale: scalePin,
      onScaleHover: handleScaleHover,
      onScalePin: handleScalePin,
    },
    scaleEffective,
    mapContainerRef,
    mapInView,
    highlightedPois,
    locationTagsForActivity,
    locationPin:
      assignedLocationTag && assignedLocationTag.lat != null && assignedLocationTag.lng != null
        ? {
            lat: assignedLocationTag.lat,
            lng: assignedLocationTag.lng,
            name: assignedLocationTag.name,
            color: assignedLocationTag.color,
          }
        : undefined,
  }
}

type TrackDetail = ReturnType<typeof useActivityTrackDetail>

export function ActivityTrackDetail({
  activity,
  streams,
  streamsLoading,
  hoverIndex,
  zoomRange,
  hiddenModules: effectiveHiddenModules,
  detail,
}: {
  activity: Activity
  streams: StreamPoint[] | undefined
  streamsLoading: boolean
  hoverIndex: number | null
  zoomRange: ZoomRange | null
  hiddenModules: Set<string>
  detail: TrackDetail
}) {
  const sportColor = useSportColor()
  if (activity.sport_type === 'multisport') return null
  const { trackSummaryEnabled, trackSummaryQuery, surfaceHighlight, summaryInteractions, scaleEffective } = detail
  const summary = trackSummaryQuery.data
  const mapActivityProps = {
    sportColor: sportColor(activity),
    sportType: activity.sport_type,
    subType: activity.sub_type,
    fitSportId: activity.fit_sport_id,
    fitSubSportId: activity.fit_sub_sport_id,
    hasGps: activity.has_gps,
    hasHighRateTrack: Boolean(activity.has_high_rate_track),
    activityId: activity.id,
    geoTags: detail.geoTags,
  }
  return (
    <>
      {/* Location (only for indoor activities without GPS, not for multisport parents) */}
      {!activity.has_gps && (
        <ActivityLocationTagSection
          activityId={activity.id}
          currentTags={activity.tags ?? []}
          locationTags={detail.locationTagsForActivity}
          locationLat={activity.location_lat}
          locationLng={activity.location_lng}
          onUpdate={() => {}}
        />
      )}

      <section className="rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 p-4 space-y-4">
        {trackSummaryEnabled && !trackSummaryQuery.isError && (
          <TrackSummary
            summary={trackSummaryQuery.data}
            sportType={activity.sport_type}
            subType={activity.sub_type}
            {...summaryInteractions}
            suppressPillsAtTop
          >
            {!effectiveHiddenModules.has('surfaces') && (
              <SurfacesSection
                summary={trackSummaryQuery.data ?? null}
                summaryLoading={trackSummaryQuery.isLoading}
                activityId={activity.id}
                onHighlight={surfaceHighlight.setHover as (h: HighlightKind) => void}
                pinnedType={surfaceHighlight.sticky}
                onPin={surfaceHighlight.handleClick}
                streamsLoading={streamsLoading}
                pills={
                  trackSummaryQuery.data && (
                    <StatsRow
                      {...buildStatsRowProps(trackSummaryQuery.data)}
                      sportType={activity.sport_type}
                      subType={activity.sub_type}
                      {...summaryInteractions}
                    />
                  )
                }
              />
            )}
          </TrackSummary>
        )}
        <div ref={detail.mapContainerRef}>
          <TrackMap
            {...mapActivityProps}
            streams={streams ?? []}
            streamsLoading={streamsLoading}
            hoverIndex={hoverIndex}
            zoomRange={zoomRange}
            onMaximize={() => detail.setMapFullscreen(true)}
            stops={detail.stops}
            highlightedPois={detail.highlightedPois}
            highlightedPoiHoverKind={detail.highlightedPoiHoverKind}
            surfaceHighlight={surfaceHighlight.effective}
            surfaceRanges={trackSummaryQuery.data?.surface_ranges ?? null}
            highwayRanges={trackSummaryQuery.data?.highway_ranges ?? null}
            resampleSpacingM={trackSummaryQuery.data?.resample_spacing_m ?? null}
            scaleHighlight={scaleEffective}
            scaleRanges={scaleEffective ? (summary?.[`${scaleEffective}_ranges`] ?? null) : null}
            hasUnknownVf={(trackSummaryQuery.data?.vf_unknown_ranges?.length ?? 0) > 0}
            locationPin={detail.locationPin}
          />
        </div>
      </section>

      {/* Map fullscreen overlay */}
      {detail.mapFullscreen && streams && streams.length > 0 && (
        <MapFullscreen streams={streams} {...mapActivityProps} onClose={() => detail.setMapFullscreen(false)} />
      )}
    </>
  )
}

export function ActivityTrackPiP({
  activity,
  streams,
  hoverIndex,
  detail,
}: {
  activity: Activity
  streams: StreamPoint[] | undefined
  hoverIndex: number | null
  detail: Pick<TrackDetail, 'mapContainerRef' | 'mapInView'>
}) {
  const { mapContainerRef, mapInView } = detail
  return (
    <>
      {/* PiP map: shown when the main map is not visible */}
      {activity.has_gps && activity.sport_type !== 'multisport' && streams && (
        <PiPMap
          streams={streams}
          sportType={activity.sport_type}
          subType={activity.sub_type}
          hoverIndex={hoverIndex}
          visible={!mapInView}
          onClickScrollToMap={() => mapContainerRef.current?.scrollIntoView({ behavior: 'smooth', block: 'center' })}
        />
      )}
    </>
  )
}
