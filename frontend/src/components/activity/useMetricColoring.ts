import { useSportColor } from '@/lib/globalSportSettings'
// frontend/src/components/activity/useMetricColoring.ts
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import * as maplibregl from '@/lib/maplibre'
import { useQuery } from '@tanstack/react-query'
import { useDebounce } from '@/lib/useDebounce'
import type { Activity, StreamPoint } from '@/api/types'
import type { ZoomRange } from '@/components/ActivityCharts'
import {
  resolveScale,
  downsampleUniform,
  buildSegmentFeatures,
  applyInsideFlag,
  buildLineColorExpression,
  haversineMeters,
  LINE_OPACITY_EXPRESSION,
  matchSportZones,
  type Metric,
  type Mode,
  type LngLatBoundsLike,
  type ScaleDefinition,
} from '@/lib/mapColorUtils'
import { fetchTrainingZones } from '@/api/trainingZones'
import { heatmapSettingsQuery } from '@/hooks/useHeatmapTiles'
import { HEATMAP_MAX_GAP_M } from '@/lib/mapHeatmap'
import { metricCoverage, motionProfileForSport, METRIC_AVAILABILITY_THRESHOLDS } from '@/lib/colorScaleRanges'
import { sportChartColor } from '@/lib/sportColors'
import { setActivityTrackData } from './activityTrackLayer'

const MAX_MAP_SEGMENTS = 2000
const MAX_MAP_SEGMENTS_MOBILE_FACTOR = 1.5
const VIEWPORT_RESAMPLE_DEBOUNCE_MS = 250
const VIEWPORT_BOUNDS_DECIMALS = 4
const VIEWPORT_MIN_RATIO_FOR_RESAMPLE = 0.8

/**
 * Splits a stream array into contiguous chunks at GPS teleport gaps — points
 * where two consecutive valid GPS samples are more than `thresholdM` apart.
 * Null-GPS samples stay attached to their surrounding chunk; only real
 * geographical jumps split. With `thresholdM <= 0` returns the input as a
 * single chunk (filter disabled).
 *
 * Exported for unit testing — see useMetricColoring.test.tsx.
 */
export function splitStreamsAtTeleports(streams: StreamPoint[], thresholdM: number): StreamPoint[][] {
  if (thresholdM <= 0 || streams.length < 2) return [streams]
  const chunks: StreamPoint[][] = []
  let chunk: StreamPoint[] = []
  let prev: { lat: number; lng: number } | null = null
  for (const s of streams) {
    if (s.lat == null || s.lng == null) {
      chunk.push(s)
      continue
    }
    if (prev != null) {
      const d = haversineMeters([prev.lng, prev.lat], [s.lng, s.lat])
      if (d > thresholdM) {
        if (chunk.length > 0) chunks.push(chunk)
        chunk = []
      }
    }
    chunk.push(s)
    prev = { lat: s.lat, lng: s.lng }
  }
  if (chunk.length > 0) chunks.push(chunk)
  return chunks
}

/**
 * Splits a `[lng, lat][]` coordinate array into contiguous chunks at GPS
 * teleport gaps (> `thresholdM`). Memoized independently from viewport bounds
 * so pan/zoom never re-runs the O(N) Haversine scan.
 */
export function splitCoordsAtTeleports(coordinates: [number, number][], thresholdM: number): [number, number][][] {
  if (coordinates.length < 2) return []
  const chunks: [number, number][][] = []
  let current: [number, number][] = [coordinates[0]]
  for (let i = 1; i < coordinates.length; i++) {
    const prev = coordinates[i - 1]
    const curr = coordinates[i]
    if (thresholdM > 0 && haversineMeters(prev, curr) > thresholdM) {
      if (current.length >= 2) chunks.push(current)
      current = [curr]
    } else {
      current.push(curr)
    }
  }
  if (current.length >= 2) chunks.push(current)
  return chunks
}

/**
 * Liang-Barsky segment vs. axis-aligned bounding-box intersection test.
 * Returns true if any point of segment `a -> b` lies inside or on `bounds`
 * (including segments whose endpoints both lie outside on opposite sides).
 */
