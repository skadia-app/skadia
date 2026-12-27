import { canonicalUuid } from '@/lib/uuid'
import { ACTIVITY_DETAIL_FRESH_MS, matchesRecording, matchingGroup } from '@/lib/recordingLabels'
import { useCurrentUserId } from '@/providers/UserProvider'
import { useSportColor } from '@/lib/globalSportSettings'
import { useState, useRef, useEffect, useCallback, useMemo } from 'react'
import { useNavigate, useParams, Link } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import {
  fetchActivity,
  fetchActivityStreams,
  fetchActivitySensors,
  fetchActivityLaps,
  fetchActivitySplits,
  fetchActivityLengths,
  fetchActivityClimbPro,
  getZoneDistribution,
  fetchActivitySets,
  fetchActivityJumps,
  fetchActivityEvents,
  fetchDiveInfo,
  fetchChildActivities,
} from '@/api/activities'
import { fetchWorkout } from '@/api/workouts'
import { fetchRecordingGroup } from '@/api/recordingGroups'
import { getWeatherSettings } from '@/api/settings'
import { fetchTags } from '@/api/tags'
import ActivityLocationTagSection from '@/components/ActivityLocationTagSection'
import type { Activity, StreamPoint, ActivitySet, ActivityJump, ActivityEvent, Workout } from '@/api/types'
import ActivityCharts, { type ZoomRange, type SplitMarker } from '@/components/ActivityCharts'
import MapFullscreen from '@/components/MapFullscreen'
import { formatDuration } from '@/lib/utils'
import { useUnitFormatters } from '@/lib/useUnitFormatters'
import { getSegmentGroup, categoryForSport } from '@/lib/sportTaxonomy'
import { defaultSpeedMode } from '@/lib/sportFieldLabels'
import GeoTagsList from '@/components/GeoTagsList'
import ActivityPhotoSection from '@/components/ActivityPhotoSection'
import { uploadActivityPhoto } from '@/api/activityPhotos'
import LapTable from '@/components/LapTable'
import SplitTable from '@/components/SplitTable'
import SwimLengthTable from '@/components/SwimLengthTable'
import ClimbProChart from '@/components/ClimbProChart'
import ClimbsSection from '@/components/ClimbsSection'
import IntervalSection from '@/components/IntervalSection'
import StopsSection from '@/components/StopsSection'
import SurfacesSection from '@/components/SurfacesSection'
import EnrichmentStatusSection from '@/components/EnrichmentStatusSection'
import ActivitySegments from '@/components/ActivitySegments'
import DetectedLapsTable from '@/components/DetectedLapsTable'
import LiftSection from '@/components/LiftSection'
import LiftReviewModal from '@/components/lift/LiftReviewModal'
import { fetchGeoTags, fetchStops } from '@/api/enrichment'
import { apiFetch } from '@/lib/auth'
import { throwOnApiResponse } from '@/api/client'
import type { GeoTag, ActivityStop, LiftCandidate } from '@/api/types'
import { fetchActivityBestEfforts } from '@/api/bestEfforts'
import { useActivityTrackSummaries, useActivityTrackSummary } from '@/api/trackSummary'
import MultisportSection from '@/components/MultisportSection'
import { ActivityPartLoadError } from '@/components/activity/ActivityPartLoadError'
import { MultisportMap, type MultisportMapHandle } from '@/components/activity/MultisportMap'
import MultisportEnrichments from '@/components/activity/MultisportEnrichments'
import { PiPMap } from '@/components/activity/PiPMap'
import { ChartTabs } from '@/components/activity/ChartTabs'
import { RunningDynamicsStats } from '@/components/activity/RunningDynamicsStats'
import { DiveStats } from '@/components/activity/DiveStats'
import { DiveGasTable } from '@/components/activity/DiveGasTable'
import { StrengthSetsTable } from '@/components/activity/StrengthSetsTable'
import { WorkoutOverview } from '@/components/activity/WorkoutOverview'
import { BallSportStats } from '@/components/activity/BallSportStats'
import { JumpSection } from '@/components/activity/JumpSection'
import { RadarSummary } from '@/components/activity/RadarSummary'
import { RadarDensityChart } from '@/components/activity/RadarDensityChart'
import { SensorList } from '@/components/activity/SensorList'
import ActivityOverview from '@/components/activity/ActivityOverview'
import { CountingNote } from '@/components/activity/CountingNote'
import { DerivedValuesNote } from '@/components/activity/DerivedValuesNote'
import { useActivityValueCheck, useValueCheckSettle } from '@/hooks/useActivityValueCheck'
import TrackMap, {
  type HighlightedPoi,
  type HighlightedPoiHoverKind,
  type SurfaceHighlightKey,
} from '@/components/activity/TrackMap'
import {
  multisportSummitPois,
  type MultisportSummitPoi,
  resolveTrackSummaryPoiCoords,
  summitPoisFromTrackSummary,
} from '@/components/activity/highlightedPois'
import { useStickyHighlight } from '@/hooks/useStickyHighlight'
import type { HighlightKind } from '@/hooks/useStickyHighlight'
import ZoneDistributionChart from '@/components/activity/ZoneDistributionChart'
import RouteSimilarityCard from '@/components/analytics/RouteSimilarityCard'
import { HealthContextCards } from '@/components/activity/HealthContextCards'
import { RunningFormCard } from '@/components/RunningFormCard'
import { useToast } from '@/lib/toast'
import TrackSummary, { buildStatsRowProps } from '@/components/track-summary/TrackSummary'
import type { ScaleKind } from '@/components/track-summary/TrackSummary'
import StatsRow from '@/components/track-summary/StatsRow'
import { normalizeSportTuple } from '@/lib/sportTaxonomy'
import { useCapabilities } from '@/hooks/useCapabilities'
import { featureAvailable } from '@/lib/deploymentCapabilities'
import { fmtNumber } from '@/lib/format'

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

