// The tiles with notices about places from outside, the same for every kind.
import type * as maplibregl from 'maplibre-gl'

export type NoticeLayer = Extract<maplibregl.LayerSpecification, { type: 'fill' | 'line' | 'symbol' }> & {
  filter: maplibregl.FilterSpecification
}

const MAX_TILE_ZOOM = 14

export const noticeTiles = (path: string, tileState: string): [string] => [
  `${window.location.origin}/api/v1${path}/{z}/{x}/{y}?state=${encodeURIComponent(tileState)}`,
]

export const noticeSource = (
  path: string,
  tileState: string,
  attribution: string,
): maplibregl.VectorSourceSpecification => ({
  type: 'vector',
  tiles: noticeTiles(path, tileState),
  maxzoom: MAX_TILE_ZOOM,
  attribution,
})