function segmentIntersectsBounds(a: [number, number], b: [number, number], bounds: LngLatBoundsLike): boolean {
  const dx = b[0] - a[0]
  const dy = b[1] - a[1]
  let t0 = 0
  let t1 = 1

  const clip = (p: number, q: number): boolean => {
    if (p === 0) return q >= 0
    const r = q / p
    if (p < 0) {
      if (r > t1) return false
      if (r > t0) t0 = r
    } else {
      if (r < t0) return false
      if (r < t1) t1 = r
    }
    return true
  }

  return (
    clip(-dx, a[0] - bounds.west) &&
    clip(dx, bounds.east - a[0]) &&
    clip(-dy, a[1] - bounds.south) &&
    clip(dy, bounds.north - a[1])
  )
}

function buildHighRateSportFeaturesFromChunks(
  chunks: [number, number][][],
  effectiveBounds: LngLatBoundsLike | undefined,
): GeoJSON.Feature[] {
  // Skip viewport culling across antimeridian / world-wrapped bounds where
  // axis-aligned [west, east] clipping would discard valid track segments.
  const clipBounds =
    effectiveBounds &&
    effectiveBounds.west <= effectiveBounds.east &&
    effectiveBounds.west >= -180 &&
    effectiveBounds.east <= 180
      ? effectiveBounds
      : undefined
  const features: GeoJSON.Feature[] = []
  for (const chunk of chunks) {
    if (chunk.length < 2) continue
    if (!clipBounds) {
      features.push({
        type: 'Feature',
        properties: { inside: true },
        geometry: { type: 'LineString', coordinates: chunk },
      })
      continue
    }

    let seg: [number, number][] = []
    for (let i = 1; i < chunk.length; i++) {
      const a = chunk[i - 1]
      const b = chunk[i]
      if (segmentIntersectsBounds(a, b, clipBounds)) {
        if (seg.length === 0) seg.push(a)
        seg.push(b)
      } else if (seg.length >= 2) {
        features.push({
          type: 'Feature',
          properties: { inside: true },
          geometry: { type: 'LineString', coordinates: seg },
        })
        seg = []
      }
    }
    if (seg.length >= 2) {
      features.push({
        type: 'Feature',
        properties: { inside: true },
        geometry: { type: 'LineString', coordinates: seg },
      })
    }
  }
  return features
}

/**
 * Builds GeoJSON LineString feature(s) from high-rate `[lng, lat]` track
 * coordinates for `'sport'` mode when no chart zoom range is active.
 * Splits at GPS teleport gaps (`thresholdM > 0`) and clips by segment-vs-AABB
 * intersection against `effectiveBounds` when zoomed into a sub-region.
 *
 * Exported for unit testing — see useMetricColoring.test.tsx.
 */
export function buildHighRateSportFeatures(
  coordinates: [number, number][],
  teleportThresholdM: number,
  effectiveBounds: LngLatBoundsLike | undefined,
): GeoJSON.Feature[] {
  const chunks = splitCoordsAtTeleports(coordinates, teleportThresholdM)
  return buildHighRateSportFeaturesFromChunks(chunks, effectiveBounds)
}

export interface UseMetricColoringArgs {
  streams: StreamPoint[]
  activity: Pick<Activity, 'sport_type' | 'sub_type' | 'fit_sport_id' | 'fit_sub_sport_id'>
  hasGps: boolean
  zoomRange: ZoomRange | null
  map: maplibregl.Map | null
  /**
   * Optional high-rate track coordinates ([lng, lat][]) from `/activities/{id}/track`.
   * Rendered directly in `'sport'` mode when `zoomRange == null`; telemetry
   * metrics and chart-brushed zoom ranges fall back seamlessly to 1 Hz `streams`.
   */
  highRateCoordinates?: [number, number][] | null
  /**
   * Optional token that changes whenever the map's style is reloaded
   * (e.g. user switches base style tabs). When this value changes the
   * hook re-applies its FeatureCollection and paint expressions, since
   * `map.setStyle()` wipes all user-added sources/layers.
   * Callers that never change style can omit this.
   */
  styleVersion?: number
}

