import type { AreaMap } from '@/api/areaMap'
import type { PictureArea, Size } from './tourView'

export interface MapLabel {
  name: string
  x: number
  y: number
  kind: 'city' | 'town' | 'village' | 'summit'
}

const EDGE = 8
/** Half the height of a line of text. */
const HALF = 13
/** The place of the sources in the upper right corner. */
const SOURCES = { width: 210, height: 40 }

/** About how wide a name is at 13 pixels, with some room around it. */
const widthOf = (name: string, kind: MapLabel['kind']) => name.length * (kind === 'city' ? 8.5 : 7.4) + 12

/** Whether the stretch between two points touches the box around (x, y). */
function crosses([ax, ay]: [number, number], [bx, by]: [number, number], x: number, y: number, w: number, h: number) {
  let from = 0
  let to = 1
  for (const [start, way, low, high] of [
    [ax, bx - ax, x - w, x + w],
    [ay, by - ay, y - h, y + h],
  ]) {
    if (way === 0) {
      if (start < low || start > high) return false
      continue
    }
    const first = (low - start) / way
    const second = (high - start) / way
    from = Math.max(from, Math.min(first, second))
    to = Math.min(to, Math.max(first, second))
  }
  return from <= to
}

/**
 * The names that fit: none on the track, the profile, the sources, the edge or
 * another name. `ground` is the upper edge of the profile between two places.
 */
export function mapLabels(
  map: AreaMap,
  area: PictureArea,
  { width }: Size,
  track: [number, number][][],
  ground: (from: number, to: number) => number,
  { most, summits }: { most: number; summits: boolean },
): MapLabel[] {
  const labels: (MapLabel & { half: number })[] = []
  const wanted = [
    ...map.places,
    ...(summits ? map.summits.map(summit => ({ ...summit, kind: 'summit' as const })) : []),
  ]
  for (const { name, kind, ...at } of wanted) {
    if (labels.length >= most) break
    const x = area.left + (at.x / map.width) * area.width
    const y = area.top + (at.y / map.height) * area.height
    const half = widthOf(name, kind) / 2
    if (x < half + EDGE || x > width - half - EDGE || y < HALF + EDGE) continue
    if (x + half > width - SOURCES.width && y - HALF < SOURCES.height) continue
    if (y + HALF > ground(x - half, x + half)) continue
    if (labels.some(other => Math.abs(other.x - x) < other.half + half && Math.abs(other.y - y) < 2 * HALF)) continue
    if (track.some(line => line.some((p, i) => crosses(line[i - 1] ?? p, p, x, y, half, HALF)))) continue
    labels.push({ name, kind, x, y, half })
  }
  return labels
}
