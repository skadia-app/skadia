// Main map summit overlay: one per-user vector source and two symbol layers
// (unvisited summits from SUMMIT_UNVISITED_MIN_ZOOM, visited ones from
// SUMMIT_VISITED_MIN_ZOOM, the visited layer always on top).
import type * as maplibregl from 'maplibre-gl'
import { SUMMIT_ICON_IMAGE_EXPRESSION } from '@/lib/summitMarkers'
import {
  SUMMIT_UNVISITED_MIN_ZOOM,
  summitLabelLayout,
  summitLabelOffset,
  type SummitLabelColors,
} from '@/lib/summitLabels'

export const SUMMITS_LAYER = 'summits-layer'
export const SUMMITS_VISITED_LAYER = 'summits-visited-layer'
export const SUMMITS_SOURCE = 'summits-source'

/** Visited summits are drawn from this zoom; the summit tiles are empty below it. */
export const SUMMIT_VISITED_MIN_ZOOM = 7

const SUMMIT_UNVISITED_ICON_SIZE = 0.65
const SUMMIT_VISITED_ICON_SIZE = 0.8

export interface SummitOverlayGate {
  /** The user switched the overlay on. */
  showSummits: boolean
  /** The admin has not disabled the summits system layer. */
  adminEnabled: boolean
  /** Current user id; '' while unknown. */
  userId: string
  /** The summit tile version lookup has not settled yet. */
  tileVersionPending: boolean
}

/** The overlay is (to be) switched on at all: user toggle and admin config. */
export function summitOverlayEnabled(gate: Pick<SummitOverlayGate, 'showSummits' | 'adminEnabled'>): boolean {
  return gate.showSummits && gate.adminEnabled
}

/**
 * The summit layers are actually drawn: overlay enabled, user known and the
 * tile version lookup settled. Everything that depends on the markers being
 * visible (hiding the offline map's own peaks) uses this same condition.
 */
export function summitOverlayActive(gate: SummitOverlayGate): boolean {
  return summitOverlayEnabled(gate) && gate.userId !== '' && !gate.tileVersionPending
}

type OverlayMap = Pick<
  maplibregl.Map,
  'getLayer' | 'addLayer' | 'removeLayer' | 'getSource' | 'addSource' | 'removeSource'
>

export interface SyncSummitOverlayOptions extends SummitOverlayGate {
  onlyVisited: boolean
  tileVersion: string | undefined
  /** Base URL of the vector tile server. */
  tileBaseUrl: string
  /** Source key (user + tile version) of the source currently on the map. */
  lastSourceKey: { current: string }
  textField: maplibregl.ExpressionSpecification
  labelColors: SummitLabelColors
  /** Updates text-field and colours of an existing layer. */
  applyLabelStyle: (layerId: string) => void
  /** Called after the layers are in place (route layers back to the top). */
  onLayersReady: () => void
}

/**
 * Adds, updates or removes the summit overlay source and layers. Idempotent:
 * runs on every relevant state change and on every style reload.
 */
export function syncSummitOverlay(map: OverlayMap, o: SyncSummitOverlayOptions): void {
  const tileUrl =
    `${o.tileBaseUrl}/summits/{z}/{x}/{y}?user_id=${encodeURIComponent(o.userId)}` +
    (o.tileVersion ? `&v=${encodeURIComponent(o.tileVersion)}` : '')
  const sourceKey = `${o.userId}|${o.tileVersion ?? ''}`

  const removeLayers = () => {
    if (map.getLayer(SUMMITS_VISITED_LAYER)) map.removeLayer(SUMMITS_VISITED_LAYER)
    if (map.getLayer(SUMMITS_LAYER)) map.removeLayer(SUMMITS_LAYER)
  }

  if (!summitOverlayEnabled(o)) {
    removeLayers()
    if (map.getSource(SUMMITS_SOURCE)) map.removeSource(SUMMITS_SOURCE)
    return
  }
  // The tiles are per user: without a known user the source URL would be
  // identical for every user and a shared cache could serve one user's tiles
  // to another. The caller re-runs once the user is known.
  if (!o.userId || o.tileVersionPending) return
  // Reload the source when the user or the tile version changed (render the visited flag correctly).
  if (map.getSource(SUMMITS_SOURCE) && o.lastSourceKey.current !== sourceKey) {
    removeLayers()
    map.removeSource(SUMMITS_SOURCE)
  }
  if (!map.getSource(SUMMITS_SOURCE)) {
    map.addSource(SUMMITS_SOURCE, {
      type: 'vector',
      tiles: [tileUrl],
      minzoom: SUMMIT_VISITED_MIN_ZOOM,
      maxzoom: 14,
    })
    o.lastSourceKey.current = sourceKey
  }

  const paint = { ...o.labelColors, 'text-halo-width': 1 }
  // Unvisited summits from SUMMIT_UNVISITED_MIN_ZOOM; left out entirely with "only visited".
  if (o.onlyVisited) {
    if (map.getLayer(SUMMITS_LAYER)) map.removeLayer(SUMMITS_LAYER)
  } else if (!map.getLayer(SUMMITS_LAYER)) {
    map.addLayer(
      {
        id: SUMMITS_LAYER,
        type: 'symbol',
        source: SUMMITS_SOURCE,
        'source-layer': 'summits',
        minzoom: SUMMIT_UNVISITED_MIN_ZOOM,
        filter: ['!=', ['get', 'visited'], true],
        layout: {
          'icon-image': SUMMIT_ICON_IMAGE_EXPRESSION,
          'icon-size': SUMMIT_UNVISITED_ICON_SIZE,
          'icon-allow-overlap': false,
          ...summitLabelLayout(o.textField, summitLabelOffset(24 * SUMMIT_UNVISITED_ICON_SIZE)),
        },
        paint,
      },
      map.getLayer(SUMMITS_VISITED_LAYER) ? SUMMITS_VISITED_LAYER : undefined,
    )
  }
  // Visited summits from SUMMIT_VISITED_MIN_ZOOM, above the unvisited ones and never hidden by them.
  if (!map.getLayer(SUMMITS_VISITED_LAYER)) {
    map.addLayer({
      id: SUMMITS_VISITED_LAYER,
      type: 'symbol',
      source: SUMMITS_SOURCE,
      'source-layer': 'summits',
      minzoom: SUMMIT_VISITED_MIN_ZOOM,
      filter: ['==', ['get', 'visited'], true],
      layout: {
        'icon-image': SUMMIT_ICON_IMAGE_EXPRESSION,
        'icon-size': SUMMIT_VISITED_ICON_SIZE,
        'icon-allow-overlap': true,
        ...summitLabelLayout(o.textField, summitLabelOffset(24 * SUMMIT_VISITED_ICON_SIZE)),
      },
      paint,
    })
  }
  for (const id of [SUMMITS_LAYER, SUMMITS_VISITED_LAYER]) o.applyLabelStyle(id)
  o.onLayersReady()
}
