// How the map draws avalanche reports: the danger level of each region, or
// that there is none to show.
import type * as maplibregl from 'maplibre-gl'
import type { AvalancheStatus } from '@/api/geoNotices'
import { htmlLink } from '@/lib/html'
import { overlayPrefix } from '@/lib/mapOverlay'
import type { NoticeLayer } from '@/lib/noticeTiles'

type Expression = maplibregl.ExpressionSpecification

/** The source, and the id under which the menu moves its layers. */
export const AVALANCHE_REPORTS = 'avalanche-reports'

/** Covers every region on the map, also those without a colour, so that a click finds them. */
export const AVALANCHE_AREAS = `${overlayPrefix(AVALANCHE_REPORTS)}areas`

/** The colours of the European avalanche warning services. */
export const LEVEL_COLORS = ['#ccff66', '#ffff00', '#ff9900', '#ff0000', '#8c0000'] as const
export const DANGER_LEVELS = [1, 2, 3, 4, 5] as const
/**
 * How much the colours cover the map. With much less, a yellow level 2 over a
 * forest looks like the green of level 1.
 */
export const LEVEL_OPACITY = 0.6
/** The highest level is red and black. */
const CHECKER = 'avalanche-level-5'
const GAP = '#6b7280'

const EXPIRED_SHOWN_S = 48 * 60 * 60

export interface AvalancheView {
  /** Time of the server in seconds. */
  now: number
}

/** The image that covers areas with the highest level. */
export function addAvalancheImages(map: Pick<maplibregl.Map, 'hasImage' | 'addImage'>): void {
  if (map.hasImage(CHECKER)) return
  const [size, field] = [16, 8]
  const data = new Uint8Array(size * size * 4)
  for (let i = 0; i < size * size; i++) {
    const black = (Math.floor((i % size) / field) + Math.floor(i / size / field)) % 2 === 1
    data.set(black ? [0, 0, 0, 255] : [255, 0, 0, 255], i * 4)
  }
  map.addImage(CHECKER, { width: size, height: size, data }, { pixelRatio: 2 })
}

/** The layers in drawing order. The server only sends reports that have begun. */
export function avalancheLayers({ now }: AvalancheView): NoticeLayer[] {
  const from = { source: AVALANCHE_REPORTS, 'source-layer': 'regions' }
  const over: Expression = ['<=', ['get', 'until'], now]
  const shown: Expression = ['>', ['get', 'until'], now - EXPIRED_SHOWN_S]
  // Something is missing: the report is over, or its level cannot be shown.
  const gap: Expression = ['any', over, ['get', 'gap']]
  const rated: Expression = ['all', ['!', gap], ['has', 'level']]
  const level: Expression = ['get', 'level']
  const colors = DANGER_LEVELS.slice(0, -1).flatMap(each => [each, LEVEL_COLORS[each - 1]])
  return [
    {
      ...from,
      id: AVALANCHE_AREAS,
      type: 'fill',
      filter: ['all', shown],
      paint: {
        'fill-color': ['case', rated, ['match', level, ...colors, LEVEL_COLORS[4]], GAP] as unknown as Expression,
        'fill-opacity': ['case', rated, ['match', level, 5, 0, LEVEL_OPACITY], gap, 0.2, 0],
        'fill-antialias': false,
      },
    },
    {
      ...from,
      id: `${overlayPrefix(AVALANCHE_REPORTS)}highest`,
      type: 'fill',
      filter: ['all', rated, ['==', level, 5]],
      paint: { 'fill-pattern': CHECKER, 'fill-opacity': LEVEL_OPACITY },
    },
    {
      ...from,
      id: `${overlayPrefix(AVALANCHE_REPORTS)}borders`,
      type: 'line',
      filter: ['all', shown, ['!', gap]],
      layout: { 'line-join': 'round' },
      paint: { 'line-color': ['case', rated, '#404040', GAP], 'line-width': 0.8, 'line-opacity': 0.7 },
    },
    {
      ...from,
      id: `${overlayPrefix(AVALANCHE_REPORTS)}gaps`,
      type: 'line',
      filter: ['all', shown, gap],
      layout: { 'line-join': 'round' },
      paint: { 'line-color': GAP, 'line-width': 1.2, 'line-dasharray': [3, 2] },
    },
    {
      source: AVALANCHE_REPORTS,
      'source-layer': 'numbers',
      id: `${overlayPrefix(AVALANCHE_REPORTS)}numbers`,
      type: 'symbol',
      filter: ['all', shown, ['any', gap, rated]],
      layout: {
        'text-field': ['case', gap, '?', ['to-string', level]],
        'text-font': ['Noto Sans Regular'],
        'text-size': ['interpolate', ['linear'], ['zoom'], 5, 11, 9, 16],
        // Lower values get their place first: the higher level counts.
        'symbol-sort-key': ['case', gap, 5, ['-', 5, level]],
      },
      paint: { 'text-color': '#1f2937', 'text-halo-color': '#ffffff', 'text-halo-width': 1.6 },
    },
  ]
}

/** The services whose reports are stored, as links in HTML. */
export const avalancheAttribution = ({ services }: Pick<AvalancheStatus, 'services'>): string =>
  services
    .filter(({ until }) => until !== null)
    .map(({ name, url }) => htmlLink(name, url))
    .join(', ')
