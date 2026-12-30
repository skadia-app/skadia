import { useEffect, useMemo, type RefObject } from 'react'
import type * as maplibregl from '@/lib/maplibre'
import type { CoordRange } from '@/api/routes'
import { surfaceGroupKey } from '@/lib/surfaceConstants'
import { rangeLine } from '@/lib/coordRanges'
import { RESAMPLE_SPACING_M } from '@/lib/trackSummaryConstants'
import { resampleStreamCoords } from '@/lib/resampleTrackCoords'
import { SAC_COLORS, MTB_COLORS, VF_COLORS, VF_UNKNOWN_COLOR } from '@/lib/scaleColors'

export type SurfaceHighlightKey = {
  kind: 'highway' | 'surface'
  key: string
  /** Raw OSM types that overflowed into the '__other__' bucket — used to union their ranges. */
  overflowRawTypes?: string[]
} | null

type ScaleKind = 'sac' | 'mtb' | 'vf'
type RangeGroups = Record<string, CoordRange[]> | null
type Coordinates = [number, number][]
type LineFeature = GeoJSON.Feature<GeoJSON.LineString>

const SURFACE_HIGHLIGHT_SOURCE_ID = 'activity-track-summary-surface-highlight-source'
const SCALE_HIGHLIGHT_SOURCE_ID = 'activity-scale-highlight-source'
const SCALE_LEVEL_COLORS: Record<ScaleKind, Record<string, string>> = {
  sac: SAC_COLORS,
  mtb: MTB_COLORS,
  vf: VF_COLORS,
}

const collection = (features: LineFeature[] = []): GeoJSON.FeatureCollection<GeoJSON.LineString> => ({
  type: 'FeatureCollection',
  features,
})

interface RangeOverlay {
  source: string
  halo: string
  line: string
  haloOpacity: number
  color: maplibregl.DataDrivenPropertyValueSpecification<string>
}

function ensureRangeOverlay(map: maplibregl.Map, overlay: RangeOverlay, before: string) {
  const { source, halo, line, haloOpacity, color } = overlay
  if (!map.getSource(source)) map.addSource(source, { type: 'geojson', data: collection() })
  const layout = { 'line-join': 'round', 'line-cap': 'round' } as const
  if (!map.getLayer(halo)) {
    map.addLayer(
      {
        id: halo,
        type: 'line',
        source,
        layout,
        paint: { 'line-color': '#ffffff', 'line-width': 9, 'line-opacity': haloOpacity },
      },
      before,
    )
  }
  if (!map.getLayer(line)) {
    map.addLayer(
      { id: line, type: 'line', source, layout, paint: { 'line-color': color, 'line-width': 5, 'line-opacity': 0.95 } },
      before,
    )
  }
}

/** Separate sources keep simultaneous surface and scale highlights independent, below the POI markers. */
export function ensureTrackRangeHighlightLayers(map: maplibregl.Map, before: string) {
  ensureRangeOverlay(
    map,
    {
      source: SURFACE_HIGHLIGHT_SOURCE_ID,
      halo: 'activity-track-summary-surface-highlight-halo',
      line: 'activity-track-summary-surface-highlight-line',
      haloOpacity: 0.7,
      color: '#FACC15',
    },
    before,
  )
  ensureRangeOverlay(
    map,
    {
      source: SCALE_HIGHLIGHT_SOURCE_ID,
      halo: 'activity-scale-highlight-halo',
      line: 'activity-scale-highlight-line',
      haloOpacity: 0.55,
      color: ['coalesce', ['get', 'color'], '#FACC15'],
    },
    before,
  )
}

