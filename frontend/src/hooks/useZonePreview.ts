import { useCallback, useEffect, useMemo, useRef, useState, type RefObject } from 'react'
import { useQuery } from '@tanstack/react-query'
import type * as maplibregl from '@/lib/maplibre'
import { listPrivacyZones, type PrivacyZone } from '@/api/privacy'
import { useHeatmapTiles } from '@/hooks/useHeatmapTiles'
import { DEFAULT_PRIVACY_ZONE_COLOR, safeCssColor } from '@/lib/cssColor'
import { HEATMAP_MAX_ZOOM, heatmapLineSize, loadHeatmapColor } from '@/lib/mapHeatmap'
import { crossesItself, privacyZoneShape } from '@/lib/privacyZoneShape'
import { leavesGap, type FailedTile, type TileErrorEvent } from '@/lib/tileRetry'
import { createZoneCutout, CUTOUT_LAYER } from '@/lib/zoneCutout'
import { useCurrentUserId } from '@/providers/UserProvider'

type Point = [number, number]

const TRIPS = 'zone-trips'
const OTHER_ZONES = 'zone-others'

function addTrips(map: maplibregl.Map, tileUrl: string) {
  if (!map.getSource(TRIPS)) map.addSource(TRIPS, { type: 'vector', tiles: [tileUrl], maxzoom: HEATMAP_MAX_ZOOM })
  if (map.getLayer(TRIPS)) return
  // All lines look alike: a single trip that stays visible must not be paler than a frequent route.
  const layer: maplibregl.LineLayerSpecification = {
    id: TRIPS,
    type: 'line',
    source: TRIPS,
    'source-layer': 'heatmap_lines',
    layout: { 'line-cap': 'round', 'line-join': 'round' },
    paint: { 'line-color': loadHeatmapColor(), 'line-width': heatmapLineSize(2.5) },
  }
  map.addLayer(layer, CUTOUT_LAYER)
}

function removeTrips(map: maplibregl.Map) {
  if (map.getLayer(TRIPS)) map.removeLayer(TRIPS)
  if (map.getSource(TRIPS)) map.removeSource(TRIPS)
}

function otherZoneFeatures(zones: PrivacyZone[]): GeoJSON.FeatureCollection {
  return {
    type: 'FeatureCollection',
    features: zones.map(zone => ({
      type: 'Feature',
      properties: { color: safeCssColor(zone.color, DEFAULT_PRIVACY_ZONE_COLOR) },
      geometry: privacyZoneShape(zone),
    })),
  }
}

function addOtherZones(map: maplibregl.Map, zones: PrivacyZone[]) {
  if (!map.getSource(OTHER_ZONES)) map.addSource(OTHER_ZONES, { type: 'geojson', data: otherZoneFeatures(zones) })
  if (map.getLayer(OTHER_ZONES)) return
  map.addLayer({
    id: OTHER_ZONES,
    type: 'line',
    source: OTHER_ZONES,
    paint: { 'line-color': ['get', 'color'], 'line-width': 1, 'line-opacity': 0.7 },
  })
}

/** Reports whether trips are still loading and whether some are missing on the map. */
function watchTrips(map: maplibregl.Map, report: (state: { loading?: boolean; incomplete?: boolean }) => void) {
  const failed = new Set<FailedTile>()
  const update = () => {
    if (!map.getSource(TRIPS)) return
    for (const tile of failed) if (!leavesGap(tile)) failed.delete(tile)
    report({ loading: !map.isSourceLoaded(TRIPS), incomplete: failed.size > 0 })
  }
  map.on('sourcedataloading', event => {
    if (event.sourceId === TRIPS) report({ loading: true })
  })
  map.on('sourcedata', event => {
    if (event.sourceId === TRIPS) update()
  })
  // A tile that is no longer needed ends without data, and a tile kept in memory loads without an event.
  map.on('sourcedataabort', event => {
    if (event.sourceId === TRIPS) update()
  })
  map.on('idle', update)
  map.on('error', event => {
    const { sourceId, tile } = event as TileErrorEvent
    if (sourceId !== TRIPS) return
    if (tile) failed.add(tile)
    report({ loading: !!map.getSource(TRIPS) && !map.isSourceLoaded(TRIPS), incomplete: true })
  })
}