export interface UseMetricColoringResult {
  metric: Metric
  setMetric: (m: Metric) => void
  scale: ScaleDefinition | null
  programmaticFit: (bounds: maplibregl.LngLatBounds) => void

  // Phase B additions:
  modeByMetric: Partial<Record<Metric, Mode>>
  setMode: (metric: Metric, mode: Mode) => void
  zonesAvailable: (metric: Metric) => boolean
  effectiveMode: Mode // resolved mode after zones-availability fallback (N9)
}

export function resolveEffectiveTrackBounds(
  streams: StreamPoint[],
  viewportBounds: LngLatBoundsLike | undefined,
  zoomRange: ZoomRange | null,
): LngLatBoundsLike | undefined {
  if (zoomRange) return undefined
  if (!viewportBounds || streams.length === 0) return undefined

  let minLat = Infinity,
    maxLat = -Infinity,
    minLng = Infinity,
    maxLng = -Infinity
  for (const s of streams) {
    if (s.lat == null || s.lng == null) continue
    if (s.lat < minLat) minLat = s.lat
    if (s.lat > maxLat) maxLat = s.lat
    if (s.lng < minLng) minLng = s.lng
    if (s.lng > maxLng) maxLng = s.lng
  }
  if (!Number.isFinite(minLat)) return undefined

  const fullArea = (maxLat - minLat) * (maxLng - minLng)
  const viewArea = (viewportBounds.north - viewportBounds.south) * (viewportBounds.east - viewportBounds.west)
  if (fullArea <= 0 || viewArea / fullArea >= VIEWPORT_MIN_RATIO_FOR_RESAMPLE) return undefined
  return viewportBounds
}