export function shouldRenderLiftSection(
  activity: Pick<Activity, 'lift_count' | 'lift_detection_osm_override' | 'lift_detection_heuristic_override'>,
  unreviewedCandidateCount: number,
): boolean {
  const detectionDisabledForActivity =
    activity.lift_detection_osm_override === false && activity.lift_detection_heuristic_override === false
  return (activity.lift_count ?? 0) > 0 || unreviewedCandidateCount > 0 || detectionDisabledForActivity
}

export default function ActivityDetailPage() {
  const sportColor = useSportColor()
  const { t } = useTranslation()
  const { formatDistance, formatElevation } = useUnitFormatters()
  // The address alone says which recording is shown, also after a switch between
  // the recordings of a group. A link to any of them works then.
  const activeActivityId = canonicalUuid(useParams<{ id: string }>().id!)
  const navigate = useNavigate()
  const [hoveredClimbRange, setHoveredClimbRange] = useState<{ startKm: number; endKm: number } | null>(null)
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  const { data: capabilities } = useCapabilities()
  const geoPOIAvailable = featureAvailable(capabilities, 'geo_poi_enrichment')
  const surfaceEnrichmentAvailable = featureAvailable(capabilities, 'surface_enrichment')
  const osmLiftSnapAvailable = featureAvailable(capabilities, 'osm_lift_snap')

  useEffect(() => {
    setHoveredClimbRange(null)
  }, [activeActivityId])

  const userId = useCurrentUserId()
  const { data: loadedActivity, isLoading } = useQuery({
    queryKey: ['activity', activeActivityId],
    queryFn: () => fetchActivity(activeActivityId!),
    enabled: !!activeActivityId,
    staleTime: ACTIVITY_DETAIL_FRESH_MS,
  })

  const activity = matchesRecording(loadedActivity, activeActivityId, userId) ? loadedActivity : undefined

  const { data: weatherPrefs } = useQuery({
    queryKey: ['weatherSettings'],
    queryFn: getWeatherSettings,
    staleTime: Infinity,
  })
  const weatherDisplayFields = weatherPrefs?.display_fields

  const { data: streams, isLoading: streamsLoading } = useQuery({
    queryKey: ['activity-streams', activeActivityId],
    queryFn: () => fetchActivityStreams(activeActivityId!),
    enabled: !!activeActivityId,
    staleTime: 5 * 60 * 1000,
  })

  const { data: sensors } = useQuery({
    queryKey: ['activity-sensors', activeActivityId],
    queryFn: () => fetchActivitySensors(activeActivityId!),
    enabled: !!activeActivityId,
  })

  const { data: zoneDistribution, isError: zonesError } = useQuery({
    queryKey: ['zone-distribution', activeActivityId],
    queryFn: () => getZoneDistribution(activeActivityId!),
    enabled: !!activeActivityId,
  })

  const { data: laps } = useQuery({
    queryKey: ['activity-laps', activeActivityId],
    queryFn: () => fetchActivityLaps(activeActivityId!),
    enabled: !!activeActivityId,
  })

  const { data: splitsData } = useQuery({
    queryKey: ['activity-splits', activeActivityId],
    queryFn: () => fetchActivitySplits(activeActivityId!),
    enabled: !!activeActivityId,
  })

  const { data: lengths } = useQuery({
    queryKey: ['activity-lengths', activeActivityId],
    queryFn: () => fetchActivityLengths(activeActivityId!),
    enabled: !!activeActivityId,
  })

  const { data: climbPro } = useQuery({
    queryKey: ['activity-climbpro', activeActivityId],
    queryFn: () => fetchActivityClimbPro(activeActivityId!),
    enabled: !!activeActivityId,
  })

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

  // Load child activities for multisport parent
  const { data: childActivities, isError: childrenError } = useQuery<Activity[]>({
    queryKey: ['activity-children', activeActivityId],
    queryFn: () => fetchChildActivities(activeActivityId!),
    enabled: !!activeActivityId && activity?.sport_type === 'multisport',
  })

  const { data: diveInfo, isError: diveError } = useQuery({
    queryKey: ['dive-info', activeActivityId],
    queryFn: () => fetchDiveInfo(activeActivityId!),
    enabled: !!activeActivityId && activity?.sport_type === 'diving',
    staleTime: Infinity,
  })

  // Lift candidates are needed for review modal trigger logic and for restoring
  // the review entry point after an activity-specific detection override.
  const { data: liftCandidates } = useQuery<LiftCandidate[]>({
    queryKey: ['lift-candidates', activeActivityId],
    queryFn: async () => {
      const data = await apiFetch(`/api/v1/activities/${activeActivityId}/lifts/candidates`).then(r => r.json())
      return Array.isArray(data) ? data : []
    },
    enabled: !!activeActivityId && !!activity,
  })

  const unreviewedLiftCandidateCount = (liftCandidates ?? []).filter(c => !c.confirmed && !c.rejected_by_user).length

  const [reviewModalOpen, setReviewModalOpen] = useState(false)

  // Auto-open bulk-review modal on first mount when there are unreviewed lift candidates.
  useEffect(() => {
    if (activity?.lifts_acknowledged_at == null && unreviewedLiftCandidateCount > 0 && !reviewModalOpen) {
      setReviewModalOpen(true)
    }
    // Re-evaluate only when activity identity or ack timestamp changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [activity?.id, activity?.lifts_acknowledged_at, unreviewedLiftCandidateCount])

  // Speed/Pace toggle — persisted per segment group
  const segGroup = activity ? getSegmentGroup(activity.sport_type) : 'generic'
  const speedStorageKey = `skadia-speed-format:${segGroup}`
  const [speedMode, setSpeedMode] = useState<'speed' | 'pace'>('speed')
  useEffect(() => {
    if (!activity) return
    const key = `skadia-speed-format:${getSegmentGroup(activity.sport_type)}`
    const stored = localStorage.getItem(key)
    if (stored === 'speed' || stored === 'pace') {
      setSpeedMode(stored)
    } else {
      setSpeedMode(defaultSpeedMode(activity.sport_type))
    }
  }, [activity?.id])
  const handleSpeedModeChange = (mode: 'speed' | 'pace') => {
    setSpeedMode(mode)
    localStorage.setItem(speedStorageKey, mode)
  }

  const [hoverIndex, setHoverIndex] = useState<number | null>(null)
  const [zoomRange, setZoomRange] = useState<ZoomRange | null>(null)
  const [mapFullscreen, setMapFullscreen] = useState(false)
  const [hoveredChildId, setHoveredChildId] = useState<string | null>(null)
  const [highlightedPoiHoverKind, setHighlightedPoiHoverKind] = useState<HighlightedPoiHoverKind | null>(null)

  // Coordinates hover/pin between the SurfacesSection bars and the TrackMap
  // line-highlight overlay. Parametrised over SurfaceHighlightKey so that
  // effective/sticky are already narrowed — no post-call filtering needed.
  const surfaceHighlightApi = useStickyHighlight<SurfaceHighlightKey>()
  const surfaceHighlightSticky = surfaceHighlightApi.sticky
  const surfaceHighlightEffective = surfaceHighlightApi.effective
  // SurfacesSection.onHighlight is typed as (h: HighlightKind) => void (wide union).
  // SurfacesSection only ever calls it with highway/surface values, so the cast is safe.
  const onSurfaceHighlight = surfaceHighlightApi.setHover as (h: HighlightKind) => void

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
  const multisportMapRef = useRef<MultisportMapHandle>(null)
  const mapContainerRef = useRef<HTMLDivElement>(null)
  const [mapInView, setMapInView] = useState(true)

  useEffect(() => {
    const el = mapContainerRef.current
    if (!el) return
    const obs = new IntersectionObserver(([entry]) => setMapInView(entry.isIntersecting), { threshold: 0.75 })
    obs.observe(el)
    return () => obs.disconnect()
  }, [activity?.id])

  // Per-activity module visibility (persisted in localStorage)
  const [hiddenModules, setHiddenModules] = useState<Set<string>>(() => {
    try {
      const raw = localStorage.getItem(`skadia-hidden-modules-${activeActivityId ?? ''}`)
      return raw ? new Set(JSON.parse(raw) as string[]) : new Set()
    } catch {
      return new Set()
    }
  })
  // Reload hidden modules when active activity changes
  useEffect(() => {
    try {
      const raw = localStorage.getItem(`skadia-hidden-modules-${activeActivityId ?? ''}`)
      setHiddenModules(raw ? new Set(JSON.parse(raw) as string[]) : new Set())
    } catch {
      setHiddenModules(new Set())
    }
  }, [activeActivityId])
  const toggleModule = (name: string) => {
    setHiddenModules(prev => {
      const next = new Set(prev)
      if (next.has(name)) next.delete(name)
      else next.add(name)
      try {
        localStorage.setItem(`skadia-hidden-modules-${activeActivityId ?? ''}`, JSON.stringify([...next]))
      } catch {
        /* ignore */
      }
      return next
    })
  }

  const effectiveHiddenModules = useMemo(() => {
    const next = new Set(hiddenModules)
    if (!geoPOIAvailable) {
      for (const name of ['summits', 'forests', 'water', 'settlements', 'borders', 'stops']) {
        next.add(name)
      }
    }
    if (!surfaceEnrichmentAvailable) {
      next.add('surfaces')
    }
    if (!osmLiftSnapAvailable) {
      next.add('lifts_osm')
    }
    return next
  }, [geoPOIAvailable, hiddenModules, osmLiftSnapAvailable, surfaceEnrichmentAvailable])

  // Drag & drop photo upload — page-level
  const [isDraggingPhotos, setIsDraggingPhotos] = useState(false)
  const dragCounter = useRef(0)

  const handleDragEnter = useCallback((e: DragEvent) => {
    if (!e.dataTransfer?.types.includes('Files')) return
    dragCounter.current += 1
    if (dragCounter.current === 1) setIsDraggingPhotos(true)
  }, [])

  const handleDragLeave = useCallback((_e: DragEvent) => {
    dragCounter.current -= 1
    if (dragCounter.current === 0) setIsDraggingPhotos(false)
  }, [])

  const handleDragOver = useCallback((e: DragEvent) => {
    e.preventDefault()
  }, [])

  // Capture phase: only resets overlay state — fires before stopPropagation() in child components (e.g. ImportHub FileDropZone)
  const handleDropCapture = useCallback((_e: DragEvent) => {
    dragCounter.current = 0
    setIsDraggingPhotos(false)
  }, [])

  // Bubble phase: handles actual upload — stopped by ImportHub's stopPropagation(), so no double-upload
  const handleDrop = useCallback(
    (e: DragEvent) => {
      e.preventDefault()
      if (!activeActivityId) return
      const files = e.dataTransfer?.files
      if (!files || files.length === 0) return
      const imageFiles = Array.from(files).filter(f => f.type.startsWith('image/'))
      if (imageFiles.length === 0) return
      Promise.allSettled(imageFiles.map(f => uploadActivityPhoto(activeActivityId, f))).then(results => {
        queryClient.invalidateQueries({ queryKey: ['activity-photos', activeActivityId] })
        const duplicates = results.filter(r => r.status === 'fulfilled' && r.value.status === 'duplicate').length
        if (duplicates > 0) {
          addToast({
            type: 'warning',
            title: t('activityPhotos.toasts.duplicatesTitle', { count: duplicates }),
            message: t('activityPhotos.toasts.duplicatesMessage'),
          })
        }
      })
    },
    [activeActivityId, queryClient, t],
  )

  useEffect(() => {
    window.addEventListener('dragenter', handleDragEnter)
    window.addEventListener('dragleave', handleDragLeave)
    window.addEventListener('dragover', handleDragOver)
    window.addEventListener('drop', handleDropCapture, true)
    window.addEventListener('drop', handleDrop)
    return () => {
      window.removeEventListener('dragenter', handleDragEnter)
      window.removeEventListener('dragleave', handleDragLeave)
      window.removeEventListener('dragover', handleDragOver)
      window.removeEventListener('drop', handleDropCapture, true)
      window.removeEventListener('drop', handleDrop)
    }
  }, [handleDragEnter, handleDragLeave, handleDragOver, handleDropCapture, handleDrop])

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
    if (!childStreams || !childActivities || childStreams.length === 0) return null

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

      if (i > 0 && merged.length > 0) {
        const prevSport = pairs[i - 1].child.sport_type
        const currSport = pairs[i].child.sport_type
        const elapsedMin = (new Date(childStream[0].time).getTime() - t0) / 60000
        const distKm = distanceOffset / 1000
        const label = `${getSportEmoji(prevSport)}→${getSportEmoji(currSport)}`
        splitMarkers.push({ elapsedMin, distanceKm: distKm, label })
      }

      for (const point of childStream) {
        const adjustedPoint: StreamPoint = { ...point }
        if (point.distance_m != null) {
          adjustedPoint.distance_m = point.distance_m + distanceOffset
        }
        merged.push(adjustedPoint)
      }

      const lastPoint = childStream[childStream.length - 1]
      if (lastPoint?.distance_m != null) {
        distanceOffset += lastPoint.distance_m
      }
    }

    return { merged, splitMarkers }
  }, [childStreams, childActivities])

  // Multisport hover handler — must be unconditional (Rules of Hooks)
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
      const coords = resolveTrackSummaryPoiCoords(item, gpsStreams)
      if (!coords) continue
      pois.push({
        id: `summary-water-${item.id}`,
        category: item.kind === 'still' ? 'still_water' : 'flowing_water',
        name: item.name,
        lat: coords.lat,
        lng: coords.lng,
        trackPos: item.track_pos,
        distM: item.dist_m,
        eleM: item.ele_m,
      })
    }
    for (const item of summary.settlements ?? []) {
      const coords = resolveTrackSummaryPoiCoords(item, gpsStreams)
      if (!coords) continue
      pois.push({
        id: `summary-settlement-${item.id}`,
        category: 'settlement',
        name: item.name,
        lat: coords.lat,
        lng: coords.lng,
        trackPos: item.track_pos,
        distM: item.dist_m,
        eleM: item.ele_m,
      })
    }

    return pois.sort((a, b) => (a.distM ?? Number.MAX_SAFE_INTEGER) - (b.distM ?? Number.MAX_SAFE_INTEGER))
  }, [activity?.sport_type, gpsStreams, trackSummaryQuery.data])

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

  const { data: sets } = useQuery<ActivitySet[]>({
    queryKey: ['activity-sets', activeActivityId],
    queryFn: () => fetchActivitySets(activeActivityId!),
    enabled: !!activity && ['strength_training', 'training'].includes(activity.sport_type),
  })

  const { data: workout } = useQuery<Workout>({
    queryKey: ['workout', activity?.workout_id],
    queryFn: () => fetchWorkout(activity!.workout_id!),
    enabled: !!activity?.workout_id,
  })

  const { data: jumps } = useQuery<ActivityJump[]>({
    queryKey: ['activity-jumps', activeActivityId],
    queryFn: () => fetchActivityJumps(activeActivityId!),
    enabled: !!activity && (activity.jump_count ?? 0) > 0,
  })

  const { data: events } = useQuery<ActivityEvent[]>({
    queryKey: ['activity-events', activeActivityId],
    queryFn: () => fetchActivityEvents(activeActivityId!),
    enabled: !!activity && activity.has_gps && getSegmentGroup(activity.sport_type) === 'bike',
  })

  const { data: loadedGroup } = useQuery({
    queryKey: ['recording-group', activity?.recording_group_id],
    queryFn: () => fetchRecordingGroup(activity!.recording_group_id!),
    enabled: !!activity?.recording_group_id,
    staleTime: 5 * 60 * 1000,
  })

  const recordingGroup = matchingGroup(activity, loadedGroup)

  // The value check lives in its own query (never read from the detail) and
  // is passed down; settle edges refresh everything computed from it.
  const valueCheck = useActivityValueCheck(activeActivityId)
  useValueCheckSettle(activeActivityId, valueCheck, {
    groupId: recordingGroup?.id,
    memberIds: recordingGroup?.members.map(m => m.activity_id),
    parentId: activity?.parent_id,
  })

  const { data: bestEffortsData, isError: bestEffortsError } = useQuery({
    queryKey: ['activity-best-efforts', activeActivityId],
    queryFn: () => fetchActivityBestEfforts(activeActivityId!),
    enabled: !!activeActivityId,
    staleTime: 5 * 60 * 1000,
  })

  // Prefetch sibling activities so tab switches are instant
  useEffect(() => {
    if (!recordingGroup?.members) return
    for (const member of recordingGroup.members) {
      if (member.activity_id === activeActivityId) continue
      queryClient.prefetchQuery({
        queryKey: ['activity', member.activity_id],
        queryFn: () => fetchActivity(member.activity_id),
        staleTime: ACTIVITY_DETAIL_FRESH_MS,
      })
      queryClient.prefetchQuery({
        queryKey: ['activity-streams', member.activity_id],
        queryFn: () => fetchActivityStreams(member.activity_id),
        staleTime: 5 * 60 * 1000,
      })
    }
  }, [recordingGroup, activeActivityId, queryClient])

  if (isLoading) {
    return <div className="flex items-center justify-center h-64 text-neutral-400">{t('activityDetail.loading')}</div>
  }

  if (!activity) {
    return (
      <div className="flex flex-col items-center justify-center h-64 gap-4">
        <span className="text-neutral-400">{t('activityDetail.notFound')}</span>
        <Link to="/activities" className="text-sm text-accent-DEFAULT hover:text-accent-600">
          {t('activityDetail.backToList')}
        </Link>
      </div>
    )
  }

  return (
    <div className="space-y-6">
      {/* Drag & drop overlay */}
      {isDraggingPhotos && (
        <div className="fixed inset-0 z-50 bg-black/40 backdrop-blur-sm flex items-center justify-center pointer-events-none">
          <div className="flex flex-col items-center gap-4 text-white">
            <svg
              xmlns="http://www.w3.org/2000/svg"
              className="h-16 w-16 opacity-90"
              fill="none"
              viewBox="0 0 24 24"
              stroke="currentColor"
              strokeWidth={1.5}
            >
              <path
                strokeLinecap="round"
                strokeLinejoin="round"
                d="M2.25 15.75l5.159-5.159a2.25 2.25 0 013.182 0l5.159 5.159m-1.5-1.5l1.409-1.409a2.25 2.25 0 013.182 0l2.909 2.909M3 21h18M3.75 3h16.5A.75.75 0 0121 3.75v13.5a.75.75 0 01-.75.75H3.75A.75.75 0 013 17.25V3.75A.75.75 0 013.75 3z"
              />
            </svg>
            <span className="text-2xl font-semibold tracking-wide">{t('activityDetail.dropPhotos')}</span>
          </div>
        </div>
      )}

      {/* Back link */}
      <div className="flex items-center gap-4 flex-wrap">
        <Link
          to="/activities"
          className="inline-flex items-center gap-1 text-sm text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-200 transition-colors"
        >
          <span>&#8592;</span> {t('activityDetail.allActivities')}
        </Link>
        {activity.parent_id && (
          <Link
            to={`/activities/${activity.parent_id}`}
            className="inline-flex items-center gap-1 text-sm text-accent-DEFAULT hover:text-accent-600 transition-colors"
          >
            <span>&#8599;</span> {t('activityDetail.multisportActivity')}
          </Link>
        )}
      </div>

      <ActivityOverview
        key={userId}
        activity={activity}
        streams={streams}
        recordingGroup={recordingGroup}
        valueCheck={valueCheck}
        activeActivityId={activeActivityId}
        onActiveActivityChange={nextId => {
          if (nextId !== activeActivityId) navigate(`/activities/${nextId}`, { replace: true })
        }}
        bestEfforts={bestEffortsData?.best_efforts ?? []}
        nearMisses={bestEffortsData?.near_misses ?? []}
        weatherDisplayFields={weatherDisplayFields}
      />

      <CountingNote activity={activity} />

      {bestEffortsError && <ActivityPartLoadError part="bestEfforts" />}

      {/* Description */}
      {activity.description && (
        <p className="text-sm text-neutral-600 dark:text-neutral-400 whitespace-pre-wrap leading-relaxed">
          {activity.description}
        </p>
      )}

      {/* Radar Threats */}
      <RadarSummary events={events} />

      {/* Radar Vehicle Density Chart — only when radar stream data is present */}
      {streams && streams.some(s => s.radar_vehicle_count != null) && <RadarDensityChart streams={streams} />}

      {activity.sport_type !== 'multisport' &&
        getSegmentGroup(activity.sport_type) === 'foot' &&
        activity.avg_vertical_oscillation_mm != null && <RunningDynamicsStats activity={activity} />}
      {activity.sport_type === 'diving' && diveError && <ActivityPartLoadError part="diving" />}
      {activity.sport_type === 'diving' && <DiveStats activity={activity} diveInfo={diveInfo} />}
      {activity.sport_type === 'diving' && diveInfo && diveInfo.gases.length > 0 && (
        <DiveGasTable gases={diveInfo.gases} />
      )}

      {/* Workout visualization */}
      {workout && <WorkoutOverview workout={workout} />}

      {/* Ball sports metrics */}
      {categoryForSport(activity.sport_type).key === 'game' && <BallSportStats activity={activity} />}

      {/* Health context from the night before (sleep, HRV, resting HR) */}
      <HealthContextCards activityId={activity.id} timezone={activity.timezone} />

      {/* Suunto-specific metrics: Peak EPOC + Recovery Time */}
      {(activity.suunto_peak_epoc != null || activity.suunto_recovery_time_h != null) && (
        <div className="flex flex-wrap gap-3">
          {activity.suunto_peak_epoc != null && (
            <div className="flex-1 min-w-0 rounded-lg border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 p-3 space-y-1">
              <div className="text-xs font-medium text-neutral-500 dark:text-neutral-400 uppercase tracking-wide">
                Peak EPOC
              </div>
              <div className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
                {fmtNumber(activity.suunto_peak_epoc, 1)}
              </div>
            </div>
          )}
          {activity.suunto_recovery_time_h != null && (
            <div className="flex-1 min-w-0 rounded-lg border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 p-3 space-y-1">
              <div className="text-xs font-medium text-neutral-500 dark:text-neutral-400 uppercase tracking-wide">
                {t('activityDetail.recoveryTime')}
              </div>
              <div className="text-base font-semibold text-neutral-900 dark:text-neutral-100">
                {Math.floor(activity.suunto_recovery_time_h)} h {Math.round((activity.suunto_recovery_time_h % 1) * 60)}{' '}
                min
              </div>
            </div>
          )}
        </div>
      )}

      {/* Running Form Card — Duty Factor, Vertical Ratio, GCT Asymmetry, Fatigue */}
      {normalizeSportTuple(activity.sport_type, activity.sub_type).sportType === 'running' &&
        (activity.running_form_tier ?? 0) >= 1 && <RunningFormCard activity={activity} />}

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

          {/* Aggregated totals */}
          <div className="grid grid-cols-3 gap-3">
            <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
              <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                {t('activityDetail.totalDuration')}
              </div>
              <div className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
                {formatDuration(activity.elapsed_time_s ?? 0)}
              </div>
            </div>
            <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
              <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                {t('activityDetail.totalDistance')}
              </div>
              <div className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
                {formatDistance(activity.distance_m)}
              </div>
            </div>
            {(activity.elevation_gain_m ?? 0) > 0 && (
              <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
                <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                  {t('activityDetail.elevationGain')}
                </div>
                <div className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
                  {formatElevation(activity.elevation_gain_m)}
                </div>
              </div>
            )}
          </div>

          {/* Discipline list + ungroup */}
          {childrenError && <ActivityPartLoadError part="children" />}
          {childActivities && childActivities.length > 0 && (
            <MultisportSectionWithUngroup children={childActivities} onHoverChild={setHoveredChildId} />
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

      {/* Extended metrics */}
      {(activity.variability_index != null ||
        activity.efficiency_factor != null ||
        activity.aerobic_decoupling != null ||
        activity.workout_rpe != null ||
        activity.workout_feel != null) && (
        <div className="grid grid-cols-2 sm:grid-cols-3 md:grid-cols-5 gap-3">
          {activity.variability_index != null && (
            <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
              <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                {t('activityDetail.variability')}
              </div>
              <div
                className="text-lg font-semibold text-neutral-900 dark:text-neutral-100"
                title={t('activityDetail.titles.variability')}
              >
                {fmtNumber(activity.variability_index, 2)}
              </div>
            </div>
          )}
          {activity.efficiency_factor != null && (
            <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
              <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                {t('activityDetail.efficiencyFactor')}
              </div>
              <div
                className="text-lg font-semibold text-neutral-900 dark:text-neutral-100"
                title={t('activityDetail.titles.efficiencyFactor')}
              >
                {fmtNumber(activity.efficiency_factor, 2)}
              </div>
            </div>
          )}
          {activity.aerobic_decoupling != null && (
            <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
              <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                {t('activityDetail.aerobicDecoupling')}
              </div>
              <div
                className="text-lg font-semibold text-neutral-900 dark:text-neutral-100"
                title={t('activityDetail.titles.aerobicDecoupling')}
              >
                {fmtNumber(activity.aerobic_decoupling, 1)}%
              </div>
            </div>
          )}
          {activity.workout_feel != null && (
            <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
              <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">{t('activityDetail.feel')}</div>
              <div
                className="text-lg font-semibold text-neutral-900 dark:text-neutral-100"
                title={t('activityDetail.titles.feel')}
              >
                {(['😫', '😕', '😐', '🙂', '😄'] as const)[activity.workout_feel] ?? activity.workout_feel}
              </div>
            </div>
          )}
          {activity.workout_rpe != null && (
            <div className="rounded-lg border border-neutral-200 dark:border-neutral-800 p-3">
              <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">{t('activityDetail.rpe')}</div>
              <div
                className={`text-lg font-semibold ${
                  activity.workout_rpe <= 3
                    ? 'text-green-600 dark:text-green-400'
                    : activity.workout_rpe <= 6
                      ? 'text-yellow-600 dark:text-yellow-400'
                      : activity.workout_rpe <= 8
                        ? 'text-orange-600 dark:text-orange-400'
                        : 'text-red-600 dark:text-red-400'
                }`}
                title={t('activityDetail.titles.rpe')}
              >
                {activity.workout_rpe}/10
              </div>
            </div>
          )}
        </div>
      )}

      {/* Geo tags (not for multisport parents; enrichments are shown above in the multisport section) */}
      {activity.sport_type !== 'multisport' && (
        <GeoTagsList activityId={activity.id} hiddenModules={effectiveHiddenModules} enabled={geoPOIAvailable} />
      )}

      {/* Location (only for indoor activities without GPS, not for multisport parents) */}
      {!activity.has_gps && activity.sport_type !== 'multisport' && (
        <ActivityLocationTagSection
          activityId={activity.id}
          currentTags={activity.tags ?? []}
          locationTags={locationTagsForActivity}
          locationLat={activity.location_lat}
          locationLng={activity.location_lng}
          onUpdate={() => {}}
        />
      )}

      {/* Track summary + ways/surfaces + map as a contiguous block (not for multisport) */}
      {activity.sport_type !== 'multisport' && (
        <section className="rounded-xl border border-neutral-200 dark:border-neutral-800 bg-white dark:bg-neutral-900 p-4 space-y-4">
          {trackSummaryEnabled && !trackSummaryQuery.isError && (
            <TrackSummary
              summary={trackSummaryQuery.data}
              sportType={activity.sport_type}
              subType={activity.sub_type}
              onSymbolHover={handleTrackSummarySymbolHover}
              onSymbolLeave={handleTrackSummarySymbolLeave}
              pinnedScale={scalePin}
              onScaleHover={handleScaleHover}
              onScalePin={handleScalePin}
              suppressPillsAtTop
            >
              {!effectiveHiddenModules.has('surfaces') && (
                <SurfacesSection
                  summary={trackSummaryQuery.data ?? null}
                  summaryLoading={trackSummaryQuery.isLoading}
                  activityId={activity.id}
                  onHighlight={onSurfaceHighlight}
                  pinnedType={surfaceHighlightSticky}
                  onPin={surfaceHighlightApi.handleClick}
                  streamsLoading={streamsLoading}
                  pills={
                    trackSummaryQuery.data && (
                      <StatsRow
                        {...buildStatsRowProps(trackSummaryQuery.data)}
                        sportType={activity.sport_type}
                        subType={activity.sub_type}
                        onSymbolHover={handleTrackSummarySymbolHover}
                        onSymbolLeave={handleTrackSummarySymbolLeave}
                        pinnedScale={scalePin}
                        onScaleHover={handleScaleHover}
                        onScalePin={handleScalePin}
                      />
                    )
                  }
                />
              )}
            </TrackSummary>
          )}
          <div ref={mapContainerRef}>
            <TrackMap
              activityId={activity.id}
              streams={streams ?? []}
              streamsLoading={streamsLoading}
              hoverIndex={hoverIndex}
              sportColor={sportColor(activity)}
              sportType={activity.sport_type}
              subType={activity.sub_type}
              fitSportId={activity.fit_sport_id}
              fitSubSportId={activity.fit_sub_sport_id}
              hasGps={activity.has_gps}
              hasHighRateTrack={Boolean(activity.has_high_rate_track)}
              zoomRange={zoomRange}
              onMaximize={() => setMapFullscreen(true)}
              geoTags={geoTags}
              stops={stops}
              highlightedPois={highlightedPois}
              highlightedPoiHoverKind={highlightedPoiHoverKind}
              surfaceHighlight={surfaceHighlightEffective}
              surfaceRanges={trackSummaryQuery.data?.surface_ranges ?? null}
              highwayRanges={trackSummaryQuery.data?.highway_ranges ?? null}
              resampleSpacingM={trackSummaryQuery.data?.resample_spacing_m ?? null}
              scaleHighlight={scaleEffective}
              scaleRanges={
                scaleEffective === 'sac'
                  ? (trackSummaryQuery.data?.sac_ranges ?? null)
                  : scaleEffective === 'mtb'
                    ? (trackSummaryQuery.data?.mtb_ranges ?? null)
                    : scaleEffective === 'vf'
                      ? (trackSummaryQuery.data?.vf_ranges ?? null)
                      : null
              }
              hasUnknownVf={(trackSummaryQuery.data?.vf_unknown_ranges?.length ?? 0) > 0}
              locationPin={
                assignedLocationTag && assignedLocationTag.lat != null && assignedLocationTag.lng != null
                  ? {
                      lat: assignedLocationTag.lat,
                      lng: assignedLocationTag.lng,
                      name: assignedLocationTag.name,
                      color: assignedLocationTag.color,
                    }
                  : undefined
              }
            />
          </div>
        </section>
      )}

      {/* Map fullscreen overlay */}
      {activity.sport_type !== 'multisport' && mapFullscreen && streams && streams.length > 0 && (
        <MapFullscreen
          streams={streams}
          sportColor={sportColor(activity)}
          sportType={activity.sport_type}
          subType={activity.sub_type}
          fitSportId={activity.fit_sport_id}
          fitSubSportId={activity.fit_sub_sport_id}
          hasGps={activity.has_gps}
          hasHighRateTrack={Boolean(activity.has_high_rate_track)}
          onClose={() => setMapFullscreen(false)}
          activityId={activity.id}
          geoTags={geoTags}
        />
      )}

      {/* Photos */}
      <ActivityPhotoSection activityId={activity.id} />

      {/* Charts */}
      {streams && streams.length > 0 && (
        <>
          <DerivedValuesNote variant="charts" valueCheck={valueCheck} />
          <ChartTabs streams={streams}>
            {activeTab => (
              <ActivityCharts
                streams={streams}
                onHover={setHoverIndex}
                onZoomChange={setZoomRange}
                sunriseAt={activity.sunrise_at}
                sunsetAt={activity.sunset_at}
                defaultXMode={!activity.has_gps ? 'time' : 'distance'}
                highlightRange={hoveredClimbRange}
                speedMode={speedMode}
                onSpeedModeChange={handleSpeedModeChange}
                sportType={activity.sport_type}
                activeTab={activeTab}
                gearEvents={events}
                activityId={activity.id}
              />
            )}
          </ChartTabs>
        </>
      )}

      {/* Strength training sets */}
      {sets && sets.length > 0 && <StrengthSetsTable sets={sets} />}

      {/* Jumps */}
      {(activity.jump_count ?? 0) > 0 && <JumpSection jumpCount={activity.jump_count!} jumps={jumps} />}

      {/* Laps */}
      {laps && laps.length > 0 && (
        <>
          <DerivedValuesNote variant="laps" valueCheck={valueCheck} />
          <LapTable laps={laps} sportType={activity.sport_type} speedMode={speedMode} />
        </>
      )}

      {/* Splits (climbing first) */}
      {splitsData && splitsData.splits.length > 0 && activity.sport_type === 'rock_climbing' && (
        <>
          <DerivedValuesNote variant="laps" valueCheck={valueCheck} />
          <SplitTable
            splits={splitsData.splits}
            summaries={splitsData.summaries ?? []}
            sportType="rock_climbing"
            subType={activity.sub_type ?? undefined}
            activityId={activity.id}
          />
        </>
      )}

      {/* Lengths */}
      {lengths && lengths.length > 0 && <SwimLengthTable lengths={lengths} />}

      {/* Splits (all others) */}
      {splitsData && splitsData.splits.length > 0 && activity.sport_type !== 'rock_climbing' && (
        <>
          <DerivedValuesNote variant="laps" valueCheck={valueCheck} />
          <SplitTable
            splits={splitsData.splits}
            summaries={splitsData.summaries ?? []}
            sportType={activity.sport_type}
            activityId={activity.id}
          />
        </>
      )}

      {/* ClimbPro */}
      {climbPro && climbPro.length > 0 && <ClimbProChart events={climbPro} />}

      {/* Climbs (only meaningful for GPS activities) */}
      {activity.has_gps && !hiddenModules.has('ascents') && (
        <ClimbsSection key={activity.id} activityId={activity.id} onClimbHover={setHoveredClimbRange} />
      )}

      {/* Interval training */}
      <IntervalSection activityId={activity.id} sportType={activity.sport_type} />

      {/* Lift rides */}
      {shouldRenderLiftSection(activity, unreviewedLiftCandidateCount) ? (
        <LiftSection
          activity={activity}
          onToggleExclude={async v => {
            await throwOnApiResponse(
              apiFetch(`/api/v1/activities/${activity.id}`, {
                method: 'PATCH',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ exclude_lift_subtraction: v }),
              }),
            )
            queryClient.invalidateQueries({ queryKey: ['activity', activity.id] })
          }}
          onOpenReview={() => setReviewModalOpen(true)}
        />
      ) : null}

      {/* Bulk lift-review modal — auto-opens when there are unreviewed lift candidates */}
      <LiftReviewModal
        open={reviewModalOpen}
        onClose={() => setReviewModalOpen(false)}
        activity={activity}
        candidates={liftCandidates ?? []}
        osmSnapAvailable={osmLiftSnapAvailable}
      />

      {/* Stops (not for multisport parents) */}
      {activity.sport_type !== 'multisport' && !effectiveHiddenModules.has('stops') && (
        <StopsSection activityId={activity.id} timezone={activity.timezone} />
      )}

      {/* Enrichment module status */}
      <EnrichmentStatusSection
        activityId={activity.id}
        enrichmentStatus={activity.enrichment_status}
        hiddenModules={effectiveHiddenModules}
        onToggleModule={toggleModule}
      />

      {/* Detected laps */}
      <DetectedLapsTable activityId={activity.id} sportType={activity.sport_type} />

      {/* Segments (only for GPS activities) */}
      {activity.has_gps && (
        <ActivitySegments activityId={activity.id} streams={streams} activitySportType={activity.sport_type} />
      )}

      {/* Similar routes (only for GPS activities) */}
      {activity.has_gps && <RouteSimilarityCard activityId={activity.id} />}

      {/* Zone distribution */}
      {zonesError && <ActivityPartLoadError part="zones" />}
      {zoneDistribution && (zoneDistribution.hr_zones.length > 0 || zoneDistribution.power_zones.length > 0) && (
        <ZoneDistributionChart distribution={zoneDistribution} />
      )}

      {/* Sensors */}
      {sensors && sensors.length > 0 && <SensorList sensors={sensors} />}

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
    </div>
  )
}

// ── MultisportSectionWithUngroup ──────────────────────────────────────────────
function MultisportSectionWithUngroup({
  children,
  onHoverChild,
}: {
  children: Activity[]
  onHoverChild?: (id: string | null) => void
}) {
  const { t } = useTranslation()
  return (
    <div className="space-y-2">
      <h3 className="text-sm font-medium text-neutral-500 dark:text-neutral-400">
        {t('activityDetail.multisportDisciplines')}
      </h3>
      <MultisportSection children={children} onHoverChild={onHoverChild} />
    </div>
  )
}
