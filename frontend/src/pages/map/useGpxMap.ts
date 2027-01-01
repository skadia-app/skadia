import { useCallback, useLayoutEffect, useMemo, useRef, type RefObject } from 'react'
import { useMediaQuery } from '@/hooks/useMediaQuery'
import type { RoutePlannerMapHandle } from '@/components/route-planner/RoutePlannerMap'
import { positionAtDistance } from '@/hooks/routePlanner/routeLine'
import { drawingBounds, pickMaxZoomForBounds } from '@/lib/geoUtils'
import { gpxDrawing, gpxPatterns } from '@/lib/gpx/drawing'
import type { GpxSelection } from '@/lib/gpx/selection'
import type { MapArea } from '@/lib/mapLayerArea'
import { holdCamera } from '@/lib/mapCamera'
import type { Map as MapLibreMap, GeoJSONSource } from '@/lib/maplibre'
import { enforceRouteLayersOnTop, GPX_LAYERS } from '@/lib/mapRouteLayers'

const source = 'gpx-preview'
type Drawing = ReturnType<typeof gpxDrawing>

function features(drawing: Drawing, selection: GpxSelection): GeoJSON.FeatureCollection {
  const features: GeoJSON.Feature[] = []
  for (const { id, coordinates, color, pattern } of drawing.lines) {
    if (!selection.visible.has(id)) continue
    features.push({
      type: 'Feature',
      properties: { color, pattern, focus: id === selection.focused ? 1 : 0 },
      geometry: { type: 'LineString', coordinates },
    })
  }
  if (selection.showWaypoints) {
    for (const { coordinates, name } of drawing.waypoints) {
      features.push({ type: 'Feature', properties: { name }, geometry: { type: 'Point', coordinates } })
    }
  }
  return { type: 'FeatureCollection', features }
}

function addLayers(map: MapLibreMap) {
  const [halo, courses, points, labels] = GPX_LAYERS
  map.addSource(source, { type: 'geojson', data: { type: 'FeatureCollection', features: [] }, tolerance: 0 })
  map.addLayer({
    id: halo,
    type: 'line',
    source,
    filter: ['==', ['geometry-type'], 'LineString'],
    layout: { 'line-join': 'round' },
    paint: { 'line-color': '#ffffff', 'line-width': ['+', 5, ['*', 2, ['get', 'focus']]], 'line-opacity': 0.8 },
  })
  map.addLayer({
    id: courses,
    type: 'line',
    source,
    filter: ['==', ['geometry-type'], 'LineString'],
    layout: { 'line-join': 'round', 'line-sort-key': ['get', 'focus'] },
    paint: {
      'line-color': ['get', 'color'],
      'line-width': ['+', 3, ['*', 2, ['get', 'focus']]],
      'line-dasharray': [
        'match',
        ['get', 'pattern'],
        1,
        ['literal', gpxPatterns[1]],
        2,
        ['literal', gpxPatterns[2]],
        ['literal', gpxPatterns[0]],
      ],
    },
  })
  map.addLayer({
    id: points,
    type: 'circle',
    source,
    filter: ['==', ['geometry-type'], 'Point'],
    paint: {
      'circle-radius': 5,
      'circle-color': '#262626',
      'circle-stroke-width': 2,
      'circle-stroke-color': '#ffffff',
    },
  })
  map.addLayer({
    id: labels,
    type: 'symbol',
    source,
    filter: ['==', ['geometry-type'], 'Point'],
    layout: {
      'text-field': ['get', 'name'],
      'text-font': ['Noto Sans Regular'],
      'text-size': 12,
      'text-offset': [0, 0.8],
      'text-anchor': 'top',
    },
    paint: { 'text-color': '#262626', 'text-halo-color': '#ffffff', 'text-halo-width': 2 },
  })
  enforceRouteLayersOnTop(map)
}

// The preview takes real layout space. Resize before measuring, since the
// map's own ResizeObserver runs only after layout effects.
function fitDrawing(map: MapLibreMap, bounds: MapArea) {
  map.resize()
  const { width, height } = map.getCanvas().getBoundingClientRect()
  const [west, south, east, north] = bounds
  map.fitBounds(bounds, {
    animate: false,
    padding: {
      left: Math.min(60, Math.floor(width / 4)),
      right: Math.min(32, Math.floor(width / 5)),
      top: Math.min(32, Math.floor(height / 5)),
      bottom: Math.min(width < 600 ? 112 : 80, Math.floor(height / 3)),
    },
    maxZoom: pickMaxZoomForBounds(south, west, north, east),
  })
}