export function useMetricColoring(args: UseMetricColoringArgs): UseMetricColoringResult {
  const sportColor = useSportColor()
  const { streams, activity, hasGps, zoomRange, map, highRateCoordinates, styleVersion } = args

  const [metric, setMetric] = useState<Metric>('sport')
  const [modeByMetric, setModeByMetric] = useState<Partial<Record<Metric, Mode>>>({})

  // Track window width for viewport-adaptive segment budget. Debounced to avoid thrashing on resize.
  const [windowWidth, setWindowWidth] = useState(() => (typeof window !== 'undefined' ? window.innerWidth : 1920))
  useEffect(() => {
    if (typeof window === 'undefined') return
    let timer: number | null = null
    const onResize = () => {
      if (timer != null) window.clearTimeout(timer)
      timer = window.setTimeout(() => setWindowWidth(window.innerWidth), 200)
    }
    window.addEventListener('resize', onResize)
    return () => {
      window.removeEventListener('resize', onResize)
      if (timer != null) window.clearTimeout(timer)
    }
  }, [])

  const maxSegments = useMemo(
    () => Math.min(MAX_MAP_SEGMENTS, Math.round(windowWidth * MAX_MAP_SEGMENTS_MOBILE_FACTOR)),
    [windowWidth],
  )

  // Ref to read current metric inside the auto-reset effect without stale closure.
  const metricRef = useRef(metric)
  // Retry budget for applyPaintAndData when the 'track' source isn't yet registered.
  const retriesRef = useRef(0)
  useEffect(() => {
    metricRef.current = metric
  }, [metric])

  /**
   * Auto-reset metric to 'sport' when:
   *   - activity changes (different streams, different availabilities)
   *   - current metric's data is not available in the new streams (per-metric threshold)
   * Prevents sticky metric across activities with different sensor coverage.
   */
  useEffect(() => {
    const current = metricRef.current
    if (current === 'sport') return
    const fieldForMetric: Partial<Record<Metric, keyof StreamPoint>> = {
      hr: 'heart_rate',
      speed: 'speed_ms',
      pace: 'speed_ms',
      altitude: 'altitude_m',
      cadence: 'cadence',
      power: 'power_w',
      temperature: 'temperature_c',
    }
    const thresholdForMetric: Partial<Record<Metric, number>> = {
      hr: METRIC_AVAILABILITY_THRESHOLDS.hr,
      speed: METRIC_AVAILABILITY_THRESHOLDS.speed,
      pace: METRIC_AVAILABILITY_THRESHOLDS.speed, // pace = speed coverage
      altitude: METRIC_AVAILABILITY_THRESHOLDS.altitude,
      cadence: METRIC_AVAILABILITY_THRESHOLDS.cadence,
      power: METRIC_AVAILABILITY_THRESHOLDS.power,
      temperature: METRIC_AVAILABILITY_THRESHOLDS.temperature,
    }
    const field = fieldForMetric[current]
    const threshold = thresholdForMetric[current] ?? 0.3
    if (!field) return
    if (metricCoverage(streams, field) < threshold) setMetric('sport')
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [streams, activity.sport_type, activity.sub_type, activity.fit_sport_id])

  // Reset mode overrides when activity changes — prevents 'linear' from a
  // previous activity bleeding into an activity with configured zones.
  useEffect(() => {
    setModeByMetric({})
  }, [activity.sport_type, activity.sub_type, activity.fit_sport_id, activity.fit_sub_sport_id])

  const { data: zonesData } = useQuery({
    queryKey: ['training-zones'],
    queryFn: fetchTrainingZones,
    staleTime: 1000 * 60 * 10,
  })

  const { data: heatmapSettings } = useQuery({ ...heatmapSettingsQuery, staleTime: 60_000 })

  const teleportThresholdM = heatmapSettings?.teleport_filter_activity
    ? (heatmapSettings.teleport_threshold_m ?? HEATMAP_MAX_GAP_M)
    : 0

  // IMPORTANT: depend on scalar activity fields, not the activity object itself.
  // TrackMap builds { sport_type, fit_sport_id } as a fresh object on every render.
  const sportZones = useMemo(() => {
    if (!zonesData) return null
    return matchSportZones(activity, zonesData.sports)
  }, [zonesData, activity.sport_type, activity.sub_type, activity.fit_sport_id, activity.fit_sub_sport_id])

  const zonesAvailable = useCallback(
    (m: Metric): boolean => {
      if (!sportZones) return false
      if (m === 'hr') return sportZones.zones.hr != null && (sportZones.zones.hr.zone_highs?.length ?? 0) > 0
      if (m === 'power') return sportZones.zones.power != null && (sportZones.zones.power.zone_highs?.length ?? 0) > 0
      if (m === 'speed') return sportZones.zones.speed != null && (sportZones.zones.speed.zone_highs?.length ?? 0) > 0
      return false
    },
    [sportZones],
  )

  const setMode = useCallback((m: Metric, mode: Mode) => {
    setModeByMetric(prev => ({ ...prev, [m]: mode }))
  }, [])

  const effectiveMode: Mode = useMemo(() => {
    if (metric === 'hr' || metric === 'power' || metric === 'speed') {
      const explicit = modeByMetric[metric]
      if (explicit) return explicit
      return zonesAvailable(metric) ? 'zones' : 'linear'
    }
    return 'linear'
  }, [metric, modeByMetric, zonesAvailable])

  const motionProfile = useMemo(() => {
    return motionProfileForSport(activity.sport_type, activity.sub_type)
  }, [activity.sport_type, activity.sub_type])

  // Scale computed on FULL streams (not visible subset) — see spec §Scale-auf-Full-Streams
  const scale = useMemo<ScaleDefinition | null>(() => {
    if (!hasGps) return null
    return resolveScale(metric, motionProfile, streams, sportZones, effectiveMode, {
      sportColor: sportColor(activity.sport_type, sportChartColor(activity.sport_type)),
    })
  }, [metric, motionProfile, streams, sportZones, effectiveMode, activity.sport_type, hasGps, sportColor])

  // Viewport bounds tracking
  const [viewportBoundsKey, setViewportBoundsKey] = useState<string | null>(null)
  // R4: ID-based tracking Set replaces a plain counter — parallel fits no longer multiplex
  // a single moveend into all decrement closures; each fit resolves independently.
  const pendingFitIdsRef = useRef<Set<number>>(new Set())
  const nextFitIdRef = useRef(0)

  const handleMoveEndRaw = useCallback(() => {
    if (!map) return
    if (pendingFitIdsRef.current.size > 0) return
    const b = map.getBounds()
    const key = [b.getWest(), b.getSouth(), b.getEast(), b.getNorth()]
      .map(v => v.toFixed(VIEWPORT_BOUNDS_DECIMALS))
      .join(',')
    setViewportBoundsKey(key)
  }, [map])

  const debouncedBoundsKey = useDebounce(viewportBoundsKey, VIEWPORT_RESAMPLE_DEBOUNCE_MS)

  // Register moveend listener with proper cleanup; reset tracking set on map identity change
  useEffect(() => {
    if (!map) return
    map.on('moveend', handleMoveEndRaw)
    return () => {
      map.off('moveend', handleMoveEndRaw)
      // If the map identity changes (re-mount, style switch), pending programmaticFit
      // callbacks would be lost — clear set to avoid permanent skip-state.
      pendingFitIdsRef.current.clear()
      nextFitIdRef.current = 0
    }
  }, [map, handleMoveEndRaw])

  // Parse viewportBoundsKey back into LngLatBoundsLike
  const viewportBounds = useMemo<LngLatBoundsLike | undefined>(() => {
    if (!debouncedBoundsKey) return undefined
    const [west, south, east, north] = debouncedBoundsKey.split(',').map(Number)
    return { west, south, east, north }
  }, [debouncedBoundsKey])

  // Decide whether to apply viewport filter (only if viewport is significantly smaller than full track)
  const effectiveBounds = useMemo<LngLatBoundsLike | undefined>(() => {
    return resolveEffectiveTrackBounds(streams, viewportBounds, zoomRange)
  }, [viewportBounds, streams, zoomRange])

  // Teleport-gap handling: splits the full GPS stream at points where two
  // consecutive valid GPS samples are >teleportThresholdM apart. This is the
  // correct semantic level for the user's `teleport_threshold_m` setting
  // (typically tens to a few hundred metres — appropriate for raw GPS jumps,
  // but far too small for downsampled segments).
  //
  // Memoised on [streams, teleportThresholdM] only — does NOT re-run on
  // viewport changes, so map pan/resize doesn't pay for the O(N) haversine
  // scan repeatedly.
  const streamChunks = useMemo(
    () => splitStreamsAtTeleports(streams, teleportThresholdM),
    [streams, teleportThresholdM],
  )

  // Memoize high-rate teleport splitting independently of viewport bounds so
  // pan/zoom never re-runs the O(N) Haversine scan over 25k+ vertices.
  const highRateChunks = useMemo(
    () =>
      highRateCoordinates && highRateCoordinates.length >= 2
        ? splitCoordsAtTeleports(highRateCoordinates, teleportThresholdM)
        : [],
    [highRateCoordinates, teleportThresholdM],
  )

  // Downsample + build features per chunk — aggregation mode matches scale type.
  // In 'sport' mode without a chart zoomRange, render high-rate track geometry
  // directly when available; metric views and zoom ranges stay on 1 Hz streams.
  const features = useMemo(() => {
    if (!scale) return []
    if (metric === 'sport' && zoomRange == null && highRateChunks.length > 0) {
      return buildHighRateSportFeaturesFromChunks(highRateChunks, effectiveBounds)
    }
    const zoneHighs = scale.type === 'zones' ? scale.zoneHighs : undefined
    const aggMode: Mode = scale.type === 'zones' ? 'zones' : 'linear'
    const out: GeoJSON.Feature[] = []
    for (const chunk of streamChunks) {
      if (chunk.length < 2) continue
      const ds = downsampleUniform(chunk, metric, maxSegments, effectiveBounds, aggMode, zoneHighs)
      out.push(...buildSegmentFeatures(ds, metric, scale))
    }
    return out
  }, [streamChunks, highRateChunks, metric, zoomRange, maxSegments, effectiveBounds, scale])

  const featuresWithInside = useMemo(() => applyInsideFlag(features, zoomRange), [features, zoomRange])

  const colorExpression = useMemo(() => (scale ? buildLineColorExpression(scale) : '#9ca3af'), [scale])

  // Apply to map
  useEffect(() => {
    if (!map || !hasGps) return
    let cancelled = false
    // Fresh retry budget for each new trigger (featuresWithInside / colorExpression / styleVersion).
    // Without this reset a previously exhausted counter would block legitimate future updates.
    retriesRef.current = 0
    applyPaintAndData()

    function applyPaintAndData() {
      if (cancelled || !map) return
      const src = map.getSource('track') as maplibregl.GeoJSONSource | undefined
      if (!src) {
        // Source/Layer not yet registered by the parent map component — retry on idle, bounded.
        // Typical: after setStyle() the source is re-added in 'style.load'; our effect fires via
        // styleVersion before the source is present; next idle catches it.
        // NOTE: do not gate on map.isStyleLoaded() here — 'load' only fires ONCE per map instance,
        // so a once('load') fallback would silently stop working after the first style switch.
        if (retriesRef.current >= 3) return
        retriesRef.current += 1
        map.once('idle', applyPaintAndData)
        return
      }
      // Source available — reset counter so future scale/features updates start fresh.
      retriesRef.current = 0
      void setActivityTrackData(src, featuresWithInside)
      if (map.getLayer('track-line')) {
        map.setPaintProperty(
          'track-line',
          'line-color',
          colorExpression as maplibregl.DataDrivenPropertyValueSpecification<string>,
        )
        map.setPaintProperty(
          'track-line',
          'line-opacity',
          LINE_OPACITY_EXPRESSION as unknown as maplibregl.DataDrivenPropertyValueSpecification<number>,
        )
      }
    }

    return () => {
      cancelled = true
      map.off('idle', applyPaintAndData)
    }
  }, [map, hasGps, featuresWithInside, colorExpression, styleVersion])

  // Heading arrows visibility toggle — also handles late layer registration.
  // R3: cancel flag + explicit off() prevent listener accumulation on metric-change spam.
  useEffect(() => {
    if (!map) return
    let cancelled = false
    const apply = () => {
      if (cancelled || !map.getLayer('heading-arrows')) return
      map.setLayoutProperty('heading-arrows', 'visibility', metric === 'sport' ? 'visible' : 'none')
    }
    if (map.isStyleLoaded()) {
      apply()
    } else {
      map.once('load', apply)
    }
    // Also re-apply if layer is added late
    map.once('idle', apply)
    return () => {
      cancelled = true
      map.off('load', apply)
      map.off('idle', apply)
    }
  }, [map, metric])

  // programmaticFit helper — R4: ID-based tracking so parallel fits each resolve independently.
  // The old counter approach had a multiplexing bug: parallel fitBounds calls shared a single
  // once('moveend') decrement, so the first moveend would fire all closures at once.
  const programmaticFit = useCallback(
    (bounds: maplibregl.LngLatBounds) => {
      if (!map) return
      const id = ++nextFitIdRef.current
      pendingFitIdsRef.current.add(id)
      let resolved = false
      const resolve = () => {
        if (resolved) return
        resolved = true
        pendingFitIdsRef.current.delete(id)
        map.off('moveend', onMoveEnd)
        window.clearTimeout(fallback)
      }
      const onMoveEnd = resolve
      // Fallback in case fitBounds emits no moveend (duration=0 or bounds already match):
      const fallback = window.setTimeout(resolve, 900) // duration 600 + 300 margin
      map.once('moveend', onMoveEnd)
      map.fitBounds(bounds, { padding: 50, maxZoom: 18, duration: 600 })
    },
    [map],
  )

  return { metric, setMetric, scale, programmaticFit, modeByMetric, setMode, zonesAvailable, effectiveMode }
}