/**
 * Shows the own trips in the editor of a private zone, without the parts that the active zones
 * hide from others. The edited zone counts with the shape it has on the map, not with its pin.
 */
export function useZonePreview(mapRef: RefObject<maplibregl.Map | null>, editedId: string | undefined) {
  const userId = useCurrentUserId()
  const [showTrips, setShowTrips] = useState(true)
  const { tileUrl, waiting } = useHeatmapTiles(userId, showTrips)
  const { data: zones, isError } = useQuery({ queryKey: ['privacy-zones'], queryFn: listPrivacyZones })
  const others = useMemo(() => (zones ?? []).filter(zone => zone.is_active && zone.id !== editedId), [zones, editedId])
  const [crossing, setCrossing] = useState(false)
  const [trips, setTrips] = useState({ loading: false, incomplete: false })

  const [cutout] = useState(createZoneCutout)
  const outline = useRef<readonly Point[]>([])
  const shown = useRef({ tileUrl, others })

  const otherRings = useMemo(() => others.map(zone => privacyZoneShape(zone).coordinates[0] as Point[]), [others])
  const hidingRings = useMemo(() => otherRings.filter(ring => !crossesItself(ring.slice(0, -1))), [otherRings])
  const otherRingsRef = useRef(hidingRings)

  const applyZones = useCallback(() => {
    const own = outline.current
    const crosses = crossesItself(own)
    setCrossing(crosses)
    cutout.setZones(own.length && !crosses ? [...otherRingsRef.current, [...own]] : otherRingsRef.current)
  }, [cutout])

  /** The corners of the edited zone, none while its outline is open. */
  const setOutline = useCallback(
    (corners: readonly Point[]) => {
      outline.current = corners
      applyZones()
    },
    [applyZones],
  )

  const attach = useCallback((map: maplibregl.Map) => {
    watchTrips(map, ({ loading, incomplete }) =>
      setTrips(state => {
        const next = { loading: loading ?? state.loading, incomplete: incomplete ?? state.incomplete }
        return next.loading === state.loading && next.incomplete === state.incomplete ? state : next
      }),
    )
  }, [])

  /** Adds everything below the edited zone; call it for each new style before its layers. */
  const restore = useCallback(
    (map: maplibregl.Map) => {
      // The gap is calculated for the flat map, whatever the style asks for.
      map.setProjection({ type: 'mercator' })
      map.setTerrain(null)
      cutout.addTo(map, { lines: TRIPS, above: OTHER_ZONES })
      if (shown.current.tileUrl) addTrips(map, shown.current.tileUrl)
      addOtherZones(map, shown.current.others)
    },
    [cutout],
  )

  useEffect(() => {
    shown.current.tileUrl = tileUrl
    setTrips({ loading: false, incomplete: false })
    const map = mapRef.current
    if (!map?.getLayer(CUTOUT_LAYER)) return
    removeTrips(map)
    if (tileUrl) addTrips(map, tileUrl)
  }, [mapRef, tileUrl])

  useEffect(() => {
    shown.current.others = others
    otherRingsRef.current = hidingRings
    applyZones()
    const source = mapRef.current?.getSource(OTHER_ZONES) as maplibregl.GeoJSONSource | undefined
    source?.setData(otherZoneFeatures(others))
  }, [mapRef, others, hidingRings, applyZones])

  return {
    attach,
    restore,
    setOutline,
    showTrips,
    setShowTrips,
    crossing,
    otherCrossing: hidingRings.length < otherRings.length,
    hasOthers: hidingRings.length > 0,
    zonesFailed: isError && !zones,
    tripsLoading: showTrips && (waiting || trips.loading),
    tripsIncomplete: showTrips && trips.incomplete,
  }
}