function matchingRanges(
  highlight: NonNullable<SurfaceHighlightKey>,
  surfaceRanges: RangeGroups,
  highwayRanges: RangeGroups,
) {
  if (highlight.kind === 'highway') {
    if (highlight.key === '__other__' && highlight.overflowRawTypes) {
      return highlight.overflowRawTypes.flatMap(rawType => highwayRanges?.[rawType] ?? [])
    }
    return highwayRanges?.[highlight.key] ?? []
  }
  const groups = new Set(
    highlight.key === '__other__' && highlight.overflowRawTypes ? highlight.overflowRawTypes : [highlight.key],
  )
  return Object.entries(surfaceRanges ?? {}).flatMap(([rawType, ranges]) =>
    groups.has(surfaceGroupKey(rawType)) ? (ranges ?? []) : [],
  )
}

function appendRangeFeatures(
  features: LineFeature[],
  coords: Coordinates,
  ranges: CoordRange[],
  properties: Record<string, string>,
) {
  for (const range of ranges) {
    const coordinates = rangeLine(coords, range)
    if (coordinates) features.push({ type: 'Feature', properties, geometry: { type: 'LineString', coordinates } })
  }
}

function surfaceFeatures(
  coords: Coordinates,
  highlight: SurfaceHighlightKey,
  surfaceRanges: RangeGroups,
  highwayRanges: RangeGroups,
) {
  if (!highlight || coords.length < 2) return collection()
  const features: LineFeature[] = []
  appendRangeFeatures(features, coords, matchingRanges(highlight, surfaceRanges, highwayRanges), {
    kind: highlight.kind,
    key: highlight.key,
  })
  return collection(features)
}

function scaleFeatures(coords: Coordinates, scaleKind: ScaleKind | null, scaleRanges: RangeGroups) {
  if (!scaleKind || !scaleRanges || coords.length < 2) return collection()
  const colors = SCALE_LEVEL_COLORS[scaleKind]
  const features: LineFeature[] = []
  for (const [level, ranges] of Object.entries(scaleRanges)) {
    appendRangeFeatures(features, coords, ranges, {
      level,
      color: colors[level] ?? (scaleKind === 'vf' ? VF_UNKNOWN_COLOR : '#FACC15'),
    })
  }
  return collection(features)
}

interface RangeHighlights {
  mapRef: RefObject<maplibregl.Map | null>
  mapLoaded: boolean
  hasTrack: boolean
  styleVersion: number
  coordinates: Coordinates
  resampleSpacingM?: number | null
  surfaceHighlight: SurfaceHighlightKey
  surfaceRanges: RangeGroups
  highwayRanges: RangeGroups
  scaleHighlight: ScaleKind | null
  scaleRanges: RangeGroups
}

/** The ranges use the same resampled coordinate indices as the API; each overlay updates separately. */
export function useTrackRangeHighlights({
  mapRef,
  mapLoaded,
  hasTrack,
  styleVersion,
  coordinates,
  resampleSpacingM,
  surfaceHighlight,
  surfaceRanges,
  highwayRanges,
  scaleHighlight,
  scaleRanges,
}: RangeHighlights) {
  const resampledCoords = useMemo(
    () => resampleStreamCoords(coordinates, resampleSpacingM ?? RESAMPLE_SPACING_M),
    [coordinates, resampleSpacingM],
  )
  useEffect(() => {
    const map = mapRef.current
    if (!map || !mapLoaded || !hasTrack) return
    const source = map.getSource(SURFACE_HIGHLIGHT_SOURCE_ID) as maplibregl.GeoJSONSource | undefined
    source?.setData(surfaceFeatures(resampledCoords, surfaceHighlight, surfaceRanges, highwayRanges))
  }, [mapRef, mapLoaded, hasTrack, surfaceHighlight, surfaceRanges, highwayRanges, resampledCoords, styleVersion])

  useEffect(() => {
    const map = mapRef.current
    if (!map || !mapLoaded || !hasTrack) return
    const source = map.getSource(SCALE_HIGHLIGHT_SOURCE_ID) as maplibregl.GeoJSONSource | undefined
    source?.setData(scaleFeatures(resampledCoords, scaleHighlight, scaleRanges))
  }, [mapRef, mapLoaded, hasTrack, scaleHighlight, scaleRanges, resampledCoords, styleVersion])
}