export function useGpxMap(
  map: MapLibreMap | null,
  styleVersion: number,
  selection: GpxSelection | null,
  open: boolean,
  handle: RefObject<RoutePlannerMapHandle | null>,
) {
  const preview = selection?.preview
  const drawing = useMemo(() => (preview ? gpxDrawing(preview) : null), [preview])
  const fitted = useRef<Drawing | null>(null)
  useLayoutEffect(() => {
    if (map && drawing) return holdCamera(map)
  }, [map, drawing])

  useLayoutEffect(() => {
    if (!map || !drawing || !styleVersion) return
    addLayers(map)
    return () => {
      for (const id of GPX_LAYERS) if (map.getLayer(id)) map.removeLayer(id)
      if (map.getSource(source)) map.removeSource(source)
    }
  }, [map, drawing, styleVersion])

  useLayoutEffect(() => {
    if (!map || !drawing || !selection || !styleVersion) return
    map.getSource<GeoJSONSource>(source)?.setData(features(drawing, selection))
  }, [map, drawing, selection, styleVersion])

  useLayoutEffect(() => {
    if (!drawing) fitted.current = null
    if (!map || !drawing?.bounds || fitted.current === drawing || !open || !styleVersion) return
    fitted.current = drawing
    fitDrawing(map, drawing.bounds)
  }, [map, drawing, open, styleVersion])

  const focused = selection?.focused
  const line =
    open && drawing && focused != null && selection?.visible.has(focused) ? drawing.lines[focused].chartLine : null
  useLayoutEffect(() => {
    if (!line) return
    const controller = handle.current
    return () => controller?.setHoverPoint(null)
  }, [handle, line])
  const onHoverFraction = useCallback(
    (fraction: number | null) => {
      if (!line) return
      if (fraction === null) return handle.current?.setHoverPoint(null)
      const [lng, lat] = positionAtDistance(line, fraction * line.distancesM.at(-1)!)
      handle.current?.setHoverPoint({ lng, lat })
    },
    [handle, line],
  )
  const fitLine = useCallback(
    (id: number) => {
      if (!map || !drawing) return
      const bounds = drawingBounds(drawing.lines[id].coordinates)
      if (bounds) fitDrawing(map, bounds)
    },
    [drawing, map],
  )
  return { fitLine, onHoverFraction }
}

interface PreviewLayout {
  map: MapLibreMap | null
  open: boolean
  paused: boolean
  plannerActive: boolean
  plannerAvailable: boolean
  plannerPanelOpen: boolean
  filterPanelVisible: boolean
  topButtonsFit: boolean
  searchFits: boolean
}

/** The preview occupies its own space. Keep the planner and filter panels mounted. */
export function useGpxLayout({
  map,
  open,
  paused,
  plannerActive,
  plannerAvailable,
  plannerPanelOpen,
  filterPanelVisible,
  topButtonsFit,
  searchFits,
}: PreviewLayout) {
  const gpxButton = usePreviewFocus(map, open)
  const wide = useMediaQuery('(min-width: 64rem)')
  const sidebarsFit = useMediaQuery('(min-width: 40rem)', true)
  const hideFilters = open ? !wide : !sidebarsFit && plannerActive && !paused
  const showUndo = !paused && plannerActive
  const panelHidesProfile = !sidebarsFit && plannerActive && plannerPanelOpen
  const panels = open
    ? 'hidden'
    : topButtonsFit
      ? 'absolute right-4 z-10 w-[calc(100%-1rem-var(--map-controls-left))]'
      : 'fixed right-2 z-20 w-[min(22rem,calc(100vw-1rem))]'
  return {
    gpxButton,
    hideFilters,
    hideProfile: paused || panelHidesProfile,
    // The open panel leaves no room for the profile beside it.
    panelHidesProfile,
    panels,
    showSearch: searchFits && !open,
    showUndo,
    reserveUndo: showUndo && !plannerPanelOpen,
    padding: {
      paddingLeft: panelWidth(!paused && plannerAvailable, plannerActive && plannerPanelOpen, '18rem'),
      paddingRight: panelWidth(!hideFilters, filterPanelVisible, '16rem'),
    },
  }
}

function usePreviewFocus(map: MapLibreMap | null, open: boolean) {
  const gpxButton = useRef<HTMLButtonElement>(null)
  const wasOpen = useRef(false)
  useLayoutEffect(() => {
    if (wasOpen.current && !open) (gpxButton.current ?? map?.getCanvas())?.focus({ preventScroll: true })
    wasOpen.current = open
  }, [open, map])

  return gpxButton
}

function panelWidth(visible: boolean, expanded: boolean, width: string) {
  if (!visible) return 0
  return expanded ? width : '1.25rem'
}
