import * as maplibregl from '@/lib/maplibre'
import type { ActivityStop, GeoTag, StreamPoint } from '@/api/types'
import { escapeHtml } from '@/lib/html'
import { registerSummitMarkerImages } from '@/lib/summitMarkers'
import { ensureActivityTrackLayer } from './activityTrackLayer'
import { ensureChartHighlight } from './trackMapChartInteraction'

function ensureHeadingArrowIcon(map: maplibregl.Map) {
  if (map.hasImage('heading-arrow')) return
  // MapLibre requires ImageData (not HTMLCanvasElement) for reliable dimension detection.
  const arrowSize = 16
  const canvas = document.createElement('canvas')
  canvas.width = arrowSize
  canvas.height = arrowSize
  const context = canvas.getContext('2d')
  if (!context) return
  context.fillStyle = '#ffffff' // SDF: white = opaque, transparent = invisible
  context.beginPath()
  context.moveTo(arrowSize / 2, 0)
  context.lineTo(arrowSize, arrowSize)
  context.lineTo(arrowSize / 2, arrowSize * 0.7)
  context.lineTo(0, arrowSize)
  context.closePath()
  context.fill()
  try {
    map.addImage('heading-arrow', context.getImageData(0, 0, arrowSize, arrowSize), { sdf: true })
  } catch {
    // Heading arrows not available in this MapLibre version/context.
  }
}

function ensureHeadingArrows(map: maplibregl.Map, streams: StreamPoint[]) {
  // Heading arrows: sample every ~50 points with valid heading
  const headingFeatures: GeoJSON.Feature[] = []
  const step = Math.max(1, Math.floor(streams.length / 40))
  for (let i = 0; i < streams.length; i += step) {
    const s = streams[i]
    if (s.heading != null && s.lat != null && s.lng != null) {
      headingFeatures.push({
        type: 'Feature',
        geometry: { type: 'Point', coordinates: [s.lng, s.lat] },
        properties: { heading: s.heading },
      })
    }
  }

  if (headingFeatures.length > 0 && map.hasImage('heading-arrow')) {
    if (!map.getSource('heading-arrows')) {
      map.addSource('heading-arrows', {
        type: 'geojson',
        data: { type: 'FeatureCollection', features: headingFeatures },
      })
    }
    if (!map.getLayer('heading-arrows')) {
      map.addLayer({
        id: 'heading-arrows',
        type: 'symbol',
        source: 'heading-arrows',
        layout: {
          'icon-image': 'heading-arrow',
          'icon-size': 0.6,
          'icon-rotate': ['get', 'heading'],
          'icon-rotation-alignment': 'map',
          'icon-allow-overlap': true,
        },
        paint: {
          'icon-color': '#dc2626',
        },
      })
    }
  }
}

function ensurePlacePins(
  map: maplibregl.Map,
  source: string,
  layer: string,
  features: GeoJSON.Feature<GeoJSON.Point>[],
  paint: maplibregl.CircleLayerSpecification['paint'],
) {
  if (!features.length) return
  if (!map.getSource(source)) map.addSource(source, { type: 'geojson', data: { type: 'FeatureCollection', features } })
  if (!map.getLayer(layer)) map.addLayer({ id: layer, type: 'circle', source, paint })
}

function ensureStopPins(map: maplibregl.Map, stops?: ActivityStop[]) {
  // Restaurant pins from stops (duration >= 900s) — fallback without GeoTags.
  const features: GeoJSON.Feature<GeoJSON.Point>[] = (stops ?? [])
    .filter(s => s.name && (s.duration_s ?? 0) >= 900 && s.lat != null)
    .map(s => ({
      type: 'Feature',
      geometry: { type: 'Point', coordinates: [s.lng!, s.lat!] },
      properties: {
        name: s.poi_name ?? s.name!,
        duration_min: Math.round((s.duration_s ?? 0) / 60),
        poi_type: s.poi_type ?? '',
      },
    }))
  ensurePlacePins(map, 'activity-pois', 'activity-pois-layer', features, {
    'circle-radius': 8,
    'circle-color': '#3b82f6',
    'circle-stroke-color': 'white',
    'circle-stroke-width': 2,
  })
}

function ensureGastronomyPins(map: maplibregl.Map, geoTags?: GeoTag[]) {
  const features: GeoJSON.Feature<GeoJSON.Point>[] = (geoTags ?? [])
    .filter(t => t.category === 'gastronomy' && t.map_point_lat != null && t.map_point_lon != null)
    .map(t => ({
      type: 'Feature',
      geometry: { type: 'Point', coordinates: [t.map_point_lon!, t.map_point_lat!] },
      properties: {
        name: t.name,
        duration_min: t.duration_min != null ? Math.round(t.duration_min) : null,
        poi_type: (t.meta?.poi_type as string | undefined) ?? '',
      },
    }))
  ensurePlacePins(map, 'activity-gastronomy-source', 'activity-gastronomy-layer', features, {
    'circle-color': '#f97316',
    'circle-radius': 7,
    'circle-stroke-color': '#fff',
    'circle-stroke-width': 2,
  })
}

function registerPlacePopups(map: maplibregl.Map) {
  map.on('click', 'activity-pois-layer', e => {
    const props = e.features?.[0]?.properties
    if (!props) return
    new maplibregl.Popup()
      .setLngLat(e.lngLat)
      .setHTML(`<strong>${escapeHtml(props.name)}</strong><br>${escapeHtml(props.duration_min)} min`)
      .addTo(map)
  })
  map.on('click', 'activity-gastronomy-layer', e => {
    const props = e.features?.[0]?.properties
    if (!props) return
    new maplibregl.Popup()
      .setLngLat(e.lngLat)
      .setHTML(
        `<strong>${escapeHtml(props.name)}</strong>` +
          (props.poi_type ? `<br><span style="color:#6b7280">${escapeHtml(props.poi_type)}</span>` : '') +
          (props.duration_min != null ? `<br>${escapeHtml(props.duration_min)} min` : ''),
      )
      .addTo(map)
  })
}

interface TrackDecorations {
  streams: StreamPoint[]
  sportColor: string
  stops?: ActivityStop[]
  geoTags?: GeoTag[]
}

/** Decorations have the lifetime of the map; style layers are restored on every style load. */
export function trackMapDecorations(map: maplibregl.Map, { streams, sportColor, stops, geoTags }: TrackDecorations) {
  const unregisterSummitImages = registerSummitMarkerImages(map)
  let popupsRegistered = false
  return {
    apply() {
      ensureHeadingArrowIcon(map)
      ensureActivityTrackLayer(map, sportColor)
      ensureChartHighlight(map, sportColor)
      ensureHeadingArrows(map, streams)
      ensureStopPins(map, stops)
      ensureGastronomyPins(map, geoTags)
      if (!popupsRegistered) {
        popupsRegistered = true
        registerPlacePopups(map)
      }
    },
    dispose() {
      if (map.getLayer('heading-arrows')) map.removeLayer('heading-arrows')
      if (map.getSource('heading-arrows')) map.removeSource('heading-arrows')
      unregisterSummitImages()
    },
  }
}
