// Clustered summit markers of the summit collection map (embedded map and
// fullscreen). Dense groups merge into one circle with the entry count at low
// zoom; from zoom SUMMIT_CLUSTER_MAX_ZOOM + 1 every summit and pass is drawn
// on its own with the shared marker images from lib/summitMarkers. The
// selected entry is kept out of the clusters and drawn from its own source on
// top, so it stays visible at every zoom.
import type * as maplibregl from 'maplibre-gl'
import type * as GeoJSON from 'geojson'
import type { SummitVisit } from '@/api/summits'
import {
  PASS_IMAGE_SELECTED,
  PASS_IMAGE_VISITED,
  registerSummitMarkerImages,
  SUMMIT_IMAGE_SELECTED,
  SUMMIT_IMAGE_VISITED,
  SUMMIT_MARKER_FILL,
  SUMMIT_MARKER_VIEWBOX,
  type SummitMarkerKind,
} from '@/lib/summitMarkers'
import { isSameSummit, summitKind } from './summitConstants'

export const SUMMIT_COLLECTION_SOURCE = 'summit-collection'
export const SUMMIT_SELECTED_SOURCE = 'summit-collection-selected'
export const SUMMIT_CLUSTER_LAYER = 'summit-collection-clusters'
export const SUMMIT_CLUSTER_COUNT_LAYER = 'summit-collection-cluster-count'
export const SUMMIT_POINT_LAYER = 'summit-collection-points'
export const SUMMIT_SELECTED_LAYER = 'summit-collection-selected'

/** Highest zoom that still merges markers; individual markers from the next zoom on. */
export const SUMMIT_CLUSTER_MAX_ZOOM = 10
/** Merge radius in screen pixels. */
export const SUMMIT_CLUSTER_RADIUS = 40

/** The selected marker is drawn at 28 px instead of the 24 px of the images. */
const SELECTED_ICON_SIZE = 28 / SUMMIT_MARKER_VIEWBOX

export interface SummitFeatureProperties {
  /** Stable identity of the entry (see summitKey). */
  key: string
  kind: SummitMarkerKind
}

export type SummitFeatureCollection = GeoJSON.FeatureCollection<GeoJSON.Point, SummitFeatureProperties>

/**
 * Stable identity of a collection entry: category, OSM type and id (node and way
 * ids overlap); entries without an OSM id fall back to name and position.
 */
export function summitKey(s: SummitVisit): string {
  if (s.osm_id != null) return `${s.category}:osm:${s.osm_type ?? ''}:${s.osm_id}`
  return `${s.category}:name:${s.name}@${s.lat ?? ''},${s.lng ?? ''}`
}

/** Entries that can be placed on the map (both coordinates known). */
export function summitsWithCoords(summits: readonly SummitVisit[]): SummitVisit[] {
  return summits.filter(s => s.lat != null && s.lng != null)
}

/** One point feature per entry; `summits` must already have coordinates. */
export function summitFeatureCollection(summits: readonly SummitVisit[]): SummitFeatureCollection {
  return {
    type: 'FeatureCollection',
    features: summits.map(s => ({
      type: 'Feature',
      geometry: { type: 'Point', coordinates: [s.lng!, s.lat!] },
      properties: { key: summitKey(s), kind: summitKind(s) === 'summit' ? 'summit' : 'pass' },
    })),
  }
}

/** Splits the entries into the clustered rest and the selected entry. */
export function splitSummitFeatures(
  summits: readonly SummitVisit[],
  selected: SummitVisit | null | undefined,
): { clustered: SummitFeatureCollection; selected: SummitFeatureCollection } {
  const placed = summitsWithCoords(summits)
  return {
    clustered: summitFeatureCollection(placed.filter(s => !isSameSummit(selected, s))),
    selected: summitFeatureCollection(placed.filter(s => isSameSummit(selected, s))),
  }
}

function iconImage(passImage: string, summitImage: string): maplibregl.ExpressionSpecification {
  return ['case', ['==', ['get', 'kind'], 'pass'], passImage, summitImage]
}

export const SUMMIT_CLUSTER_LAYERS: maplibregl.LayerSpecification[] = [
  {
    id: SUMMIT_CLUSTER_LAYER,
    type: 'circle',
    source: SUMMIT_COLLECTION_SOURCE,
    filter: ['has', 'point_count'],
    paint: {
      'circle-color': SUMMIT_MARKER_FILL,
      'circle-radius': ['step', ['get', 'point_count'], 14, 10, 18, 50, 22],
      'circle-stroke-color': '#ffffff',
      'circle-stroke-width': 2,
    },
  },
  {
    id: SUMMIT_CLUSTER_COUNT_LAYER,
    type: 'symbol',
    source: SUMMIT_COLLECTION_SOURCE,
    filter: ['has', 'point_count'],
    layout: {
      // Full count; the abbreviated form would show "1.2k".
      'text-field': ['to-string', ['get', 'point_count']],
      'text-font': ['Noto Sans Regular'],
      'text-size': 12,
      'text-allow-overlap': true,
      'text-ignore-placement': true,
    },
    paint: { 'text-color': '#ffffff' },
  },
  {
    id: SUMMIT_POINT_LAYER,
    type: 'symbol',
    source: SUMMIT_COLLECTION_SOURCE,
    filter: ['!', ['has', 'point_count']],
    layout: {
      'icon-image': iconImage(PASS_IMAGE_VISITED, SUMMIT_IMAGE_VISITED),
      'icon-allow-overlap': true,
      'icon-ignore-placement': true,
    },
  },
  {
    id: SUMMIT_SELECTED_LAYER,
    type: 'symbol',
    source: SUMMIT_SELECTED_SOURCE,
    layout: {
      'icon-image': iconImage(PASS_IMAGE_SELECTED, SUMMIT_IMAGE_SELECTED),
      'icon-size': SELECTED_ICON_SIZE,
      'icon-allow-overlap': true,
      'icon-ignore-placement': true,
    },
  },
]

const POINTER_LAYERS = [SUMMIT_CLUSTER_LAYER, SUMMIT_POINT_LAYER, SUMMIT_SELECTED_LAYER]
const SELECT_LAYERS = [SUMMIT_POINT_LAYER, SUMMIT_SELECTED_LAYER]

type ClusterMap = Pick<
  maplibregl.Map,
  | 'addSource'
  | 'addLayer'
  | 'getSource'
  | 'queryRenderedFeatures'
  | 'getLayer'
  | 'isStyleLoaded'
  | 'on'
  | 'off'
  | 'easeTo'
  | 'getCanvas'
  | 'setMissingStyleImageResolver'
  | 'hasImage'
  | 'addImage'
>

export interface SummitClusterLayers {
  /** Replaces the drawn entries and the selection. */
  setSummits(summits: readonly SummitVisit[], selected: SummitVisit | null | undefined): void
  /** Removes the map handlers and the image resolver. */
  destroy(): void
}

/**
 * Adds the clustered summit layers to a map and keeps them across style
 * changes. It registers the marker image resolver, the click and cursor
 * handlers and a `style.load` handler that (re-)adds sources and layers with
 * the current entries; `setStyle` (full or diffed) removes them and fires
 * `style.load` again.
 *
 * Precondition: call once per map instance, right after `new Map()` and
 * before its first `style.load` (that is, synchronously in the same task).
 * Attached later, the sources appear only once `setSummits` finds the style
 * loaded.
 */
export function attachSummitClusterLayers(
  map: ClusterMap,
  onSelect: (summit: SummitVisit) => void,
): SummitClusterLayers {
  let byKey = new Map<string, SummitVisit>()
  let data = splitSummitFeatures([], null)

  const unregisterImages = registerSummitMarkerImages(map)

  const sync = () => {
    const sources: Array<[string, SummitFeatureCollection, boolean]> = [
      [SUMMIT_COLLECTION_SOURCE, data.clustered, true],
      [SUMMIT_SELECTED_SOURCE, data.selected, false],
    ]
    for (const [id, collection, cluster] of sources) {
      const source = map.getSource<maplibregl.GeoJSONSource>(id)
      if (source) {
        source.setData(collection)
      } else if (cluster) {
        map.addSource(id, {
          type: 'geojson',
          data: collection,
          cluster: true,
          clusterRadius: SUMMIT_CLUSTER_RADIUS,
          clusterMaxZoom: SUMMIT_CLUSTER_MAX_ZOOM,
        })
      } else {
        map.addSource(id, { type: 'geojson', data: collection })
      }
    }
    for (const layer of SUMMIT_CLUSTER_LAYERS) {
      if (!map.getLayer(layer.id)) map.addLayer(layer)
    }
  }

  const onClusterClick = (e: maplibregl.MapLayerMouseEvent) => {
    // The selected summit lies on top of the clusters: a click on it must not zoom.
    if (map.queryRenderedFeatures(e.point, { layers: SELECT_LAYERS }).length > 0) return
    const feature = e.features?.[0]
    const clusterId = feature?.properties?.cluster_id
    if (!feature || feature.geometry.type !== 'Point' || typeof clusterId !== 'number') return
    const center = feature.geometry.coordinates as [number, number]
    const source = map.getSource<maplibregl.GeoJSONSource>(SUMMIT_COLLECTION_SOURCE)
    if (!source) return
    source
      .getClusterExpansionZoom(clusterId)
      .then(zoom => map.easeTo({ center, zoom }))
      // The source can be replaced while the worker answers (style change);
      // the click is then simply dropped.
      .catch(() => undefined)
  }

  const onPointClick = (e: maplibregl.MapLayerMouseEvent) => {
    const key = e.features?.[0]?.properties?.key
    if (typeof key !== 'string') return
    const summit = byKey.get(key)
    if (summit) onSelect(summit)
  }

  const setPointer = () => {
    map.getCanvas().style.cursor = 'pointer'
  }
  const clearPointer = () => {
    map.getCanvas().style.cursor = ''
  }

  // Layer listeners survive setStyle and tolerate the layer being absent.
  map.on('style.load', sync)
  map.on('click', SUMMIT_CLUSTER_LAYER, onClusterClick)
  for (const layer of SELECT_LAYERS) map.on('click', layer, onPointClick)
  for (const layer of POINTER_LAYERS) {
    map.on('mouseenter', layer, setPointer)
    map.on('mouseleave', layer, clearPointer)
  }

  return {
    setSummits(summits, selected) {
      byKey = new Map(summitsWithCoords(summits).map(s => [summitKey(s), s]))
      data = splitSummitFeatures(summits, selected)
      const added = map.getSource(SUMMIT_COLLECTION_SOURCE) && map.getSource(SUMMIT_SELECTED_SOURCE)
      if (added || map.isStyleLoaded()) sync()
      // Otherwise the next style.load adds the sources with this data.
    },
    destroy() {
      map.off('style.load', sync)
      map.off('click', SUMMIT_CLUSTER_LAYER, onClusterClick)
      for (const layer of SELECT_LAYERS) map.off('click', layer, onPointClick)
      for (const layer of POINTER_LAYERS) {
        map.off('mouseenter', layer, setPointer)
        map.off('mouseleave', layer, clearPointer)
      }
      unregisterImages()
    },
  }
}
